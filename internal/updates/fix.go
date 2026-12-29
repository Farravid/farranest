package updates

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/gitops"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/upd"
)

// Phase 6: the update assistant (docs/architecture/updates.md). After an update fails
// and is reverted, the AI proposes a
// change of the compose or .env; Farranest checks it against the files and applies
// it only as a pull request a person merges. The PR is a new update run, so
// the fix is deployed, verified and reverted like any update.

// Fix states. merged and closed come from the PR run.
const (
	FixProposed  = "proposed"
	FixPROpen    = "pr_open"
	FixMerged    = "merged"
	FixClosed    = "closed"
	FixDiscarded = "discarded"
	FixFailed    = "failed"
	// A fix on a host compose (third-party app) has no PR: it is applied.
	FixApplying = "applying"
	FixApplied  = "applied"
)

type FixFileView struct {
	Path string     `json:"path"`
	Kind string     `json:"kind"` // compose, env
	Diff []DiffLine `json:"diff"`
}

// Fix is the API view (contract UpdateFix).
type Fix struct {
	ID          int64         `json:"id"`
	RunID       int64         `json:"runId"`
	ContainerID string        `json:"containerId"`
	State       string        `json:"state"`
	Explanation string        `json:"explanation"`
	Confidence  string        `json:"confidence"`
	Model       string        `json:"model"`
	Files       []FixFileView `json:"files"`
	PR          *PR           `json:"pr"`
	// PRRunID is the update run that opened the PR and deploys the fix.
	PRRunID   *int64    `json:"prRunId"`
	CreatedAt time.Time `json:"createdAt"`
	Error     *string   `json:"error"`
}

// FixRef is UpdateRun.fix.
type FixRef struct {
	ID    int64  `json:"id"`
	State string `json:"state"`
}

// fixData is what is stored: the view plus what rebuilding the change needs.
// Nothing here holds a secret value: the AI only saw masked files, and file
// hashes stay out of the API (a hash of a .env could be brute-forced).
type fixData struct {
	Fix
	Answer  *upd.FixAnswer    `json:"answer,omitempty"`
	Loc     *upd.Location     `json:"location,omitempty"`
	Host    *upd.HostLocation `json:"hostLocation,omitempty"`
	Image   string            `json:"image,omitempty"`
	ToTag   string            `json:"toTag,omitempty"`
	Kinds   map[string]string `json:"kinds,omitempty"`   // every file read → compose/env
	Sources map[string]string `json:"sources,omitempty"` // every file read → blob sha
	After   map[string]string `json:"after,omitempty"`   // changed file → sha256 written
}

// saveFix never writes After: only the run that opens the PR knows it
// (saveFixAfter), and OpenFixPR saves its copy, read before that run started,
// at the same time. Keeping the stored After means a late writer can't erase
// what a revert needs.
func (m *Manager) saveFix(ctx context.Context, d *fixData) error {
	var prRun any
	if d.PRRunID != nil {
		prRun = *d.PRRunID
	}
	b, _ := json.Marshal(d)
	if d.ID == 0 {
		// Row and data in one statement: a reader never finds the row empty.
		// The stored data has no id yet; loadFix takes it from the row.
		res, err := m.DB.ExecContext(ctx, `INSERT INTO update_fixes(run_id,pr_run_id,container_id,state,created_at,data) VALUES(?,?,?,?,?,?)`,
			d.RunID, prRun, d.ContainerID, d.State, d.CreatedAt.UnixMilli(), string(b))
		if err != nil {
			return err
		}
		d.ID, _ = res.LastInsertId()
	} else if _, err := m.DB.ExecContext(ctx, `UPDATE update_fixes SET pr_run_id=?1, state=?2,
		data=CASE WHEN data -> '$.after' IS NULL THEN ?3 ELSE json_set(?3, '$.after', data -> '$.after') END WHERE id=?4`, prRun, d.State, string(b), d.ID); err != nil {
		return err
	}
	m.publish("update", map[string]any{"containerId": d.ContainerID, "runId": d.RunID, "fixId": d.ID, "state": d.State})
	return nil
}

// saveFixAfter stores only the files a fix PR changed; the rest of the row
// belongs to OpenFixPR, which may be saving it right now.
func (m *Manager) saveFixAfter(ctx context.Context, id int64, after map[string]string) error {
	b, _ := json.Marshal(after)
	_, err := m.DB.ExecContext(ctx, `UPDATE update_fixes SET data=json_set(data, '$.after', json(?)) WHERE id=?`, string(b), id)
	return err
}

