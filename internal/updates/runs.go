package updates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/gitops"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/upd"
	"github.com/farravid/farranest/internal/versions"

	"github.com/farravid/farranest/internal/pilotgate"
)

// --- persistence ---

func (m *Manager) saveRun(ctx context.Context, r *Run) error {
	if finished(r.State) && r.EndedAt == nil {
		now := m.now()
		r.EndedAt = &now
	}
	b, _ := json.Marshal(r)
	if r.ID == 0 {
		res, err := m.DB.ExecContext(ctx, `INSERT INTO update_runs(container_id,state,started_at,data) VALUES(?,?,?,?)`, r.ContainerID, r.State, r.StartedAt.UnixMilli(), string(b))
		if err != nil {
			return err
		}
		r.ID, _ = res.LastInsertId()
		b, _ = json.Marshal(r)
	}
	_, err := m.DB.ExecContext(ctx, `UPDATE update_runs SET state=?, data=? WHERE id=?`, r.State, string(b), r.ID)
	m.publish("update", map[string]any{"containerId": r.ContainerID, "runId": r.ID, "state": r.State})
	return err
}

func (m *Manager) queryRuns(ctx context.Context, where string, args ...any) []Run {
	rows, err := m.DB.QueryContext(ctx, `SELECT data FROM update_runs `+where, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		var raw string
		var r Run
		if rows.Scan(&raw) == nil && json.Unmarshal([]byte(raw), &r) == nil {
			out = append(out, r)
		}
	}
	return out
}

// Runs lists runs, newest first (containerID "" = all).
func (m *Manager) Runs(ctx context.Context, containerID string, limit int) ([]Run, error) {
	return m.RunsBefore(ctx, containerID, limit, 0)
}

// RunsBefore is Runs continuing after the run with id before (0: from the newest).
func (m *Manager) RunsBefore(ctx context.Context, containerID string, limit int, before int64) ([]Run, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	where, args := []string{}, []any{}
	if containerID != "" {
		where, args = append(where, `container_id=?`), append(args, containerID)
	}
	if before > 0 {
		where, args = append(where, `(started_at,id) < (SELECT started_at,id FROM update_runs WHERE id=?)`), append(args, before)
	}
	q := ``
	if len(where) > 0 {
		q = `WHERE ` + strings.Join(where, ` AND `) + ` `
	}
	runs := m.queryRuns(ctx, q+`ORDER BY started_at DESC, id DESC LIMIT ?`, append(args, limit)...)
	if runs == nil {
		runs = []Run{}
	}
	m.attachFixes(ctx, runs)
	return runs, nil
}

// Run is one run by id.
func (m *Manager) Run(ctx context.Context, id int64) (Run, error) {
	runs := m.queryRuns(ctx, `WHERE id=?`, id)
	if len(runs) == 0 {
		return Run{}, ErrNotFound
	}
	m.attachFixes(ctx, runs)
	return runs[0], nil
}

// activeRunFor: a run that is doing something now (not finished, not waiting for a person).
func (m *Manager) activeRunFor(ctx context.Context, id string) *Run {
	runs := m.queryRuns(ctx, `WHERE container_id=? AND state NOT IN ('succeeded','failed','reverted','revert_failed','awaiting_approval') ORDER BY id DESC LIMIT 1`, id)
	if len(runs) == 0 {
		return nil
	}
	return &runs[0]
}

// Busy says whether an update of the container is under way.
func (m *Manager) Busy(ctx context.Context, id string) bool { return m.activeRunFor(ctx, id) != nil }

// openRuns is the latest unfinished run of each container, by container id.
type openRuns struct {
	active   map[string]int64 // doing something now
	awaiting map[string]int64 // waiting for a person
}

func (m *Manager) openRuns(ctx context.Context) openRuns {
	out := openRuns{active: map[string]int64{}, awaiting: map[string]int64{}}
	rows, err := m.DB.QueryContext(ctx, `SELECT id, container_id, state FROM update_runs WHERE state NOT IN ('succeeded','failed','reverted','revert_failed') ORDER BY id`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var container, state string
		if rows.Scan(&id, &container, &state) != nil {
			continue
		}
		if state == RAwaiting {
			out.awaiting[container] = id
		} else {
			out.active[container] = id
		}
	}
	return out
}

func (m *Manager) lastRunFor(ctx context.Context, id string) *Run {
	runs := m.queryRuns(ctx, `WHERE container_id=? AND state IN ('succeeded','failed','reverted','revert_failed') ORDER BY id DESC LIMIT 1`, id)
	if len(runs) == 0 {
		return nil
	}
	return &runs[0]
}

// lastFailedFor: the latest finished run, if it failed. A version that failed
// once isn't applied again by itself.
func (m *Manager) lastFailedFor(ctx context.Context, id string) *Run {
	r := m.lastRunFor(ctx, id)
	if r == nil || r.State == RSucceeded || r.Superseded {
		return nil
	}
	if r.Transient && m.transientTries(ctx, r) < maxTransientTries {
		return nil
	}
	return r
}

// maxTransientTries bounds the retries of a version whose pull keeps failing.
const maxTransientTries = 3

// transientTries counts the latest consecutive runs of the same version that
// failed on a transient pull error (r included).
func (m *Manager) transientTries(ctx context.Context, r *Run) int {
	runs := m.queryRuns(ctx, `WHERE container_id=? AND state IN ('succeeded','failed','reverted','revert_failed') ORDER BY id DESC LIMIT ?`, r.ContainerID, maxTransientTries)
	n := 0
	for _, p := range runs {
		if !p.Transient || p.To.Tag != r.To.Tag || p.To.Digest != r.To.Digest {
			break
		}
		n++
	}
	return n
}

// --- windows ---

func parseHM(s string) (int, bool) {
	var h, mi int
	if _, err := fmt.Sscanf(s, "%d:%d", &h, &mi); err != nil || h < 0 || h > 23 || mi < 0 || mi > 59 {
		return 0, false
	}
	return h*60 + mi, true
}

func weekday(t time.Time) int {
	d := int(t.Weekday())
	if d == 0 {
		return 7
	}
	return d
}

// inWindow: now is inside one of the windows (no windows = always).
func inWindow(ws []settings.UpdateWindow, now time.Time) bool {
	if len(ws) == 0 {
		return true
	}
	now = now.In(time.Local)
	minute := now.Hour()*60 + now.Minute()
	for _, w := range ws {
		from, ok1 := parseHM(w.From)
		to, ok2 := parseHM(w.To)
		if !ok1 || !ok2 {
			continue
		}
		day := weekday(now)
		has := func(d int) bool {
			for _, x := range w.Days {
				if x == d {
					return true
				}
			}
			return len(w.Days) == 0
		}
		if from <= to {
			if has(day) && minute >= from && minute < to {
				return true
			}
			continue
		}
		// Crosses midnight: the evening part belongs to today, the morning part to yesterday.
		yday := day - 1
		if yday == 0 {
			yday = 7
		}
		if (has(day) && minute >= from) || (has(yday) && minute < to) {
			return true
		}
	}
	return false
}

// nextWindow is now when inside a window, else the next window start (zero if none).
func nextWindow(ws []settings.UpdateWindow, now time.Time) time.Time {
	if len(ws) == 0 || inWindow(ws, now) {
		return now
	}
	t := now.In(time.Local).Truncate(time.Minute)
	for i := 0; i < 8*24*60; i += 5 {
		c := t.Add(time.Duration(i) * time.Minute)
		if inWindow(ws, c) {
			return c
		}
	}
	return time.Time{}
}

func checkPattern(p string) error {
	if strings.TrimSpace(p) == "" {
		return errors.New("empty")
	}
	_, err := regexp.Compile("^(?:" + p + ")$")
	return err
}

// --- applying ---

// Apply starts an update of one container to tag ("" = the available one).
// person: a person (or the review panel) asked; otherwise the gate applies:
// a key asking for a major the AI didn't clear, «other», a pinned image or a
// database above a patch gets ApplyError{Code: "approval_required"} (the
// API answers 202 with an approval).
func (m *Manager) Apply(ctx context.Context, id, tag string, actor Actor, person bool) (Run, error) {
	return m.apply(ctx, id, tag, "", actor, person)
}

// ApplyApproved applies what a person approved for a key. seen: the warning
// about its database they read in the request ("" = none), which a check may
// have forgotten since.
func (m *Manager) ApplyApproved(ctx context.Context, id, tag, seen string, actor Actor) (Run, error) {
	return m.apply(ctx, id, tag, seen, actor, true)
}

