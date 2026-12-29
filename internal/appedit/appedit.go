// Package appedit changes a file of an app (its compose, its .env or its own
// configuration), checks that the app still works and, if not, puts the file
// back. Its agent writes the file and keeps the copy (internal/agent/edit.go);
// here is where each change stands, so that a hub that stops halfway knows
// what to do when it comes back.
package appedit

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/maskedit"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/upd"
)

// How a change stands. After writing, the file is one of the two that the
// agent knows; from restarting on, the audit log has its entry.
const (
	Writing      = "writing"
	Restarting   = "restarting"
	Checking     = "checking"
	Done         = "done"
	Reverting    = "reverting"
	Reverted     = "reverted"
	RevertFailed = "revert_failed"
	Failed       = "failed" // nothing changed
	Proposed     = "pr"     // the file is in git: a person merges
)

// Edit is a change of a file.
type Edit struct {
	ID        string                `json:"id"`
	Container string                `json:"container"`
	Path      string                `json:"path"`
	Service   string                `json:"service"`
	Diff      []agentproto.DiffLine `json:"diff"` // with the secrets hidden
	Status    string                `json:"status"`
	Message   string                `json:"message"`
	PRURL     string                `json:"prUrl,omitempty"`
	At        time.Time             `json:"at"`
	AuditID   int64                 `json:"auditId,omitempty"` // to undo it

	machine int64
	data    data
	quiet   bool // whoever asked tells people how it ends
}

// System is the actor of the pilot, which tells people itself how the changes
// it asks for end.
const System = "system"

type data struct {
	Service string                `json:"service"`
	Diff    []agentproto.DiffLine `json:"diff"`
	// Worked: the app was running before the change.
	Worked bool `json:"worked"`
	// Turn is what nothing else may change meanwhile (Turns).
	Turn   string            `json:"turn"`
	Change *upd.Change       `json:"change,omitempty"`
	Expect map[string]string `json:"expect,omitempty"`
}

// Input is a change someone asks for, on the file as Farranest shows it.
type Input struct {
	Path    string `json:"path"`
	Old     string `json:"old"`
	New     string `json:"new"`
	Version string `json:"version"`
	// State is that of the preview someone approved: if it is another one now,
	// nothing is changed.
	State string `json:"state,omitempty"`
}

// Preview is what it would do.
type Preview struct {
	agentproto.EditPreview
	// Repo: the file is in this git repository, where a pull request is opened.
	Repo string `json:"repo,omitempty"`
}

var (
	ErrOwn  = errors.New("Farranest does not change its own files")
	ErrBusy = errors.New("Another change or update of this app is under way: wait for it to end")
	// ErrMoved: what was approved is not what would be done now.
	ErrMoved = errors.New("What the change does is no longer what was approved: something it depends on has changed since. Ask for it again")
	// ErrGitDiffers: the same change does something else in git's file.
	ErrGitDiffers = errors.New("In git, this part of the file or what surrounds it is not the same as on the machine, so the pull request would not be what was approved and it was not opened. Deploy what is in git and ask for the change again, or make it in git yourself")
	ErrOnly       = errors.New("read_only")
)

// ApprovalError: a person has to see the change first.
type ApprovalError struct{ Preview Preview }

func (e *ApprovalError) Error() string {
	return "This change needs a person's approval: " + strings.Join(e.Preview.Says(), "; ")
}

type Fleet interface {
	Container(id string) (fleet.ContainerView, error)
	LookContainer(ctx context.Context, id string) (agentproto.LookContainer, error)
	LookFile(ctx context.Context, id, path string) (agentproto.LookFile, error)
	EditPreview(ctx context.Context, id string, q agentproto.EditArgs) (agentproto.EditPreview, error)
	EditApply(ctx context.Context, id string, q agentproto.EditArgs) (agentproto.EditPreview, error)
	EditUp(ctx context.Context, machine int64, id string) error
	EditRestore(ctx context.Context, machine int64, id string) error
	EditEnd(ctx context.Context, machine int64, id string) error
}

// Turns has one thing at a time change a compose project: internal/updates
// keeps them, so that updates and changes take turns.
type Turns interface {
	// Turn names what a container shares its turn with.
	Turn(ctx context.Context, container string) (string, error)
	Hold(turn string) (release func(), ok bool)
}

type Git interface {
	upd.GitOps
	upd.FixGit
}