func (m *Manager) loadFix(ctx context.Context, where string, args ...any) (*fixData, error) {
	var raw string
	var id int64
	err := m.DB.QueryRowContext(ctx, `SELECT id, data FROM update_fixes `+where+` ORDER BY id DESC LIMIT 1`, args...).Scan(&id, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var d fixData
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		return nil, err
	}
	d.ID = id
	m.derive(ctx, &d.Fix)
	return &d, nil
}

// derive fills a fix's state and PR from the run that carries its PR.
func (m *Manager) derive(ctx context.Context, f *Fix) {
	if f.Files == nil {
		f.Files = []FixFileView{}
	}
	if f.PRRunID == nil || f.State == FixDiscarded {
		return
	}
	runs := m.queryRuns(ctx, `WHERE id=?`, *f.PRRunID)
	if len(runs) == 0 {
		return
	}
	r := runs[0]
	f.PR = r.PR
	switch {
	case r.PR != nil && r.PR.State == "merged":
		f.State = FixMerged
	case r.PR != nil && r.PR.State == "closed":
		f.State = FixClosed
	case r.PR != nil:
		f.State = FixPROpen
	case r.Mode == "compose" && r.State == RSucceeded:
		f.State = FixApplied
	case r.Mode == "compose" && !finished(r.State):
		f.State = FixApplying
	case finished(r.State):
		f.State = FixFailed
		f.Error = r.Diagnosis
	default:
		f.State = FixPROpen // the PR is being opened
	}
}

// attachFixes fills Run.Fix: the proposal made for a failed run, or the fix
// a PR run carries.
func (m *Manager) attachFixes(ctx context.Context, runs []Run) {
	for i := range runs {
		r := &runs[i]
		r.Fix = nil
		d, err := m.loadFix(ctx, `WHERE run_id=? OR pr_run_id=?`, r.ID, r.ID)
		if r.FixID != 0 {
			d, err = m.loadFix(ctx, `WHERE id=?`, r.FixID)
		}
		if err == nil {
			r.Fix = &FixRef{ID: d.ID, State: d.State}
		}
	}
}

// FixForRun is GET /updates/runs/{id}/fix.
func (m *Manager) FixForRun(ctx context.Context, runID int64) (Fix, error) {
	d, err := m.loadFix(ctx, `WHERE run_id=? OR pr_run_id=?`, runID, runID)
	if err != nil {
		return Fix{}, err
	}
	return d.Fix, nil
}

// GetFix is one fix by id.
func (m *Manager) GetFix(ctx context.Context, id int64) (Fix, error) {
	d, err := m.loadFix(ctx, `WHERE id=?`, id)
	if err != nil {
		return Fix{}, err
	}
	return d.Fix, nil
}

func (m *Manager) fixGit() (upd.FixGit, error) {
	g := m.gitops()
	if g == nil {
		return nil, &ApplyError{"no_repo", "The git repository is not configured: the assistant proposes fixes as PRs in your repo"}
	}
	fg, ok := g.(upd.FixGit)
	if !ok {
		return nil, &ApplyError{"no_repo", "This git server does not allow proposing fixes"}
	}
	return fg, nil
}

const maxFixFile = 256 << 10