func (m *Manager) apply(ctx context.Context, id, tag, seen string, actor Actor, person bool) (Run, error) {
	it := m.cached(id)
	if it == nil {
		return Run{}, ErrNotFound
	}
	if !m.Settings().Enabled || m.airgapped() {
		return Run{}, &ApplyError{"disabled", "Update checking is turned off (Settings → Update policy)"}
	}
	if it.Strategy.Kind == "pinned" && person == false && actor.Kind == "system" {
		return Run{}, &ApplyError{"pinned", "This image is pinned: Farranest does not touch it by itself"}
	}
	if r := m.activeRunFor(ctx, id); r != nil {
		return *r, nil
	}
	var to Version
	var a *upd.Assessment
	var notes *string
	change := ""
	ref, err := upd.ParseImageRef(it.Image)
	if err != nil {
		return Run{}, &ApplyError{"bad_image", err.Error()}
	}
	switch {
	case it.Available != nil && (tag == "" || tag == it.Available.Tag):
		to = Version{Tag: it.Available.Tag, Digest: it.Available.Digest}
		a, notes, change = it.Assessment, it.NotesURL, it.Available.Change
	case tag != "":
		to = Version{Tag: tag}
		change = m.Classify(ref.Tag, tag)
	default:
		return Run{}, &ApplyError{"nothing_to_apply", "There is no new version to apply"}
	}
	// The last check may be hours old, or from a Farranest that did not look
	// at databases: the tag is read again.
	r := ref
	r.Tag, r.Digest = to.Tag, ""
	mf, err := m.Registry.Resolve(ctx, r)
	if err != nil {
		return Run{}, &ApplyError{"registry", fmt.Sprintf("Could not read that version from the registry: %s", err)}
	}
	db, err := m.dbMajor(ctx, ref, it.CurrentDigest, to.Tag, &mf)
	if err != nil {
		return Run{}, &ApplyError{"registry", fmt.Sprintf("Could not read that version from the registry: %s", err)}
	}
	if db != nil && db.backwards() {
		return Run{}, m.convertedData(ctx, it, to.Tag, db, nil)
	}
	if to.Digest == "" || db != nil {
		// Otherwise the assessed digest stays: a tag that moved since is left
		// to the next check.
		to.Digest = mf.Digest
	}
	stop, known := (*upd.Stop)(nil), true
	if to.Tag != ref.Tag || !versions.IsVersion(ref.Tag) { // 30-apache never leaves its major
		if stop, known, err = m.checkJump(ctx, ref, it.Strategy, it.CurrentDigest, to.Tag, &mf); err != nil {
			return Run{}, &ApplyError{"registry", fmt.Sprintf("Could not read that version from the registry: %s", err)}
		}
	}
	switch {
	case stop != nil:
		return Run{}, jumpError(stop)
	case !known && !person:
		return Run{}, &ApplyError{"approval_required", "Farranest cannot tell whether this version skips a mandatory stop: it needs a person's approval"}
	}
	if db != nil {
		change = "major"
		db.NoCopy = it.Source != "compose"
		if db.NoCopy {
			return Run{}, &ApplyError{"no_copy", fmt.Sprintf("%s Farranest cannot copy this container's data first, because it does not manage its compose file on the machine: do it by hand. %s", db.Why, db.Text)}
		}
		had := it.DatabaseFor(to.Tag)
		shown := had != nil && had.Why == db.Why || seen == db.Why
		if !shown {
			// The check didn't see it (only the image config tells, or the tag
			// moved since). Whoever decides reads it first.
			c := *it
			if c.Available != nil && c.Available.Tag == to.Tag {
				av := *c.Available
				av.Digest, av.Change, av.Database = to.Digest, change, db
				c.Available, c.State, c.EligibleAt = &av, StAwaiting, nil
			} else {
				c.Beyond = &Beyond{Tag: to.Tag, Change: change, Digest: to.Digest, Database: db}
			}
			m.store(ctx, &c)
			m.publish("update", map[string]any{"containerId": id})
		}
		if !person {
			return Run{}, &ApplyError{"approval_required", fmt.Sprintf("%s It needs a person's approval", db.Why)}
		}
		if !shown {
			return Run{}, &ApplyError{"database_major", fmt.Sprintf("%s Nothing was changed: read this and apply it again. %s", db.Why, db.Text)}
		}
	}
	if !person && actor.Kind != "system" {
		if err := m.keyGate(it, change, a); err != nil {
			return Run{}, err
		}
	}
	run, err := m.start(ctx, it, to, a, notes, change, actor, nil, 0, db)
	if err == nil && actor.Kind != "system" {
		m.correctHeld(ctx, it, to.Tag, actor, run.ID)
	}
	return run, err
}

// keyGate: a key gets no more than Farranest alone: a pinned image and a
// database above a patch wait for a person too.
func (m *Manager) keyGate(it *Item, change string, a *upd.Assessment) error {
	ref, _ := upd.ParseImageRef(it.Image)
	switch {
	case it.Strategy.Kind == "pinned":
		return &ApplyError{"approval_required", "This image is pinned: changing it needs a person's approval"}
	case m.isDB(ref) && change != "digest" && change != "patch":
		return &ApplyError{"approval_required", fmt.Sprintf("This is a database: a %s needs a person's approval", changeWord(change))}
	case keyNeedsPerson(a, change):
		return &ApplyError{"approval_required", fmt.Sprintf("This change (%s, %s) needs a person's approval", changeWord(change), riskWord(a))}
	}
	return nil
}

// correctHeld: a person (or a key they approved) applies a version the
// update agent said to wait for. That is a correction of the agent.
func (m *Manager) correctHeld(ctx context.Context, it *Item, tag string, actor Actor, runID int64) {
	r := m.savedReview(ctx, it.ContainerID, tag)
	if m.Agents == nil || r == nil || r.Verdict != "wait" || r.By != "ai" {
		return
	}
	m.Agents.Correct(ctx, perfiles.Correction{Agent: "updates", Mode: "before", Ref: updateRef(it.ContainerID, tag),
		By: actor.Name, Kind: "applied_while_waiting",
		Link:    fmt.Sprintf("/updates/runs/%d", runID),
		Summary: fmt.Sprintf("%s applied %s %s although the agent asked to wait", actor.Name, it.Name, tag)})
}

func riskWord(a *upd.Assessment) string {
	if a == nil {
		return "unknown risk"
	}
	return map[string]string{"low": "low risk", "medium": "medium risk", "high": "high risk"}[a.Risk]
}

func changeWord(change string) string {
	if w, ok := map[string]string{"major": "major change", "minor": "minor change", "patch": "patch change", "digest": "digest change"}[change]; ok {
		return w
	}
	return "change of another kind"
}

// Revert starts a new run back to the version a past run started from
// ("Revert to this version"), by the same path (commit or in place).
// person: as in Apply. Going back is a version change like any other (the
// old version on data the new one migrated can break it), so a key gets the
// same gate.
func (m *Manager) Revert(ctx context.Context, runID int64, actor Actor, person bool) (Run, error) {
	old, err := m.Run(ctx, runID)
	if err != nil {
		return Run{}, err
	}
	it := m.cached(old.ContainerID)
	if it == nil {
		return Run{}, ErrNotFound
	}
	if r := m.activeRunFor(ctx, it.ContainerID); r != nil {
		return Run{}, &ApplyError{"busy", "An update is already in progress for this container"}
	}
	if old.From.Tag == it.CurrentTag && (old.From.Digest == "" || old.From.Digest == it.CurrentDigest) {
		return Run{}, &ApplyError{"same_version", fmt.Sprintf("The container is already on %s", old.From.Tag)}
	}
	// The registry may not have the old image any more; its tag and its
	// digest are what tell.
	if ref, err := upd.ParseImageRef(it.Image); err == nil {
		r := ref
		r.Tag = old.From.Tag
		mf, err := m.runningImage(ctx, r, old.From.Digest)
		var db *Database
		if err == nil {
			db, err = m.dbMajor(ctx, ref, it.CurrentDigest, old.From.Tag, &mf)
		}
		if err != nil {
			return Run{}, &ApplyError{"registry", fmt.Sprintf("Could not read that version from the registry: %s", err)}
		}
		if mf.Digest == "" && old.Database != nil && old.To.Tag == it.CurrentTag {
			db = &Database{Engine: old.Database.Engine, From: old.Database.To, To: old.Database.From}
		}
		if db != nil {
			return Run{}, m.convertedData(ctx, it, old.From.Tag, db, &old)
		}
	}
	change := "digest"
	if old.From.Tag != it.CurrentTag {
		change = m.Classify(it.CurrentTag, old.From.Tag)
	}
	if !person && actor.Kind != "system" {
		if err := m.keyGate(it, change, nil); err != nil {
			return Run{}, err
		}
	}
	// Going back on purpose: don't bring the version left behind again by itself.
	left := it.CurrentTag
	if change == "digest" {
		digest := it.CurrentDigest
		if last := m.lastRunFor(ctx, it.ContainerID); last != nil && last.ID == old.ID && old.To.Digest != "" {
			digest = old.To.Digest // from the registry, as the next check sees it
		}
		left = skippedImage(it.CurrentTag, digest)
	}
	if change != "digest" || it.Strategy.Kind == "digest" {
		m.DB.ExecContext(ctx, `INSERT INTO update_policies(container_id,skip_tag) VALUES(?,?) ON CONFLICT(container_id) DO UPDATE SET skip_tag=excluded.skip_tag`, it.ContainerID, left)
	}
	return m.start(ctx, it, old.From, nil, nil, change, actor, &old.ID, 0, nil)
}