// Times are how long each part of a check may take.
type Times struct {
	Poll    time.Duration // between two looks
	Settle  time.Duration // running all this time without a restart is running
	Start   time.Duration // to get there
	Health  time.Duration // for its healthcheck to pass
	Monitor time.Duration // for its monitors to pass
	Up      time.Duration // to reach the machine and have the app started
}

var DefaultTimes = Times{Poll: 2 * time.Second, Settle: 10 * time.Second, Start: 45 * time.Second, Health: 3 * time.Minute, Monitor: time.Minute, Up: 6 * time.Minute}

type Manager struct {
	DB       *sql.DB
	Fleet    Fleet
	Audit    *audit.Log
	Git      func() Git // nil: no git
	ReadOnly bool
	// Monitors of a container and of its service.
	Monitors func(container string) []int64
	// Probe checks one of them now, and records nothing: the change may still go
	// back. ok is also true when it can't be told.
	Probe func(ctx context.Context, id int64) (ok bool, what string)
	// Recheck has one of them checked and recorded, once all of them pass.
	Recheck func(ctx context.Context, id int64)
	Turns   Turns
	// Updating: an update of the container is under way, maybe waiting for its
	// pull request.
	Updating func(ctx context.Context, container string) bool
	// Forget is told that a container starts afresh: its restarts from before
	// no longer say anything.
	Forget func(container string)
	Notify func(notify.Notification)
	Log    *slog.Logger
	Times  Times

	ctx context.Context
}

// Start finishes what was halfway when the hub stopped. ctx is the hub's.
func (m *Manager) Start(ctx context.Context) error {
	m.ctx = ctx
	m.Audit.Handle("app.edit", m.undo)
	list, err := m.query(ctx, `status IN (?,?,?,?)`, Writing, Restarting, Checking, Reverting)
	if err != nil {
		return err
	}
	for _, e := range list {
		release, ok := m.Turns.Hold(e.data.Turn)
		go func() {
			for ; !ok; release, ok = m.Turns.Hold(e.data.Turn) {
				if !sleep(ctx, m.Times.Poll) {
					return
				}
			}
			defer release()
			switch e.Status {
			case Writing:
				m.unwrite(e)
			case Reverting:
				m.revert(e, e.Message)
			default:
				m.finish(e)
			}
		}()
	}
	// The machine may not have heard that these ended. It takes it once.
	ended, err := m.query(ctx, `status IN (?,?,?) AND finished>?`, Done, Failed, Reverted, time.Now().AddDate(0, 0, -90).UnixMilli())
	if err != nil {
		return err
	}
	for _, e := range ended {
		m.end(e)
	}
	return nil
}

// end tells the machine that its copy of a change can go in time, once it is
// there to hear it.
func (m *Manager) end(e *Edit) {
	if e.data.Change != nil {
		return
	}
	machine, id := e.machine, e.ID
	go m.insist(m.ctx, func(ctx context.Context) error { return m.Fleet.EditEnd(ctx, machine, id) })
}

// Preview says what a change would do and whether a person has to see it.
func (m *Manager) Preview(ctx context.Context, ref string, in Input) (Preview, error) {
	v, err := m.Fleet.Container(ref)
	if err != nil {
		return Preview{}, err
	}
	p, _, err := m.preview(ctx, v, in, false)
	return p, err
}

func (m *Manager) preview(ctx context.Context, v fleet.ContainerView, in Input, seen bool) (Preview, *upd.Location, error) {
	if v.Self {
		return Preview{}, nil, ErrOwn
	}
	p, err := m.Fleet.EditPreview(ctx, v.ID, agentproto.EditArgs{Path: in.Path, Old: in.Old, New: in.New, Version: in.Version, Approved: seen, State: in.State})
	out := Preview{EditPreview: p}
	if err != nil {
		return out, nil, err
	}
	var loc *upd.Location
	if g := m.git(); g != nil {
		// Only where the file is counts: its image line, and the error about
		// it, are for updates.
		loc, err = g.Locate(ctx, path.Dir(in.Path), []string{in.Path}, p.Service, "none/none:0")
		if loc == nil && err != nil {
			return out, nil, fmt.Errorf("It could not be told whether this file is in git: %w", err)
		}
	}
	if loc != nil {
		out.Repo, out.Free = loc.Repo, false
		out.Why = append(out.Why, "the file is in git: a pull request is opened")
	}
	return out, loc, nil
}