// readFixFiles reads the compose and its env files at the branch head.
func (m *Manager) readFixFiles(ctx context.Context, fg upd.FixGit, loc upd.Location) ([]*fixFile, error) {
	comp, err := fg.ReadFile(ctx, loc.Repo, loc.Branch, loc.Path)
	if err != nil {
		return nil, fmt.Errorf("could not read %s: %w", loc.Path, err)
	}
	if comp == nil {
		return nil, fmt.Errorf("%s is no longer in the repo", loc.Path)
	}
	files := []*fixFile{{Path: loc.Path, Kind: "compose", SHA: comp.SHA, Real: string(comp.Content)}}
	for _, p := range envFiles(loc.Path, comp.Content, loc.Service) {
		f, err := fg.ReadFile(ctx, loc.Repo, loc.Branch, p)
		if err != nil {
			return nil, fmt.Errorf("could not read %s: %w", p, err)
		}
		if f != nil {
			files = append(files, &fixFile{Path: p, Kind: "env", SHA: f.SHA, Real: string(f.Content)})
		}
	}
	for _, f := range files {
		if len(f.Real) > maxFixFile {
			return nil, fmt.Errorf("%s is too big to propose a fix", f.Path)
		}
		f.Masked = maskFor(f.Kind, f.Real)
	}
	return files, nil
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// fixContext is the untrusted text the AI gets: why it failed, the error
// lines of the logs and the release notes.
func (m *Manager) fixContext(ctx context.Context, run Run, image string) (diagnosis string, logs []string, notes string) {
	var parts []string
	if run.Diagnosis != nil {
		parts = append(parts, *run.Diagnosis)
	}
	for _, st := range run.Steps {
		if st.Status == "failed" && st.Message != "" {
			parts = append(parts, st.Name+": "+st.Message)
		}
	}
	diagnosis = clip(strings.Join(parts, "\n"), 4000)
	if m.Inventory != nil {
		if lines, err := m.Inventory.Logs(ctx, run.ContainerID, 500); err == nil {
			for _, l := range lines {
				if errLine.MatchString(l.Line) {
					logs = append(logs, clip(l.Line, 300))
				}
			}
			if len(logs) > 30 {
				logs = logs[len(logs)-30:]
			}
		}
	}
	if m.Notes != nil && m.Registry != nil {
		if ref, err := upd.ParseImageRef(image); err == nil {
			ref.Tag, ref.Digest = run.To.Tag, ""
			if mf, err := m.Registry.Resolve(ctx, ref); err == nil {
				if n, err := m.Notes.Notes(ctx, mf.Labels["org.opencontainers.image.source"], run.To.Tag); err == nil && n != nil {
					notes = clip(n.Title+"\n"+n.Body, 6000)
				}
			}
		}
	}
	return diagnosis, logs, notes
}

// ProposeFix asks the AI for a fix of a failed run (POST /updates/runs/{id}/fix).
// A proposal the AI couldn't make, or that doesn't fit the files, is kept as
// "failed" with the reason; upd.ErrAIOff is returned as an error.
func (m *Manager) ProposeFix(ctx context.Context, runID int64, actor Actor) (Fix, error) {
	run, err := m.Run(ctx, runID)
	if err != nil {
		return Fix{}, err
	}
	if run.State != RFailed && run.State != RReverted || run.Superseded {
		return Fix{}, &ApplyError{"not_failed", "A fix is only proposed for an update that failed and was rolled back"}
	}
	it := m.cached(run.ContainerID)
	if it == nil {
		return Fix{}, ErrNotFound
	}
	if it.CurrentTag != run.stayedOn() {
		return Fix{}, &ApplyError{"stale", fmt.Sprintf("The container is no longer on %s: this update is old", run.stayedOn())}
	}
	if prev, err := m.loadFix(ctx, `WHERE run_id=?`, runID); err == nil && (prev.State == FixPROpen || prev.State == FixMerged || prev.State == FixApplying || prev.State == FixApplied) {
		return Fix{}, &ApplyError{"fix_open", "A fix is already in progress or applied for this update"}
	}
	if m.Fixer == nil {
		return Fix{}, upd.ErrAIOff
	}
	t, err := m.target(ctx, run.ContainerID)
	if err != nil {
		return Fix{}, err
	}
	d := &fixData{Fix: Fix{RunID: run.ID, ContainerID: run.ContainerID, State: FixProposed, Files: []FixFileView{}, CreatedAt: m.now()},
		Image: t.Image, ToTag: run.To.Tag, Kinds: map[string]string{}, Sources: map[string]string{}}
	var files []*fixFile
	var composePath, service string
	if run.Mode == "compose" {
		h := m.host()
		hl, lerr := m.hostLocate(ctx, t)
		if gitops.IsNeedsPerson(lerr) {
			return Fix{}, &ApplyError{"no_compose", fmt.Sprintf("Farranest cannot change this container's compose file (%s)", lerr)}
		}
		if h == nil || hl == nil || hl.Line == 0 {
			return Fix{}, &ApplyError{"no_compose", "Farranest cannot change the compose file of this container on its machine"}
		}
		if files, err = m.readHostFixFiles(ctx, h, *hl); err != nil {
			return Fix{}, &ApplyError{"compose", err.Error()}
		}
		d.Host, composePath, service = hl, hl.Path, hl.Service
	} else {
		fg, err := m.fixGit()
		if err != nil {
			return Fix{}, err
		}
		loc, _ := m.locate(ctx, t)
		if loc == nil || loc.Line == 0 {
			return Fix{}, &ApplyError{"no_repo", "The compose file of this container is not in a git repo that Farranest can change"}
		}
		if files, err = m.readFixFiles(ctx, fg, *loc); err != nil {
			return Fix{}, &ApplyError{"repo", err.Error()}
		}
		d.Loc, composePath, service = loc, loc.Path, loc.Service
	}
	diag, logs, notes := m.fixContext(ctx, run, t.Image)
	req := upd.FixRequest{Image: t.Image, Service: service, FromTag: run.From.Tag, ToTag: run.To.Tag, Diagnosis: diag, Logs: logs, Notes: notes,
		Subject: fmt.Sprintf("%s %s → %s", run.Name, run.From.Tag, run.To.Tag), Link: fmt.Sprintf("/updates/runs/%d", run.ID), Ref: fmt.Sprintf("run:%d", run.ID)}
	for _, f := range files {
		req.Files = append(req.Files, upd.FixFile{Path: f.Path, Kind: f.Kind, Content: f.Masked})
		d.Kinds[f.Path], d.Sources[f.Path] = f.Kind, f.SHA
	}
	ans, err := m.Fixer.ProposeFix(ctx, req)
	if errors.Is(err, upd.ErrAIOff) {
		return Fix{}, err
	}
	fail := func(msg string) (Fix, error) {
		d.State = FixFailed
		d.Error = &msg
		if err := m.saveFix(ctx, d); err != nil {
			return Fix{}, err
		}
		m.audit(ctx, actor.Name, "update.fix", fmt.Sprintf("update_fix:%d", d.ID), fmt.Sprintf("The AI could not propose a fix for “%s” %s", run.Name, run.To.Tag))
		return d.Fix, nil
	}
	if err != nil {
		return fail(fmt.Sprintf("The AI could not propose a fix: %s", err))
	}
	d.Answer = &ans
	d.Explanation, d.Confidence, d.Model = ans.Explanation, ans.Confidence, ans.Model
	from, to, err := fixRefs(t.Image, run.To.Tag)
	if err != nil {
		return fail(err.Error())
	}
	changed, err := applyAnswer(files, ans, composePath, service, from, to)
	if err != nil {
		return fail(fmt.Sprintf("The AI proposal cannot be applied: %s", err))
	}
	for _, f := range changed {
		d.Files = append(d.Files, FixFileView{Path: f.Path, Kind: f.Kind, Diff: lineDiff(f.Masked, f.NewShown)})
	}
	if err := m.saveFix(ctx, d); err != nil {
		return Fix{}, err
	}
	m.audit(ctx, actor.Name, "update.fix", fmt.Sprintf("update_fix:%d", d.ID),
		fmt.Sprintf("AI fix proposal for “%s” %s (%d files)", run.Name, run.To.Tag, len(d.Files)))
	return d.Fix, nil
}

// stayedOn is the version a failed run left running.
func (r Run) stayedOn() string {
	if r.KeptNew {
		return r.To.Tag
	}
	return r.From.Tag
}

func fixRefs(image, tag string) (upd.ImageRef, upd.ImageRef, error) {
	from, err := upd.ParseImageRef(image)
	if err != nil {
		return from, from, err
	}
	to := from
	to.Tag, to.Digest = tag, ""
	return from, to, nil
}

// rebuildFix reads the files again and re-applies the stored proposal. If
// any file changed since the proposal, it refuses: the person should look at
// a new one.
func (m *Manager) rebuildFix(ctx context.Context, fg upd.FixGit, d *fixData) ([]*fixFile, error) {
	if d.Answer == nil || d.Loc == nil {
		return nil, errors.New("the proposal is incomplete")
	}
	files, err := m.readFixFiles(ctx, fg, *d.Loc)
	if err != nil {
		return nil, err
	}
	if len(files) != len(d.Sources) {
		return nil, errors.New("the service files changed since the proposal: generate it again")
	}
	for _, f := range files {
		if d.Sources[f.Path] != f.SHA {
			return nil, fmt.Errorf("%s changed since the proposal: generate it again", f.Path)
		}
	}
	from, to, err := fixRefs(d.Image, d.ToTag)
	if err != nil {
		return nil, err
	}
	return applyAnswer(files, *d.Answer, d.Loc.Path, d.Loc.Service, from, to)
}

// OpenFixPR starts the run that opens the PR (POST /updates/fixes/{id}/pr).
// person: as for Apply, a key asking for a risky version gets
// ApplyError{Code: "approval_required"}.
func (m *Manager) OpenFixPR(ctx context.Context, fixID int64, actor Actor, person bool) (Fix, error) {
	d, err := m.loadFix(ctx, `WHERE id=?`, fixID)
	if err != nil {
		return Fix{}, err
	}
	if d.State != FixProposed {
		return Fix{}, &ApplyError{"fix_state", "This proposal is no longer pending"}
	}
	run, err := m.Run(ctx, d.RunID)
	if err != nil {
		return Fix{}, err
	}
	it := m.cached(run.ContainerID)
	if it == nil {
		return Fix{}, ErrNotFound
	}
	if it.CurrentTag != run.stayedOn() {
		return Fix{}, &ApplyError{"stale", fmt.Sprintf("The container is no longer on %s: generate the proposal again", run.stayedOn())}
	}
	if r := m.activeRunFor(ctx, run.ContainerID); r != nil {
		return Fix{}, &ApplyError{"busy", "An update is already in progress for this container"}
	}
	if d.Host == nil {
		if _, err := m.fixGit(); err != nil {
			return Fix{}, err
		}
	}
	change := m.Classify(run.From.Tag, run.To.Tag)
	var db *Database
	if run.Database != nil && !run.KeptNew {
		db, change = run.Database, "major"
	}
	if !person && actor.Kind != "system" && keyNeedsPerson(run.Assessment, change) {
		return Fix{}, &ApplyError{"approval_required", fmt.Sprintf("This change (%s, %s) needs a person's approval", changeWord(change), riskWord(run.Assessment))}
	}
	// A git fix is a PR that a person merges. A host fix is written into the
	// compose on the machine and brought up at once, and the AI that wrote it
	// read untrusted text: a key can only ask for it.
	if d.Host != nil && !person {
		return Fix{}, &ApplyError{"approval_required", "Applying an AI fix to the compose on the host needs a person's approval"}
	}
	pr, err := m.start(ctx, it, run.To, run.Assessment, run.NotesURL, change, actor, nil, d.ID, db)
	if err != nil {
		return Fix{}, err
	}
	d.PRRunID = &pr.ID
	d.State = FixPROpen
	what := fmt.Sprintf("Opens a PR with the fix for “%s” %s", run.Name, run.To.Tag)
	if d.Host != nil {
		d.State = FixApplying
		what = fmt.Sprintf("Applies the fix for “%s” %s in the host's compose file", run.Name, run.To.Tag)
	}
	if err := m.saveFix(ctx, d); err != nil {
		return Fix{}, err
	}
	m.audit(ctx, actor.Name, "update.fix.pr", fmt.Sprintf("update_fix:%d", d.ID), what)
	return m.GetFix(ctx, d.ID)
}

// FixOnHost: the proposal changes a compose on a machine (not a git repo).
func (m *Manager) FixOnHost(ctx context.Context, fixID int64) bool {
	d, err := m.loadFix(ctx, `WHERE id=?`, fixID)
	return err == nil && d.Host != nil
}

// DiscardFix drops a pending proposal.
func (m *Manager) DiscardFix(ctx context.Context, fixID int64, actor Actor) (Fix, error) {
	d, err := m.loadFix(ctx, `WHERE id=?`, fixID)
	if err != nil {
		return Fix{}, err
	}
	if d.State != FixProposed && d.State != FixFailed {
		return Fix{}, &ApplyError{"fix_state", "This proposal is already being applied or has a PR"}
	}
	was := d.State
	proposed := was == FixProposed
	d.State = FixDiscarded
	if err := m.saveFix(ctx, d); err != nil {
		return Fix{}, err
	}
	m.auditUndo(ctx, actor.Name, "update.fix.discard", fmt.Sprintf("update_fix:%d", d.ID), "Discards the fix proposal",
		audit.NewUndo("update.fix.state", fixUndo{d.ID, was}))
	// A person turning down what the agent proposed is a correction; dropping
	// a proposal that failed is not.
	if m.Agents != nil && actor.Kind != "system" && proposed {
		name := d.ContainerID
		if run, err := m.Run(ctx, d.RunID); err == nil {
			name = run.Name + " " + run.To.Tag
		}
		m.Agents.Correct(ctx, perfiles.Correction{Agent: "updates", Mode: "fix", Ref: fmt.Sprintf("run:%d", d.RunID),
			By: actor.Name, Kind: "fix_discarded",
			Link:    fmt.Sprintf("/updates/runs/%d", d.RunID),
			Summary: fmt.Sprintf("%s discarded the fix proposed for %s", actor.Name, name)})
	}
	return d.Fix, nil
}

// --- inside the run that carries a fix ---

func sha256hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// openFix is the "pr" step of a fix run: the proposal, rebuilt on the
// current files, as a branch and a pull request. The run then parks.
func (x *exec) openFix(ctx context.Context) bool {
	x.step("pr", "running", "")
	fg, err := x.m.fixGit()
	if err != nil {
		x.step("pr", "failed", err.Error())
		x.fail(ctx, err.Error())
		return false
	}
	d, err := x.m.loadFix(ctx, `WHERE id=?`, x.run.FixID)
	if err != nil {
		x.step("pr", "failed", "The proposal was not found")
		x.fail(ctx, "The fix proposal was not found")
		return false
	}
	files, err := x.m.rebuildFix(ctx, fg, d)
	if err != nil {
		x.step("pr", "failed", err.Error())
		x.fail(ctx, fmt.Sprintf("Could not prepare the fix: %s", err))
		return false
	}
	var out []upd.RepoFile
	var names []string
	d.After = map[string]string{}
	for _, f := range files {
		out = append(out, upd.RepoFile{Path: f.Path, Content: []byte(f.NewReal), SHA: f.SHA})
		names = append(names, f.Path)
		d.After[f.Path] = sha256hex(f.NewReal)
	}
	title := fmt.Sprintf("farranest: fix for %s %s (proposed by AI)", x.it.Name, x.run.To.Tag)
	body := fmt.Sprintf("%s\n\nVersion %s of %s failed and was rolled back (update #%d). This proposal was made by Farranest's AI (%s, confidence %s); secret values never left Farranest. Review the change before merging it: once merged, Farranest deploys it, verifies it and undoes it if it fails again.",
		d.Explanation, x.run.To.Tag, x.it.Name, d.RunID, d.Model, d.Confidence)
	ch, err := fg.ProposeFiles(ctx, d.Loc.Repo, d.Loc.Branch, "fix-"+d.Loc.Service+"-"+x.run.To.Tag, out, title, body)
	if err != nil {
		x.step("pr", "failed", err.Error())
		x.fail(ctx, fmt.Sprintf("Could not open the PR in the git repository: %s", err))
		return false
	}
	if err := x.m.saveFixAfter(ctx, d.ID, d.After); err != nil {
		x.m.log().Warn("the fix was not saved", "fix", d.ID, "err", err)
	}
	x.run.Change = &ch
	x.run.PR = &PR{Number: ch.PRNumber, URL: ch.PRURL, State: "open"}
	x.step("pr", "ok", fmt.Sprintf("Pull request #%d opened with the fix (%s)", ch.PRNumber, strings.Join(names, ", ")))
	x.step("merge", "running", "Waiting for someone to review and merge the PR")
	x.state(RPROpen)
	x.closeMaintenance(ctx)
	return false
}

// revertFix puts the files back as they were before the fix was merged.
func (x *exec) revertFix(ctx context.Context, reason string) {
	fg, err := x.m.fixGit()
	if err != nil || x.run.Change == nil {
		x.revertFailed(ctx, reason, "the fix cannot be undone: the git server is not available")
		return
	}
	d, err := x.m.loadFix(ctx, `WHERE id=?`, x.run.FixID)
	if err != nil || len(d.After) == 0 {
		x.revertFailed(ctx, reason, "it is not known which files the fix changed")
		return
	}
	x.quiet(ctx, x.deployTimeout())
	ch, err := fg.RestoreFiles(ctx, *x.run.Change, d.After, fmt.Sprintf("Revert: farranest: fix for %s %s (%s)", x.it.Name, x.run.To.Tag, reason))
	if err != nil {
		x.revertFailed(ctx, reason, err.Error())
		return
	}
	x.run.RevertCommit = &Commit{SHA: ch.CommitSHA, URL: ch.CommitURL}
	x.m.saveRun(ctx, x.run)
	back := x.ref
	back.Tag, back.Digest = x.run.From.Tag, ""
	x.addStep("revert", "running", fmt.Sprintf("Commit %s that leaves the files as they were", short(ch.CommitSHA)))
	if !x.waitDeploy(ctx, back, "revert") {
		x.revertFailed(ctx, reason, "the commit that undoes the fix was made, but the previous version was not deployed again")
		return
	}
	x.reverted(ctx, fmt.Sprintf("%s. A commit that undoes the fix was made (%s).", reason, short(ch.CommitSHA)))
}