// skippedImage is how a policy's SkipTag names one image of a tag that moves.
func skippedImage(tag, digest string) string { return tag + "@" + digest }

// start plans a run. fixID: the run opens a PR with that fix proposal
// (always «pr», whatever the default mode). db: the major version of a
// database it changes, which only goes with a copy of the data.
func (m *Manager) start(ctx context.Context, it *Item, to Version, a *upd.Assessment, notes *string, change string, actor Actor, revertOf *int64, fixID int64, db *Database) (Run, error) {
	if m.ReadOnly {
		return Run{}, errReadOnly
	}
	set := m.Settings()
	t, err := m.target(ctx, it.ContainerID)
	if err != nil {
		return Run{}, err
	}
	mode := ""
	switch {
	case it.Source == "compose":
		// A third-party app: its compose on the host says the version, and
		// the agent changes it (also a same-tag update: pull + up).
		mode = "compose"
	case fixID != 0:
		mode = "pr"
	case to.Tag == it.CurrentTag:
		mode = "inplace"
	case it.Repo != nil:
		mode = set.DefaultMode
		if mode == "" {
			mode = "commit"
		}
	default:
		mode = "inplace"
	}
	if db != nil && mode != "compose" {
		return Run{}, &ApplyError{"no_copy", "Farranest does not change the major version of a database without a copy of its data, and here it cannot make one"}
	}
	if mode == "compose" && m.host() == nil {
		return Run{}, &ApplyError{"compose_off", "Farranest cannot change compose files on this machine"}
	}
	if mode == "inplace" {
		noInPlace := !t.Local || !set.InPlace || m.InPlace == nil || m.InPlace() == nil
		if isSelf(t) {
			return Run{}, &ApplyError{"self", "It is part of Farranest: recreating it in place would leave it stopped halfway; it is updated with the Farranest deployment"}
		}
		if to.Tag != it.CurrentTag {
			loc, hl, why, unsure := m.where(ctx, t)
			switch {
			case why != "":
				return Run{}, &ApplyError{"manual", fmt.Sprintf("Farranest cannot change this container's compose file (%s): change it by hand; updating in place would leave the compose file saying the old version", why)}
			case unsure != nil:
				return Run{}, &ApplyError{"unsure", fmt.Sprintf("Could not check where its compose file is (%s): it will be tried again later; updating in place could leave the compose file saying the old version", unsure)}
			case loc != nil || hl != nil:
				// Evaluated while the git host or the agent didn't answer: now the
				// compose can be changed, so that is the way.
				m.recheck(ctx, it.ContainerID)
				return Run{}, &ApplyError{"stale", "Its compose file can now be changed: the container was checked again; apply it again"}
			}
		}
		if noInPlace && to.Tag == it.CurrentTag {
			// The compose file was the other way: why it isn't one here.
			if _, _, why, _ := m.where(ctx, t); why != "" {
				return Run{}, &ApplyError{"manual", fmt.Sprintf("Farranest cannot use this container's compose file (%s), nor update it in place: update it on its machine", why)}
			}
		}
		if !t.Local {
			return Run{}, &ApplyError{"no_path", "This container is not on the Farranest host and its compose file is not in a git repo: update it on its machine"}
		}
		if !set.InPlace || m.InPlace == nil || m.InPlace() == nil {
			return Run{}, &ApplyError{"inplace_off", "In-place updating is turned off (Settings → Update policy; it needs the socket-proxy-updater proxy)"}
		}
	}
	now := m.now()
	run := &Run{ContainerID: it.ContainerID, Name: it.Name, From: Version{Tag: it.CurrentTag, Digest: it.CurrentDigest}, To: to, Mode: mode,
		Actor: actor.Name, ActorKind: actor.Kind, State: RPlanned, StartedAt: now, Assessment: a, NotesURL: notes, RevertOf: revertOf, FixID: fixID,
		PilotID: actor.PilotID, ChangeKind: change, Database: db, Group: groupKey(t)}
	pol := m.policy(ctx, it.ContainerID)
	run.VerifySeconds = int(m.verifyWindow(pol, set) / m.unit())
	agent := revertOf == nil && fixID == 0 && m.Agents != nil
	if pre := m.savedReview(ctx, it.ContainerID, to.Tag); agent && pre != nil && to.Tag != it.CurrentTag {
		at := pre.At
		msg := pre.Text
		switch pre.Verdict {
		case "proceed":
			msg = fmt.Sprintf("Go ahead: %s", pre.Text)
		case "wait":
			msg = fmt.Sprintf("Asked for a person to look at it: %s", pre.Text)
		}
		run.Steps = append(run.Steps, Step{Name: stepReview, Status: "ok", At: &at, Message: msg})
	}
	run.Steps = append(run.Steps, Step{Name: "maintenance", Status: "pending"})
	switch mode {
	case "compose":
		what := fmt.Sprintf("Change the image: line in %s", it.Compose.Path)
		switch {
		case fixID != 0:
			what = "Apply the fix proposed by the AI in the compose file and the .env"
		case to.Tag == it.CurrentTag && revertOf == nil:
			what = fmt.Sprintf("The compose file does not change: tag %s is the same", to.Tag)
		}
		if wantsSnapshot(mode, change, it.CurrentTag, to.Tag, revertOf) {
			run.Steps = append(run.Steps, Step{Name: stepBackup, Status: "pending", Message: "Back up the app's data before changing version"})
		}
		run.Steps = append(run.Steps, Step{Name: "compose", Status: "pending", Message: what},
			Step{Name: "deploy", Status: "pending", Message: fmt.Sprintf("docker compose pull and up -d of service %s", it.Compose.Service)})
	case "inplace":
		run.Steps = append(run.Steps, Step{Name: "pull", Status: "pending", Message: fmt.Sprintf("Download %s", to.Tag)},
			Step{Name: "recreate", Status: "pending", Message: "Recreate the container with the same configuration"})
	case "commit":
		run.Steps = append(run.Steps, Step{Name: "commit", Status: "pending", Message: fmt.Sprintf("Change the image: line in %s", it.Repo.Path)},
			Step{Name: "deploy", Status: "pending", Message: "Wait for the push to deploy the new image"})
	default:
		what := "Open a pull request with the fix proposed by the AI"
		if fixID == 0 {
			what = fmt.Sprintf("Open a pull request that changes %s", it.Repo.Path)
		}
		run.Steps = append(run.Steps, Step{Name: "pr", Status: "pending", Message: what})
		if mode == "pr" {
			run.Steps = append(run.Steps, Step{Name: "merge", Status: "pending", Message: "Wait for someone to merge the PR"})
		}
		run.Steps = append(run.Steps, Step{Name: "deploy", Status: "pending", Message: "Wait for the push to deploy the new image"})
	}
	run.Steps = append(run.Steps, Step{Name: "verify", Status: "pending"})
	if agent {
		run.Steps = append(run.Steps, Step{Name: stepReviewAfter, Status: "pending", Message: "The agent looks at the app when verification ends"})
	}
	run.Steps = append(run.Steps, Step{Name: "notify", Status: "pending"})
	if agent {
		run.Steps = append(run.Steps, Step{Name: stepReviewDay, Status: "pending", Message: "The agent looks at it again a day later"})
	}
	// Callers look for an active run first, but two of them (the check and
	// the window loop, or a person and the loop) can both find none.
	m.startMu.Lock()
	if r := m.activeRunFor(ctx, it.ContainerID); r != nil {
		m.startMu.Unlock()
		return Run{}, &ApplyError{"busy", "An update is already in progress for this container"}
	}
	err = m.saveRun(ctx, run)
	m.startMu.Unlock()
	if err != nil {
		return Run{}, err
	}
	what := fmt.Sprintf("Updates “%s” from %s to %s (%s)", it.Name, it.CurrentTag, to.Tag, modeWord(mode))
	if fixID != 0 {
		what = fmt.Sprintf("Updates “%s” to %s with the fix proposed by the AI (%s)", it.Name, to.Tag, map[bool]string{true: "in the host's compose file", false: "pull request in the git repository"}[mode == "compose"])
	}
	if revertOf != nil {
		what = fmt.Sprintf("Rolls “%s” back to %s (%s)", it.Name, to.Tag, modeWord(mode))
	}
	m.audit(ctx, actor.Name, "update.apply", fmt.Sprintf("update_run:%d", run.ID), what)
	m.enqueue(run.ID)
	return *run, nil
}