func (m *Manager) git() Git {
	if m.Git == nil {
		return nil
	}
	return m.Git()
}

// Apply makes a change and waits for how it ends, or for ctx: then it goes on
// by itself. person: someone has seen what it does.
func (m *Manager) Apply(ctx context.Context, ref string, in Input, actor string, person bool) (Edit, error) {
	if m.ReadOnly {
		return Edit{}, ErrOnly
	}
	v, err := m.Fleet.Container(ref)
	if err != nil {
		return Edit{}, err
	}
	turn, err := m.Turns.Turn(ctx, v.ID)
	if err != nil {
		return Edit{}, err
	}
	hold := func() (func(), error) {
		release, ok := m.Turns.Hold(turn)
		if !ok {
			return nil, ErrBusy
		}
		if m.Updating != nil && m.Updating(ctx, v.ID) {
			release()
			return nil, ErrBusy
		}
		return release, nil
	}
	release, err := hold()
	if err != nil {
		return Edit{}, err
	}
	// A preview takes its time, and the turn is not kept for it: what changes
	// meanwhile, the machine refuses.
	release()
	p, loc, err := m.preview(ctx, v, in, person && in.State != "")
	if err != nil {
		return Edit{}, err
	}
	switch {
	case !p.Free && !person:
		return Edit{}, &ApprovalError{p}
	case in.State != "" && in.State != p.State:
		return Edit{}, ErrMoved
	case !p.Free && in.State == "":
		return Edit{}, &ApprovalError{p} // approved, but nobody knows what
	}
	if release, err = hold(); err != nil {
		return Edit{}, err
	}
	held := false
	defer func() {
		if !held {
			release()
		}
	}()
	e := &Edit{ID: newID(), Container: v.ID, Path: in.Path, Status: Writing, At: time.Now(), machine: v.MachineID, quiet: actor == System,
		data: data{Service: p.Service, Diff: p.Diff, Turn: turn}}
	e.Service, e.Diff = p.Service, p.Diff
	if loc != nil {
		err := m.propose(ctx, e, p, *loc, in, actor)
		return *e, err
	}
	if d, err := m.Fleet.LookContainer(ctx, v.ID); err == nil {
		e.data.Worked = d.State == "running" && (d.Health == nil || d.Health.Status != "unhealthy")
	}
	if err := m.insert(ctx, e, actor); err != nil {
		return Edit{}, err
	}
	// From here on, whoever asked may leave.
	_, err = m.Fleet.EditApply(context.WithoutCancel(ctx), v.ID, agentproto.EditArgs{
		ID: e.ID, Path: in.Path, Old: in.Old, New: in.New, Version: p.Version, Approved: person, State: p.State})
	if err != nil {
		if refused(err) && strings.Contains(err.Error(), agentproto.NotBack) {
			m.record(ctx, e, v.Name, actor)
			m.lost(e, "The change failed once written", err)
			return *e, errors.New(e.Message)
		}
		if refused(err) {
			m.set(e, Failed, err.Error())
			return *e, err
		}
		if errors.Is(err, fleet.ErrLookSlow) {
			err = fleet.Unanswered(err)
		}
		held = true
		e.quiet = false // whoever asked does not wait for how this ends
		now := *e
		go func() {
			defer release()
			m.unwrite(e)
		}()
		return now, fmt.Errorf("The machine stopped answering while the file was being written. Farranest leaves it as it was as soon as it answers: %w", err)
	}
	m.record(ctx, e, v.Name, actor)
	m.set(e, Restarting, "")
	held = true
	end := make(chan Edit, 1)
	now := *e
	go func() {
		m.finish(e)
		out := *e
		release()
		end <- out
	}()
	select {
	case out := <-end:
		if out.Status != Done && out.Status != Restarting && out.Status != Checking {
			return out, errors.New(out.Message)
		}
		return out, nil
	case <-ctx.Done():
		return now, nil
	}
}

// record puts a written change in the audit log, from where it is undone.
func (m *Manager) record(ctx context.Context, e *Edit, name, actor string) {
	e.AuditID = m.Audit.Record(context.WithoutCancel(ctx), actor, "app.edit", "container:"+e.Container, fmt.Sprintf("Changed %s of %s", e.Path, name), audit.NewUndo("app.edit", undoData{e.ID}))
}