func modeWord(mode string) string {
	return map[string]string{"commit": "commit in the git repository", "pr": "pull request in the git repository", "pr_automerge": "pull request merged by Farranest", "inplace": "in place", "compose": "host compose file"}[mode]
}

func (m *Manager) target(ctx context.Context, id string) (Target, error) {
	ts, err := m.Inventory.Targets(ctx)
	if err != nil {
		return Target{}, err
	}
	for _, t := range ts {
		if t.ID == id {
			return t, nil
		}
	}
	return Target{}, ErrNotFound
}

// --- the queue: updates of different compose projects run side by side ---

// maxParallel caps how many updates run at once: each one pulls an image and
// restarts an app, and the verification window is what takes the time.
const maxParallel = 3

// exclusiveKey: a container that lends its network to others (gluetun) is
// updated alone on its machine, because recreating it cuts them off whatever project they're in.
const exclusiveKey = "*"

// groupKey says which updates must not overlap: the same compose project on
// the same machine (an app and its database are verified together), or
// everything on that machine while a network is being recreated.
func groupKey(t Target) string {
	if len(t.NetworkFor) > 0 {
		return fmt.Sprintf("%d:%s", t.MachineID, exclusiveKey)
	}
	if p := t.Labels["com.docker.compose.project"]; p != "" {
		return fmt.Sprintf("%d:%s", t.MachineID, p)
	}
	return t.ID
}

// overlap: the two groups can't run at once. Other machines never count: one
// that goes off halfway would hold them all.
func overlap(a, b string) bool {
	m, x, _ := strings.Cut(a, ":")
	n, y, _ := strings.Cut(b, ":")
	return m == n && (x == y || x == exclusiveKey || y == exclusiveKey)
}

// pickRunnable returns the first queued run that may start now, and its index.
// Runs of a busy group wait while later ones of other groups go ahead, except
// behind a waiting exclusive one, which would otherwise never get its turn.
func pickRunnable(queue []int64, keys map[int64]string, running map[int64]string) (int64, int) {
	var busy []string
	updates := 0
	for id, k := range running {
		if busy = append(busy, k); id > 0 {
			updates++
		}
	}
	if updates >= maxParallel {
		return 0, -1
	}
	for i, id := range queue {
		k := keys[id]
		if !slices.ContainsFunc(busy, func(b string) bool { return overlap(b, k) }) {
			return id, i
		}
		if strings.HasSuffix(k, ":"+exclusiveKey) {
			busy = append(busy, k)
		}
	}
	return 0, -1
}

func (m *Manager) enqueue(id int64) {
	m.mu.Lock()
	m.init()
	for _, q := range m.queue {
		if q == id {
			m.mu.Unlock()
			return
		}
	}
	_, active := m.running[id]
	if active {
		// The running pass may have already read what this call is about
		// (a PR merged meanwhile): dropping it would leave the run parked.
		m.rerun[id] = true
	} else {
		m.queue = append(m.queue, id)
	}
	m.mu.Unlock()
	if !active {
		m.bg.Add(1)
		go func() {
			defer m.bg.Done()
			m.drain()
		}()
	}
}

func (m *Manager) ctx() context.Context {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.base != nil {
		return m.base
	}
	return context.Background()
}

// keyFor reads the run's container from the inventory. Halfway through a
// change, or just after a restart, it may not be there.
func (m *Manager) keyFor(ctx context.Context, id int64) string {
	if run, err := m.Run(ctx, id); err == nil {
		if t, err := m.target(ctx, run.ContainerID); err == nil {
			return groupKey(t)
		}
		if run.Group != "" {
			return run.Group
		}
		return run.ContainerID // from before runs had a group
	}
	return fmt.Sprintf("run:%d", id)
}

// drain starts every queued run that may start now; each one calls drain
// again when it ends.
func (m *Manager) drain() {
	ctx := m.ctx()
	for {
		m.mu.Lock()
		var missing []int64
		for _, id := range m.queue {
			if _, ok := m.keys[id]; !ok {
				missing = append(missing, id)
			}
		}
		m.mu.Unlock()
		for _, id := range missing {
			k := m.keyFor(ctx, id)
			m.mu.Lock()
			m.keys[id] = k
			m.mu.Unlock()
		}
		m.mu.Lock()
		id, i := pickRunnable(m.queue, m.keys, m.running)
		if i < 0 {
			m.mu.Unlock()
			return
		}
		m.queue = append(m.queue[:i:i], m.queue[i+1:]...)
		m.running[id] = m.keys[id]
		delete(m.keys, id)
		m.mu.Unlock()
		m.bg.Add(1)
		go func() {
			defer m.bg.Done()
			m.execute(ctx, id)
			m.ended(id)
			m.drain()
		}()
	}
}

// ended frees a run's group and queues it again if it was asked for while
// running.
func (m *Manager) ended(id int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.running, id)
	if m.rerun[id] {
		delete(m.rerun, id)
		m.queue = append(m.queue, id)
	}
}

// Turn is the group of a container: what else may not change while it does.
func (m *Manager) Turn(ctx context.Context, container string) (string, error) {
	t, err := m.target(ctx, container)
	if err != nil {
		return "", err
	}
	return groupKey(t), nil
}

// Hold takes a group for something that is not an update (a change of an app's
// files), so that no update of it runs meanwhile. ok is false while someone
// else has it; release gives it back.
func (m *Manager) Hold(group string) (release func(), ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.init()
	for _, k := range m.running {
		if overlap(k, group) {
			return nil, false
		}
	}
	m.holds--
	id := m.holds // below zero: runs are above
	m.running[id] = group
	return func() {
		m.mu.Lock()
		delete(m.running, id)
		m.mu.Unlock()
		m.drain()
	}, true
}

// Idle reports whether nothing is running or queued (tests).
func (m *Manager) Idle() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.running) == 0 && len(m.queue) == 0
}

// --- the pipeline ---

type exec struct {
	m   *Manager
	run *Run
	it  Item
	t   Target
	set settings.Updates
	pol Policy
	ref upd.ImageRef
	to  upd.ImageRef
	// errors per minute in the logs before applying
	baseline float64
	deployed time.Time
	// noAutoFix: the run failed but the app is up (only new errors in the
	// logs): a person looks, the AI doesn't change a working app.
	noAutoFix bool
	// afterNote: what the agent asked to look at after a run that works.
	afterNote string
	// newRan: the new image ran, so it may have changed the data.
	newRan bool
	// resumed: Farranest restarted during this run.
	resumed bool
	// quietUntil: when the maintenance window this process opened ends.
	quietUntil time.Time
}

func (x *exec) step(name, status, msg string) {
	now := x.m.now()
	for i := range x.run.Steps {
		if x.run.Steps[i].Name == name {
			x.run.Steps[i].Status, x.run.Steps[i].At = status, &now
			if msg != "" {
				x.run.Steps[i].Message = msg
			}
		}
	}
	x.m.saveRun(context.Background(), x.run)
}

// addStep sets a step, adding it before «notify» when the run didn't plan it
// (revert only exists when something failed).
func (x *exec) addStep(name, status, msg string) {
	for _, st := range x.run.Steps {
		if st.Name == name {
			x.step(name, status, msg)
			return
		}
	}
	now := x.m.now()
	st := Step{Name: name, Status: status, At: &now, Message: msg}
	i := slices.IndexFunc(x.run.Steps, func(s Step) bool { return s.Name == "notify" })
	if i < 0 {
		i = len(x.run.Steps)
	}
	x.run.Steps = slices.Insert(x.run.Steps, i, st)
	x.m.saveRun(context.Background(), x.run)
}

func (x *exec) state(s string) {
	x.run.State = s
	x.m.saveRun(context.Background(), x.run)
}

func (x *exec) skipRest() {
	for i := range x.run.Steps {
		if x.run.Steps[i].Status == "pending" || x.run.Steps[i].Status == "running" {
			x.run.Steps[i].Status = "skipped"
		}
	}
}