// gitWait is for reading the file and opening its pull request.
const gitWait = 2 * time.Minute

// propose opens the pull request of a file that is in git. What is deployed
// changes when someone merges it.
func (m *Manager) propose(ctx context.Context, e *Edit, p Preview, loc upd.Location, in Input, actor string) error {
	// Whoever asked may leave: a pull request that opens has to be known.
	ctx = context.WithoutCancel(ctx)
	out, cancel := context.WithTimeout(ctx, gitWait)
	defer cancel()
	g := m.git()
	f, err := g.ReadFile(out, loc.Repo, loc.Branch, loc.Path)
	if err != nil {
		return err
	}
	if f == nil {
		return fmt.Errorf("%s is no longer in %s", loc.Path, loc.Repo)
	}
	c, err := maskedit.Apply(p.Kind, loc.Path, string(f.Content), in.Old, in.New)
	if err != nil {
		return fmt.Errorf("In git the file is not the same as on the machine: %w", err)
	}
	here, err := m.Fleet.LookFile(out, e.Container, in.Path)
	if err != nil {
		return err
	}
	if here.Version != p.Version {
		return ErrMoved
	}
	if !maskedit.SameChange(maskedit.Edit{Before: here.Content, After: strings.Replace(here.Content, in.Old, in.New, 1)}, c) {
		return ErrGitDiffers
	}
	f.Content = []byte(c.Raw)
	what := fmt.Sprintf("Change %s", loc.Path)
	ch, err := g.ProposeFiles(out, loc.Repo, loc.Branch, "edit-"+e.ID[:8], []upd.RepoFile{*f}, what, "Proposed from Farranest for "+e.Container+".")
	if err != nil {
		return err
	}
	sum := sha256.Sum256(f.Content)
	e.PRURL, e.Status = ch.PRURL, Proposed
	e.data.Change, e.data.Expect = &ch, map[string]string{loc.Path: hex.EncodeToString(sum[:])}
	e.Diff = maskedit.Diff(c.Before, c.After)
	e.data.Diff = e.Diff
	if err := m.insert(ctx, e, actor); err != nil {
		return err
	}
	e.AuditID = m.Audit.Record(ctx, actor, "app.edit", "container:"+e.Container, fmt.Sprintf("Opened a pull request to change %s", e.Path), audit.NewUndo("app.edit", undoData{e.ID}))
	m.set(e, Proposed, "A pull request is open: the change is deployed once someone merges it")
	return nil
}

// refused: the agent answered that it did not do it, or never will.
func refused(err error) bool {
	var said *fleet.LookError
	return errors.As(err, &said) || errors.Is(err, fleet.ErrEditOff) || errors.Is(err, fleet.ErrEditOld) || errors.Is(err, fleet.ErrMeasureOnly) || errors.Is(err, fleet.ErrNotFound)
}

// insist repeats what only fails because the machine can't be reached.
func (m *Manager) insist(ctx context.Context, fn func(context.Context) error) error {
	for wait := m.Times.Poll; ; wait = min(2*wait, time.Minute) {
		err := fn(ctx)
		if err == nil || refused(err) || !sleep(ctx, wait) {
			return err
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// unwrite ends a change nobody knows whether it got written.
func (m *Manager) unwrite(e *Edit) {
	err := m.insist(m.ctx, func(ctx context.Context) error { return m.Fleet.EditRestore(ctx, e.machine, e.ID) })
	switch {
	case m.ctx.Err() != nil:
	case err != nil && strings.Contains(err.Error(), agentproto.NoEdit):
		// The machine keeps the copy of all it writes, unless someone took it.
		m.set(e, Failed, "It was cut short, and the machine keeps nothing of this change: look at the file before asking for it again")
	case err == nil:
		m.set(e, Failed, "It was cut short while writing: the file is as it was")
	default:
		m.lost(e, "It was cut short while writing", err)
	}
}

// finish has the app take the change and checks it. If the hub stops, it
// starts again from here.
func (m *Manager) finish(e *Edit) {
	why := m.up(e)
	if why == "" {
		m.set(e, Checking, "")
		why = m.check(e, true)
	}
	switch {
	case m.ctx.Err() != nil:
	case why != "":
		m.revert(e, why)
	default:
		m.set(e, Done, "The app is running with the change")
	}
}

func (m *Manager) up(e *Edit) string {
	ctx, cancel := context.WithTimeout(m.ctx, m.Times.Up)
	defer cancel()
	if err := m.insist(ctx, func(ctx context.Context) error { return m.Fleet.EditUp(ctx, e.machine, e.ID) }); err != nil {
		return "The app did not start: " + err.Error()
	}
	return ""
}

// check says what is wrong with the app, "" if nothing.
func (m *Manager) check(e *Edit, monitors bool) string {
	began := time.Now()
	var since time.Time // running like this
	var id string
	why := "The container could not be looked at"
	for {
		d, err := m.Fleet.LookContainer(m.ctx, e.Container)
		now := time.Now()
		switch run := fmt.Sprint(d.ID, d.StartedAt, d.RestartCount); {
		case err != nil:
			since = time.Time{}
		case d.State != "running":
			since, why = time.Time{}, fmt.Sprintf("The container does not stay running (%s, exit code %d)", d.State, d.ExitCode)
		case d.Health != nil && d.Health.Status == "unhealthy":
			return "The container's healthcheck says it is unhealthy"
		case since.IsZero() || run != id:
			since, id, why = now, run, "The container keeps restarting"
		case now.Sub(since) >= m.Times.Settle:
			if d.Health == nil || d.Health.Status != "starting" {
				// Not before: its monitor would say "recovered" of an app that
				// is still falling.
				if m.Forget != nil {
					m.Forget(e.Container)
				}
				if monitors {
					return m.probe(e)
				}
				return ""
			}
			if now.Sub(began) >= m.Times.Health {
				return "The container's healthcheck did not pass in time"
			}
		}
		if since.IsZero() || now.Sub(since) < m.Times.Settle {
			if now.Sub(began) >= m.Times.Start {
				return why
			}
		}
		if !sleep(m.ctx, m.Times.Poll) {
			return ""
		}
	}
}

func (m *Manager) probe(e *Edit) string {
	end := time.Now().Add(m.Times.Monitor)
	ids := m.Monitors(e.Container)
	for _, id := range ids {
		for {
			ok, what := m.Probe(m.ctx, id)
			if ok {
				break
			}
			if time.Now().After(end) {
				return "Its monitor still fails: " + what
			}
			if !sleep(m.ctx, m.Times.Poll) {
				return ""
			}
		}
	}
	if m.Recheck != nil {
		for _, id := range ids {
			m.Recheck(m.ctx, id)
		}
	}
	return ""
}

// revert puts the file back and has the app take it.
func (m *Manager) revert(e *Edit, why string) {
	m.set(e, Reverting, why)
	err := m.insist(m.ctx, func(ctx context.Context) error { return m.Fleet.EditRestore(ctx, e.machine, e.ID) })
	if m.ctx.Err() != nil {
		return
	}
	if err != nil {
		m.lost(e, why, err)
		return
	}
	bad := m.up(e)
	if bad == "" && e.data.Worked {
		bad = m.check(e, false)
	}
	if m.ctx.Err() != nil {
		return
	}
	m.Audit.Reverted(m.ctx, e.AuditID, "system")
	m.Audit.Record(m.ctx, "system", "app.edit.reverted", "container:"+e.Container, fmt.Sprintf("Put %s back as it was: %s", e.Path, why), nil)
	if bad != "" {
		m.set(e, Reverted, fmt.Sprintf("%s. The file is back as it was, but the app still fails: %s", why, bad))
		m.tell(e, "A change of %s was undone, but the app still fails")
		return
	}
	if !e.data.Worked {
		m.set(e, Reverted, why+". The file is back as it was. The app was already failing before the change")
		return
	}
	m.set(e, Reverted, why+". The file is back as it was and the app runs with it")
}

// lost: a person has to look at it.
func (m *Manager) lost(e *Edit, why string, err error) {
	m.set(e, RevertFailed, fmt.Sprintf("%s. It could not be undone: %v", why, err))
	m.tell(e, "A change of %s could not be undone")
}

func (m *Manager) tell(e *Edit, title string) {
	if m.Notify != nil && !e.quiet {
		m.Notify(notify.Notification{Kind: "app.edit", Severity: notify.SeverityWarning, Tags: []string{"warning"},
			Title: fmt.Sprintf(title, name(e.Container)), Message: e.Message})
	}
}

func name(container string) string {
	_, n, _ := strings.Cut(container, ":")
	return n
}

type undoData struct {
	ID string `json:"id"`
}

// undo is the handler of the audit log.
func (m *Manager) undo(ctx context.Context, raw json.RawMessage) error {
	if m.ReadOnly {
		return ErrOnly
	}
	var d undoData
	json.Unmarshal(raw, &d)
	list, err := m.query(ctx, `id=?`, d.ID)
	if err != nil || len(list) != 1 {
		return errors.Join(errors.New("This change is no longer known"), err)
	}
	e := list[0]
	release, ok := m.Turns.Hold(e.data.Turn)
	if !ok {
		return ErrBusy
	}
	defer release()
	// It may have ended meanwhile.
	if list, err = m.query(ctx, `id=?`, d.ID); err != nil || len(list) != 1 {
		return errors.Join(errors.New("This change is no longer known"), err)
	}
	switch e = list[0]; e.Status {
	case Done, RevertFailed:
	case Proposed:
		return m.undoGit(ctx, e)
	default:
		return errors.New("This change is already undone")
	}
	status, message := e.Status, e.Message
	m.set(e, Reverting, "Undone")
	if err := m.Fleet.EditRestore(context.WithoutCancel(ctx), e.machine, e.ID); err != nil {
		m.set(e, status, message)
		return err
	}
	why := m.up(e)
	if why == "" && e.data.Worked {
		why = m.check(e, false)
	}
	if m.ctx.Err() != nil {
		return m.ctx.Err()
	}
	if why != "" {
		err := fmt.Errorf("The file is back as it was, but the app still fails: %s", why)
		m.set(e, Reverted, err.Error())
		return &audit.Undone{Err: err}
	}
	m.set(e, Reverted, "Undone")
	return nil
}

func (m *Manager) undoGit(ctx context.Context, e *Edit) error {
	g := m.git()
	if g == nil || e.data.Change == nil {
		return errors.New("There is no git server set up now")
	}
	st, err := g.Status(ctx, *e.data.Change)
	if err != nil {
		return err
	}
	switch {
	case st.Merged:
		if _, err := g.RestoreFiles(ctx, *e.data.Change, e.data.Expect, "Undo the change of "+path.Base(e.Path)); err != nil {
			return err
		}
	case !st.Closed:
		return errors.New("Its pull request is still open: close it instead")
	}
	m.set(e, Reverted, "Undone")
	return nil
}

func (m *Manager) insert(ctx context.Context, e *Edit, actor string) error {
	b, _ := json.Marshal(e.data)
	_, err := m.DB.ExecContext(ctx, `INSERT INTO app_edits(id,container,machine,path,status,message,actor,data,at) VALUES(?,?,?,?,?,?,?,?,?)`,
		e.ID, e.Container, e.machine, e.Path, e.Status, e.Message, actor, string(b), e.At.UnixMilli())
	return err
}

func (m *Manager) set(e *Edit, status, message string) {
	e.Status, e.Message = status, message
	var finished any
	switch status {
	case Writing, Restarting, Checking, Reverting:
	default:
		finished = time.Now().UnixMilli()
	}
	if _, err := m.DB.Exec(`UPDATE app_edits SET status=?, message=?, audit_id=?, finished=? WHERE id=?`, status, message, e.AuditID, finished, e.ID); err != nil {
		m.Log.Error("app edit not saved", "id", e.ID, "status", status, "err", err)
		return
	}
	// Not when it could not be undone: a person may need the copy.
	if status == Done || status == Failed || status == Reverted {
		m.end(e)
	}
}

func (m *Manager) query(ctx context.Context, where string, args ...any) ([]*Edit, error) {
	rows, err := m.DB.QueryContext(ctx, `SELECT id,container,machine,path,status,message,data,at,audit_id FROM app_edits WHERE `+where+` ORDER BY at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Edit
	for rows.Next() {
		e := &Edit{}
		var raw string
		var at int64
		if err := rows.Scan(&e.ID, &e.Container, &e.machine, &e.Path, &e.Status, &e.Message, &raw, &at, &e.AuditID); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &e.data); err != nil {
			return nil, err
		}
		e.At, e.Service, e.Diff = time.UnixMilli(at), e.data.Service, e.data.Diff
		if e.data.Change != nil {
			e.PRURL = e.data.Change.PRURL
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func newID() string {
	b := make([]byte, 12)
	rand.Read(b)
	return hex.EncodeToString(b)
}