func (m *Manager) sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (m *Manager) execute(ctx context.Context, id int64) {
	if m.ReadOnly {
		return // a run left from before stays parked until read-only is lifted
	}
	run, err := m.Run(ctx, id)
	if err != nil || finished(run.State) || run.State == RAwaiting {
		return
	}
	it := m.cached(run.ContainerID)
	t, terr := m.target(ctx, run.ContainerID)
	// A swap in place cut halfway can leave no container by its name.
	cut := false
	if s := (&exec{run: &run}); run.Mode == "inplace" {
		cut = s.reverting() || run.State == RApplying && run.NewID == "" && !s.pending("recreate")
	}
	if cut && it == nil {
		it = &Item{ContainerID: run.ContainerID, Name: run.Name}
	}
	// The list may be from before a restart, when docker compose had removed
	// the container and not made it again: resumeCompose waits for a new one.
	if (cut || it != nil && run.State != RPlanned && run.Mode == "compose" && run.HostLoc != nil) && terr != nil {
		t, terr = Target{ID: run.ContainerID, Name: it.Name, Image: it.Image}, nil
	}
	if it == nil || terr != nil {
		if it == nil {
			it = &Item{ContainerID: run.ContainerID, Name: run.Name}
		}
		x := &exec{m: m, run: &run, it: *it, set: m.Settings()}
		x.fail(ctx, "The container no longer exists")
		x.end(ctx)
		return
	}
	x := &exec{m: m, run: &run, it: *it, t: t, set: m.Settings(), pol: m.policy(ctx, run.ContainerID)}
	x.ref, _ = upd.ParseImageRef(t.Image)
	x.to = x.ref
	x.to.Tag, x.to.Digest = run.To.Tag, ""
	// Measured only before applying: on resume the window would hold the new
	// version's own errors and raise its threshold.
	x.baseline = run.ErrorBaseline
	x.resumed = run.State != RPlanned
	if x.resumed && run.Mode == "compose" && run.HostLoc != nil {
		fresh, ok := x.waitAgent(ctx)
		if !ok {
			return // Farranest is stopping: the next start resumes it
		}
		if x.resumeCompose(ctx, fresh) {
			x.end(ctx)
			return
		}
	}

	if cut && x.resumeInPlace(ctx) {
		x.end(ctx)
		return
	}

	switch run.State {
	case RPlanned:
		if h, ok := m.Gate.(pilotgate.Holder); ok && run.PilotID != 0 && h.Held(ctx, run.PilotID) {
			run.State = RFailed
			msg := "The pilot was paused, or this was marked as hands off, before the update started"
			run.Diagnosis = &msg
			end := m.now()
			run.EndedAt = &end
			m.saveRun(ctx, &run)
			return
		}
		x.baseline, _ = m.errorRate(ctx, run.ContainerID, m.now().Add(-m.verifyWindow(x.pol, x.set)), m.now())
		run.ErrorBaseline = x.baseline
		x.quiet(ctx, x.deployTimeout())
		if !x.apply(ctx) {
			x.end(ctx)
			return
		}
	case RHook, RApplying:
		// Interrupted by a restart before or while changing anything.
		if run.Change == nil && run.NewID == "" {
			if run.Mode == "inplace" || run.Mode == "compose" || x.pending("commit") || x.pending("pr") {
				x.run.Transient = true
				x.fail(ctx, "Farranest restarted halfway through the update before changing anything")
			} else {
				x.fail(ctx, "Farranest restarted while it was changing the git repository, and the change may already be there. Look at the repository before trying again")
			}
			x.end(ctx)
			return
		}
	}
	switch run.State {
	case RPROpen:
		if merged, _ := x.checkMerge(ctx); !merged {
			x.end(ctx)
			return
		}
		x.quiet(ctx, x.deployTimeout())
		if !x.deployStep(ctx) {
			x.end(ctx)
			return
		}
	case RDeploying:
		if !x.waitDeploy(ctx, x.to, "deploy") {
			x.revertGit(ctx, fmt.Sprintf("The new image was not deployed within %s", time.Duration(x.set.DeployTimeoutSeconds)*m.unit()))
			x.end(ctx)
			return
		}
	}
	if !x.verify(ctx) || !x.reviewAfter(ctx) {
		x.end(ctx)
		return
	}
	x.succeed(ctx)
	x.end(ctx)
}

func (m *Manager) verifyWindow(p Policy, set settings.Updates) time.Duration {
	s := p.VerifySeconds
	if s == 0 {
		s = set.VerifySeconds
	}
	if s == 0 {
		s = 600
	}
	return time.Duration(s) * m.unit()
}

func (x *exec) systemCaller() caller.Caller { return caller.System("read", "restart") }

func apiMessage(resp json.RawMessage, err error) string {
	if err != nil {
		return err.Error()
	}
	var e struct {
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	json.Unmarshal(resp, &e)
	if e.Message != "" {
		return e.Message
	}
	return e.Error
}

func (x *exec) monitors() []int64 {
	if x.t.MonitorID != nil {
		return []int64{*x.t.MonitorID}
	}
	return nil
}

// quiet keeps the window open for at least d more, for a step that begins.
func (x *exec) quiet(ctx context.Context, d time.Duration) {
	if x.quietUntil.Before(x.m.now().Add(d + 5*time.Minute)) {
		x.maintenance(ctx, d+15*time.Minute)
	}
}

// maintenance holds back the notices of the container's monitor for d. The
// window ends by itself, so a run that never comes back to close it doesn't
// silence the monitor for good.
func (x *exec) maintenance(ctx context.Context, d time.Duration) {
	ids := x.monitors()
	if len(ids) == 0 || x.m.Doer == nil {
		x.step("maintenance", "skipped", "No monitors to silence")
		return
	}
	x.step("maintenance", "running", "")
	now := x.m.now()
	until := now.Add(d)
	st, resp, err := x.m.Doer.Do(ctx, x.systemCaller(), "POST", "/api/v1/maintenance", map[string]any{
		"name": fmt.Sprintf("Update of %s", x.it.Name), "monitorIds": ids, "startsAt": now, "endsAt": until, "recurrence": "none",
		"reason": fmt.Sprintf("%s → %s", x.run.From.Tag, x.run.To.Tag), "quiet": true,
	}, nil)
	if err != nil || st >= 300 {
		// Not fatal: the update can go on; alerts may fire during the restart.
		x.step("maintenance", "failed", fmt.Sprintf("Could not open it: %s", apiMessage(resp, err)))
		return
	}
	var w struct {
		ID int64 `json:"id"`
	}
	json.Unmarshal(resp, &w)
	x.closeMaintenance(ctx) // the one it replaces
	x.run.Maintenance, x.quietUntil = w.ID, until
	x.step("maintenance", "ok", fmt.Sprintf("Window %d opened", w.ID))
}

func (x *exec) closeMaintenance(ctx context.Context) {
	if x.run.Maintenance == 0 || x.m.Doer == nil || ctx.Err() != nil {
		return // stopping: the next start goes on with it, or it ends by itself
	}
	x.m.Doer.Do(ctx, x.systemCaller(), "DELETE", fmt.Sprintf("/api/v1/maintenance/%d", x.run.Maintenance), nil, nil)
	x.run.Maintenance, x.quietUntil = 0, time.Time{}
	x.m.saveRun(ctx, x.run)
}

func (x *exec) apply(ctx context.Context) bool {
	x.state(RApplying)
	if x.run.Mode == "compose" {
		return x.applyCompose(ctx)
	}
	if x.run.Mode == "inplace" {
		ip := x.m.InPlace()
		x.step("pull", "running", "")
		if ip == nil {
			x.step("pull", "failed", "In-place updating is not available")
			x.fail(ctx, "In-place updating is turned off")
			return false
		}
		// The image that was assessed and is old enough, not whatever the tag
		// points to now (or, going back, the old digest of the same tag).
		pull := x.to
		pull.Digest = x.run.To.Digest
		if _, err := ip.Pull(ctx, pull); err != nil {
			if ctx.Err() != nil {
				return false // Farranest is stopping: the next start says it
			}
			x.step("pull", "failed", fmt.Sprintf("Could not download: %s", err))
			x.run.Transient = upd.Transient(err)
			x.fail(ctx, fmt.Sprintf("Could not download the new image: %s", err))
			return false
		}
		x.step("pull", "ok", fmt.Sprintf("Downloaded %s", pull.String()))
		x.step("recreate", "running", "")
		newID, oldImage, err := ip.Recreate(ctx, x.t.Name, x.to)
		var undo *upd.UndoFailedError
		if errors.As(err, &undo) {
			x.step("recreate", "failed", undo.Err.Error())
			x.revertFailed(ctx, fmt.Sprintf("Could not recreate the container: %s", undo.Err), undo.Undo.Error())
			return false
		}
		if err != nil {
			if ctx.Err() != nil {
				return false
			}
			x.step("recreate", "failed", err.Error())
			x.run.Transient = upd.Transient(err)
			x.fail(ctx, fmt.Sprintf("Could not recreate the container (it was left as it was): %s", err))
			return false
		}
		x.run.NewID, x.run.OldImageID = newID, oldImage
		x.step("recreate", "ok", "Container recreated; the previous image is kept until verified")
		x.deployed = x.m.now()
		return true
	}
	if x.run.FixID != 0 {
		return x.openFix(ctx)
	}
	name := "commit"
	if x.run.Mode != "commit" {
		name = "pr"
	}
	x.step(name, "running", "")
	g := x.m.gitops()
	if g == nil {
		x.step(name, "failed", "the git repository is not configured")
		x.fail(ctx, "Cannot change the compose file: the git repository is not configured")
		return false
	}
	loc, lerr := x.m.locate(ctx, x.t)
	if loc == nil || loc.Line == 0 {
		x.step(name, "failed", "The image: line was not found in the compose file")
		x.run.Transient = upd.Transient(lerr)
		x.fail(ctx, "Could not find where to change the image in the repo: update it by hand")
		return false
	}
	msg := fmt.Sprintf("farranest: %s %s → %s", x.it.Name, x.run.From.Tag, x.run.To.Tag)
	if x.run.RevertOf != nil {
		msg = fmt.Sprintf("farranest: roll %s back to %s", x.it.Name, x.run.To.Tag)
	}
	ch, err := g.ChangeImage(ctx, *loc, x.ref, x.to, msg, x.run.Mode)
	if errors.Is(err, gitops.ErrNotMergeable) && ch.PRNumber != 0 {
		// the git host didn't let Farranest merge it (protected branch, conflict): the
		// PR is open all the same, so it waits for a person like a «pr» and
		// is deployed, verified and reverted when merged.
		x.run.Change = &ch
		x.run.PR = &PR{Number: ch.PRNumber, URL: ch.PRURL, State: "open"}
		x.step(name, "ok", fmt.Sprintf("Pull request #%d opened (%s:%d); the git server does not let Farranest merge it: %v", ch.PRNumber, loc.Path, loc.Line, err))
		for i, st := range x.run.Steps {
			if st.Name == name && !slices.ContainsFunc(x.run.Steps, func(s Step) bool { return s.Name == "merge" }) {
				x.run.Steps = slices.Insert(x.run.Steps, i+1, Step{Name: "merge", Status: "pending"})
				break
			}
		}
		x.step("merge", "running", "Waiting for someone to review and merge the PR")
		x.state(RPROpen)
		x.closeMaintenance(ctx)
		return false
	}
	if err != nil {
		x.step(name, "failed", err.Error())
		// With a PR already open the state on the git host is half-done: a person decides.
		x.run.Transient = ch.PRNumber == 0 && upd.Transient(err)
		x.fail(ctx, fmt.Sprintf("Could not change the compose file in the git repository: %s", err))
		return false
	}
	x.run.Change = &ch
	if ch.CommitSHA != "" {
		x.run.Commit = &Commit{SHA: ch.CommitSHA, URL: ch.CommitURL}
	}
	if ch.PRNumber != 0 {
		x.run.PR = &PR{Number: ch.PRNumber, URL: ch.PRURL, State: "open"}
	}
	where := fmt.Sprintf("%s:%d", loc.Path, loc.Line)
	switch {
	case ch.CommitSHA == "" && ch.PRNumber != 0:
		// Parked: a PR may wait days for a person. It doesn't hold the queue;
		// watchPRs picks it up again once it's merged or closed.
		x.step(name, "ok", fmt.Sprintf("Pull request #%d opened (%s)", ch.PRNumber, where))
		x.step("merge", "running", "Waiting for someone to merge the PR")
		x.state(RPROpen)
		x.closeMaintenance(ctx)
		return false
	case ch.PRNumber != 0:
		x.run.PR.State = "merged"
		x.step(name, "ok", fmt.Sprintf("Pull request #%d merged by Farranest (commit %s, %s)", ch.PRNumber, short(ch.CommitSHA), where))
	default:
		x.step(name, "ok", fmt.Sprintf("Commit %s on %s (%s)", short(ch.CommitSHA), ch.Branch, where))
	}
	return x.deployStep(ctx)
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func (x *exec) deployStep(ctx context.Context) bool {
	x.state(RDeploying)
	if !x.waitDeploy(ctx, x.to, "deploy") {
		x.revertGit(ctx, fmt.Sprintf("The new image was not deployed within %s: the commit is reverted so git keeps telling the truth", time.Duration(x.set.DeployTimeoutSeconds)*x.m.unit()))
		return false
	}
	return true
}

// checkMerge looks at a parked PR once: merged (go on), closed (fail) or
// still open (stay parked).
func (x *exec) checkMerge(ctx context.Context) (merged, done bool) {
	g := x.m.gitops()
	if g == nil || x.run.Change == nil {
		return false, false
	}
	st, err := g.Status(ctx, *x.run.Change)
	if err != nil {
		return false, false
	}
	switch {
	case st.Merged:
		if x.run.PR != nil {
			x.run.PR.State = "merged"
		}
		if st.CommitSHA != "" {
			x.run.Change.CommitSHA = st.CommitSHA
			x.run.Commit = &Commit{SHA: st.CommitSHA}
		}
		x.step("merge", "ok", "Merged")
		return true, true
	case st.Closed:
		if x.run.PR != nil {
			x.run.PR.State = "closed"
		}
		x.step("merge", "failed", "The PR was closed without merging")
		x.fail(ctx, "The pull request was closed without merging: nothing was changed")
		return false, true
	}
	return false, false
}

func (x *exec) deployTimeout() time.Duration {
	if x.set.DeployTimeoutSeconds <= 0 {
		return 900 * x.m.unit()
	}
	return time.Duration(x.set.DeployTimeoutSeconds) * x.m.unit()
}

// waitDeploy waits until the container runs ref (its configured image tag,
// and the digest when known) and is running.
func (x *exec) waitDeploy(ctx context.Context, ref upd.ImageRef, step string) bool {
	x.step(step, "running", "")
	deadline := x.m.now().Add(x.deployTimeout())
	for {
		if ctx.Err() != nil {
			return false // Farranest is stopping: nothing is known
		}
		if t, err := x.m.target(ctx, x.run.ContainerID); err == nil {
			cur, _ := upd.ParseImageRef(t.Image)
			if cur.Tag == ref.Tag && t.State == "running" {
				x.t = t
				x.deployed = x.m.now()
				x.step(step, "ok", fmt.Sprintf("Running with %s", ref.Tag))
				return true
			}
		}
		if x.m.now().After(deadline) {
			x.step(step, "failed", "It was not deployed")
			return false
		}
		x.m.sleep(ctx, x.m.poll())
	}
}

// verify watches health, monitors and new errors in the logs. An app may take
// minutes to answer: its monitor counts at the end, and its notices wait until
// then.
func (x *exec) verify(ctx context.Context) bool {
	x.state(RVerifying)
	win := x.m.verifyWindow(x.pol, x.set)
	x.step("verify", "running", fmt.Sprintf("Watching for %s", win))
	if x.deployed.IsZero() {
		x.deployed = x.m.now()
	}
	end := x.m.now().Add(win)
	x.quiet(ctx, win)
	// One with a long interval would not look at the new version in time.
	x.checkMonitors(ctx)
	for {
		over := !x.m.now().Before(end)
		reason := x.problem(ctx)
		if reason == "" && over && x.monitorDown() {
			x.checkMonitors(ctx) // its last check may be from before the app was up
			if x.monitorDown() {
				reason = "Its monitor is down"
			}
		}
		if reason != "" {
			x.step("verify", "failed", reason)
			x.rollback(ctx, reason)
			return false
		}
		if over {
			break
		}
		if !x.m.sleep(ctx, x.m.poll()) {
			return false
		}
	}
	after, err := x.m.errorRate(ctx, x.run.ContainerID, x.deployed, x.m.now())
	if err != nil {
		// Unreadable logs are not a failure of the new version, but saying
		// "no errors" here hid a 403 from the socket proxy for days.
		x.step("verify", "ok", fmt.Sprintf("Healthy and monitors running; the logs could not be read: %s", err))
		x.closeMaintenance(ctx)
		return true
	}
	limit := max(3.0, 2*x.baseline)
	if after > limit {
		reason := fmt.Sprintf("New errors in the logs: %.1f per minute (before %.1f)", after, x.baseline)
		x.step("verify", "failed", reason)
		x.rollback(ctx, reason)
		return false
	}
	x.step("verify", "ok", "Healthy, monitors running and no new errors in the logs")
	x.closeMaintenance(ctx)
	return true
}

func (x *exec) problem(ctx context.Context) string {
	t, err := x.m.target(ctx, x.run.ContainerID)
	if err != nil {
		return "The container has disappeared"
	}
	x.t = t
	switch {
	case t.State != "running":
		return fmt.Sprintf("The container is not running (%s)", t.State)
	case t.Health == "unhealthy":
		return "The container's healthcheck says it is unhealthy"
	}
	return ""
}

func (x *exec) monitorDown() bool {
	return x.m.MonitorStatus != nil && slices.ContainsFunc(x.monitors(), func(id int64) bool {
		st, ok := x.m.MonitorStatus(id)
		return ok && st == "down"
	})
}

func (x *exec) checkMonitors(ctx context.Context) {
	if x.m.Doer == nil {
		return
	}
	for _, id := range x.monitors() {
		x.m.Doer.Do(ctx, x.systemCaller(), "POST", fmt.Sprintf("/api/v1/monitors/%d/check", id), nil, nil)
	}
}

var errLine = regexp.MustCompile(`(?i)\b(error|fatal|panic|exception)\b`)

// errorRate is error lines per minute between from and to. The error says the
// logs could not be read, so callers don't take 0 for «no errors».
func (m *Manager) errorRate(ctx context.Context, id string, from, to time.Time) (float64, error) {
	if m.Inventory == nil || !to.After(from) {
		return 0, nil
	}
	lines, err := m.Inventory.Logs(ctx, id, 500)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, l := range lines {
		if (l.T.IsZero() || (!l.T.Before(from) && !l.T.After(to))) && errLine.MatchString(l.Line) {
			n++
		}
	}
	mins := to.Sub(from).Minutes() / m.unit().Seconds() // in «real» minutes when Unit is scaled
	if mins < 1 {
		mins = 1
	}
	return float64(n) / mins, nil
}

// rollback undoes the change after a failed verification.
func (x *exec) rollback(ctx context.Context, reason string) {
	if ctx.Err() != nil {
		return // Farranest is stopping: the next start decides
	}
	if x.run.Mode == "compose" {
		if x.staleCopy() || x.run.From.Tag != x.run.To.Tag && x.run.RevertOf == nil && x.run.Snapshot == nil {
			x.keepNew(ctx, reason)
			return
		}
		x.newRan = true
		x.revertCompose(ctx, reason)
		return
	}
	if x.run.Mode == "inplace" {
		ip := x.m.InPlace()
		if ip == nil || x.run.OldImageID == "" {
			x.revertFailed(ctx, reason, "there is no previous image to go back to")
			return
		}
		x.addStep("revert", "running", "Go back to the previous image")
		x.quiet(ctx, x.deployTimeout())
		back, err := ip.Rollback(ctx, x.t.Name, x.run.OldImageID)
		if err != nil && ctx.Err() != nil {
			return // the next start goes on
		}
		if err != nil && back != "" {
			x.m.log().Warn("the failed container was not deleted", "run", x.run.ID, "err", err)
			x.reverted(ctx, fmt.Sprintf("%s. The previous image was restored, but the failed container (%s-farranest-failed-…) could not be deleted: delete it by hand.", reason, x.t.Name))
			return
		}
		if err != nil {
			x.revertFailed(ctx, reason, err.Error())
			return
		}
		x.reverted(ctx, fmt.Sprintf("%s. The previous image was restored.", reason))
		return
	}
	x.revertGit(ctx, reason)
}

func (x *exec) revertGit(ctx context.Context, reason string) {
	if ctx.Err() != nil {
		return
	}
	if x.run.FixID != 0 {
		x.revertFix(ctx, reason)
		return
	}
	g := x.m.gitops()
	if g == nil || x.run.Change == nil {
		x.revertFailed(ctx, reason, "the commit cannot be undone: the git server is not available")
		return
	}
	x.quiet(ctx, x.deployTimeout())
	ch, err := g.Revert(ctx, *x.run.Change, fmt.Sprintf("Revert: farranest: %s %s → %s (%s)", x.it.Name, x.run.From.Tag, x.run.To.Tag, reason))
	if err != nil {
		x.revertFailed(ctx, reason, err.Error())
		return
	}
	x.run.RevertCommit = &Commit{SHA: ch.CommitSHA, URL: ch.CommitURL}
	if ch.CommitSHA == "" && ch.PRURL != "" {
		// Mode «pr»: the way back is a PR too, and nothing goes back until
		// someone merges it.
		x.run.RevertCommit = &Commit{URL: ch.PRURL}
		x.m.saveRun(ctx, x.run)
		x.revertFailed(ctx, reason, fmt.Sprintf("a PR that undoes it was opened (%s), but until someone merges it, it stays on %s", ch.PRURL, x.run.To.Tag))
		return
	}
	x.m.saveRun(ctx, x.run)
	back := x.ref
	back.Tag, back.Digest = x.run.From.Tag, ""
	x.addStep("revert", "running", fmt.Sprintf("Commit %s that undoes the change", short(ch.CommitSHA)))
	if ch.CommitSHA != "" && !x.waitDeploy(ctx, back, "revert") {
		x.revertFailed(ctx, reason, "the commit that undoes the change was made, but the previous version was not deployed again")
		return
	}
	x.reverted(ctx, fmt.Sprintf("%s. A commit that undoes the change was made (%s).", reason, short(ch.CommitSHA)))
}

func (x *exec) notified() {
	if x.m.Notify != nil {
		x.step("notify", "ok", "Notice sent through the notification channels")
	} else {
		x.step("notify", "skipped", "No notification channels")
	}
}

// supersede ends a run whose version was replaced before anything changed
// (the tag moved: a :latest rebuilt every week). Quietly: no alert, no
// webhook, and lastFailedFor doesn't count it; the next check evaluates the
// new image with its minimum age.
func (x *exec) supersede(ctx context.Context, why string) {
	x.run.State = RFailed
	x.run.Superseded = true
	x.run.Diagnosis = &why
	x.skipRest()
	x.m.saveRun(ctx, x.run)
}

func (x *exec) fail(ctx context.Context, diagnosis string) {
	x.run.State = RFailed
	x.run.Diagnosis = &diagnosis
	x.notified()
	x.skipRest()
	x.m.saveRun(ctx, x.run)
	x.notifyFailure(diagnosis, false)
}

func (x *exec) reverted(ctx context.Context, diagnosis string) {
	x.run.State = RReverted
	x.run.Diagnosis = &diagnosis
	x.addStep("revert", "ok", fmt.Sprintf("Back to %s", x.run.From.Tag))
	x.notified()
	x.skipRest()
	x.m.saveRun(ctx, x.run)
	x.notifyFailure(diagnosis, true)
}

func (x *exec) revertFailed(ctx context.Context, reason, why string) {
	d := fmt.Sprintf("%s. Could not roll back: %s. Check it by hand.", reason, why)
	// The machine is left in an unknown state: never retried on its own.
	x.run.Transient = false
	x.run.State = RRevertFailed
	x.run.Diagnosis = &d
	x.addStep("revert", "failed", why)
	x.notified()
	x.skipRest()
	x.m.saveRun(ctx, x.run)
	x.notifyFailure(d, false)
}

func (x *exec) succeed(ctx context.Context) {
	x.forgetHostEdit(ctx)
	if x.run.Mode == "inplace" {
		if c, ok := x.m.InPlace().(interface {
			Cleanup(ctx context.Context, containerID string) error
		}); ok {
			c.Cleanup(ctx, x.t.Name)
		}
	}
	x.run.State = RSucceeded
	x.notified()
	x.m.saveRun(ctx, x.run)
	x.forgetOlder(ctx)
	if x.m.Notify != nil {
		msg := fmt.Sprintf("%s goes from %s to %s (%s) and is still healthy.", x.it.Name, x.run.From.Tag, x.run.To.Tag, modeWord(x.run.Mode))
		if x.afterNote != "" {
			msg = fmt.Sprintf("%s goes from %s to %s (%s) and is still healthy. The agent asks to review: %s", x.it.Name, x.run.From.Tag, x.run.To.Tag, modeWord(x.run.Mode), x.afterNote)
		}
		x.m.Notify(notify.Notification{Kind: "update.succeeded", Title: fmt.Sprintf("Updated: %s", x.it.Name),
			Message:  msg,
			Severity: notify.SeverityInfo, Priority: 2, Tags: []string{"package"}, Click: x.click(),
			Webhook: x.webhook("update.succeeded")})
	}
}

func (x *exec) notifyFailure(diagnosis string, reverted bool) {
	if x.m.Notify == nil {
		return
	}
	title := fmt.Sprintf("Update failed: %s", x.it.Name)
	if reverted {
		title = fmt.Sprintf("Update rolled back: %s", x.it.Name)
	}
	msg := fmt.Sprintf("%s → %s: %s", x.run.From.Tag, x.run.To.Tag, diagnosis)
	if x.run.Transient {
		if x.m.transientTries(x.m.ctx(), x.run) < maxTransientTries {
			msg = fmt.Sprintf("%s → %s: %s Transient failure (registry, network, git server or the machine's agent), not the version's: it will be retried in the next update window.", x.run.From.Tag, x.run.To.Tag, diagnosis)
		} else {
			msg = fmt.Sprintf("%s → %s: %s That is %d attempts with a transient failure: Farranest will not retry it by itself anymore.", x.run.From.Tag, x.run.To.Tag, diagnosis, maxTransientTries)
		}
	}
	x.m.Notify(notify.Notification{Kind: "update.failed", Title: title,
		Message:  msg,
		Severity: notify.SeverityWarning, Priority: 4, Tags: []string{"package", "warning"}, Click: x.click(),
		Webhook: x.webhook("update.failed")})
}

func (x *exec) click() string {
	if x.m.PublicURL == nil || x.m.PublicURL() == "" {
		return ""
	}
	return strings.TrimRight(x.m.PublicURL(), "/") + fmt.Sprintf("/#/updates/runs/%d", x.run.ID)
}

func (x *exec) webhook(event string) *notify.WebhookEvent {
	body := map[string]any{"version": 1, "event": event, "run": x.run, "container": map[string]any{"id": x.it.ContainerID, "name": x.it.Name, "image": x.it.Image}}
	if base := x.click(); base != "" {
		api := strings.TrimRight(x.m.PublicURL(), "/") + fmt.Sprintf("/api/v1/updates/runs/%d", x.run.ID)
		body["links"] = map[string]string{"run": api, "ui": base}
	}
	b, _ := json.Marshal(body)
	return &notify.WebhookEvent{ID: fmt.Sprintf("update-%d-%s", x.run.ID, x.run.State), Body: b}
}

func (x *exec) end(ctx context.Context) {
	if x.run.State == RReverted && len(x.monitors()) > 0 {
		// The previous version may take as long to start: its monitor alerts
		// when this window ends, if it is still down.
		x.maintenance(ctx, x.m.verifyWindow(x.pol, x.set))
	} else {
		x.closeMaintenance(ctx)
	}
	if !finished(x.run.State) {
		return
	}
	summary := map[string]string{
		RSucceeded:    "Update of “%s” to %s succeeded",
		RFailed:       "Update of “%s” to %s failed",
		RReverted:     "Update of “%s” to %s was rolled back",
		RRevertFailed: "Update of “%s” to %s failed and could not be rolled back",
	}[x.run.State]
	if x.run.Superseded {
		summary = "Update of “%s” to %s not applied: the tag already points to another image"
	}
	x.m.audit(ctx, "system", "update."+x.run.State, fmt.Sprintf("update_run:%d", x.run.ID), fmt.Sprintf(summary, x.it.Name, x.run.To.Tag))
	if x.run.PilotID != 0 && x.m.Gate != nil {
		var err error
		// A superseded run didn't fail: nothing changed and nothing is wrong.
		if x.run.Superseded {
			err = fmt.Errorf("%w: the tag already points to another image", pilotgate.ErrSkipped)
		} else if x.run.State != RSucceeded {
			bare := map[string]string{RFailed: "Update failed", RReverted: "Update rolled back", RRevertFailed: "Update failed and could not be rolled back"}[x.run.State]
			withWhy := map[string]string{RFailed: "Update failed: %s", RReverted: "Update rolled back: %s", RRevertFailed: "Update failed and could not be rolled back: %s"}[x.run.State]
			if x.run.Diagnosis != nil && *x.run.Diagnosis != "" {
				err = fmt.Errorf(withWhy, *x.run.Diagnosis)
			} else {
				err = errors.New(bare)
			}
		}
		x.m.Gate.Done(ctx, x.run.PilotID, err)
	}
	x.m.recheck(ctx, x.run.ContainerID)
	x.startAutoFix()
}

func (m *Manager) gitops() upd.GitOps {
	if m.GitOps == nil {
		return nil
	}
	return m.GitOps()
}

// resumeRuns finishes what a restart interrupted.
// PilotRunActive says whether a run started for the pilot's action id is
// still going (a PR waiting to be merged, a run that resumes after a
// restart): the pilot leaves that action applying.
func (m *Manager) PilotRunActive(ctx context.Context, pilotID int64) bool {
	for _, r := range m.queryRuns(ctx, `WHERE state NOT IN ('succeeded','failed','reverted','revert_failed')`) {
		if r.PilotID == pilotID {
			return true
		}
	}
	return false
}

func (m *Manager) resumeRuns(ctx context.Context) {
	for _, r := range m.queryRuns(ctx, `WHERE state NOT IN ('succeeded','failed','reverted','revert_failed','awaiting_approval') ORDER BY id`) {
		m.enqueue(r.ID)
	}
}

// watchPRs re-queues parked PRs so their state is looked at again.
func (m *Manager) watchPRs(ctx context.Context) {
	every := m.poll() * 6
	for m.sleep(ctx, every) {
		if m.GitOps == nil {
			continue
		}
		for _, r := range m.queryRuns(ctx, `WHERE state='pr_open' ORDER BY id`) {
			m.enqueue(r.ID)
		}
	}
}

// windowLoop starts scheduled updates when a window opens between two
// registry checks (checks are hours apart; windows can be shorter).
func (m *Manager) windowLoop(ctx context.Context) {
	every := 5 * time.Minute
	if m.Unit > 0 && m.Unit < time.Second {
		every = m.poll() * 10
	}
	for m.sleep(ctx, every) {
		set := m.Settings()
		if !set.Enabled || m.airgapped() || !inWindow(set.Windows, m.now()) {
			continue
		}
		if targets, err := m.Inventory.Targets(ctx); err == nil {
			m.autoApply(ctx, targets)
		}
	}
}

// autoApply starts what the policy allows alone, inside a window; the queue
// runs different projects side by side and one project at a time. It only
// starts what can run now: a queued run would start whenever its turn came,
// after the window had closed. windowLoop starts the rest every 5 minutes
// while the window is open; what doesn't fit waits for the next night.
func (m *Manager) autoApply(ctx context.Context, targets []Target) {
	set := m.Settings()
	if !inWindow(set.Windows, m.now()) {
		return
	}
	m.mu.Lock()
	m.init()
	free := maxParallel - len(m.queue)
	var busy []string
	for id, k := range m.running {
		if busy = append(busy, k); id > 0 {
			free--
		}
	}
	m.mu.Unlock()
	for _, t := range targets {
		if free <= 0 {
			return
		}
		it := m.cached(t.ID)
		if it == nil || it.State != StScheduled || it.Available == nil {
			continue
		}
		if m.activeRunFor(ctx, t.ID) != nil {
			continue
		}
		k := groupKey(t)
		if slices.ContainsFunc(busy, func(b string) bool { return overlap(b, k) }) {
			continue
		}
		if it.Source == "inplace" && it.Available.Tag != it.CurrentTag {
			// What start will check: asked before the pilot, so a refusal
			// doesn't spend one of its actions.
			loc, hl, why, unsure := m.where(ctx, t)
			switch {
			case loc != nil || hl != nil:
				m.recheck(ctx, t.ID) // its compose can be changed now: that way, next pass
				continue
			case why != "":
				m.unschedule(ctx, t.ID, why)
				continue
			case unsure != nil:
				m.unschedule(ctx, t.ID, unsure.Error())
				continue
			}
		}
		// A major always passes the "before" review: without the agent it waits.
		if m.Agents != nil && it.Available.Change != "digest" || it.Available.Change == "major" {
			rv := m.reviewBefore(ctx, it, t)
			if rv == nil || rv.Verdict == "wait" {
				continue
			}
		}
		actor := System
		if m.Gate != nil {
			dec := m.Gate.Decide(ctx, pilotRequest(it))
			if dec.Mode != pilotgate.Auto {
				continue // Ask: the pilot queued an approval and applies it if approved; Never: a person does it
			}
			actor = Actor{Name: "pilot", Kind: "system", PilotID: dec.ID}
		}
		if _, err := m.Apply(ctx, t.ID, it.Available.Tag, actor, false); err != nil {
			m.log().Info("automatic update not started", "container", t.ID, "err", err)
			if actor.PilotID != 0 {
				m.Gate.Done(ctx, actor.PilotID, err)
			}
			m.unschedule(ctx, t.ID, err.Error())
			continue
		}
		free--
		busy = append(busy, k)
	}
}

// pilotRequest describes an update Farranest would start on its own, for the
// autopilot's gate: what, and why it is allowed without a person.
func pilotRequest(it *Item) pilotgate.Request {
	av := it.Available
	strategy := it.Strategy.Kind
	if it.Strategy.Constraint != "" {
		strategy += " " + it.Strategy.Constraint
	}
	var reason string
	switch a := it.Assessment; {
	case a == nil:
		reason = fmt.Sprintf("A %s with strategy %s; the version is %.1f days old. It is verified and rolled back by itself if it fails.", changeWord(av.Change), strategy, av.AgeDays)
	case a.Summary == "":
		reason = fmt.Sprintf("A %s with strategy %s; the version is %.1f days old; %s. It is verified and rolled back by itself if it fails.", changeWord(av.Change), strategy, av.AgeDays, riskWord(a))
	default:
		reason = fmt.Sprintf("A %s with strategy %s; the version is %.1f days old; %s: %s. It is verified and rolled back by itself if it fails.", changeWord(av.Change), strategy, av.AgeDays, riskWord(a), a.Summary)
	}
	params, _ := json.Marshal(map[string]string{"containerId": it.ContainerID, "tag": av.Tag})
	return pilotgate.Request{Action: pilotgate.UpdatesPatch, Target: "update:" + it.ContainerID,
		Title:  fmt.Sprintf("Update %s from %s to %s", it.Name, it.CurrentTag, av.Tag),
		Reason: reason, Source: "rule", Params: params}
}
