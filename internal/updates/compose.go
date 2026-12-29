package updates

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/gitops"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/upd"
)

// Third-party apps (docs/architecture/host-compose.md): their compose lives only on
// the host, so Farranest does what the person
// would do there, through the machine's agent: change the tag in the image:
// line, docker compose pull and up -d for that service, verify, and put the
// file and the previous image back if it fails. If it failed, the AI proposes
// a change of the compose or .env, and a person applies it, with the same
// verification.

func (m *Manager) host() upd.HostCompose {
	if m.Host == nil {
		return nil
	}
	return m.Host()
}

func splitFiles(s string) []string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// hostLocate finds the compose of a container on its machine. A location
// with Line 0 and an error: the file is there but Farranest can't change it.
func (m *Manager) hostLocate(ctx context.Context, t Target) (*upd.HostLocation, error) {
	h := m.host()
	if h == nil {
		return nil, nil
	}
	l := t.Labels
	loc, err := h.Locate(ctx, t.MachineID, l["com.docker.compose.project"], l["com.docker.compose.project.working_dir"],
		splitFiles(l["com.docker.compose.project.config_files"]), l["com.docker.compose.service"], t.Image)
	if envs := splitFiles(l["com.docker.compose.project.environment_file"]); err == nil && loc != nil && len(envs) > 0 {
		if loc.EnvFiles, err = h.EnvFiles(ctx, *loc, envs); gitops.IsNeedsPerson(err) {
			loc.Line = 0
		} else if err != nil {
			loc = nil // the agent didn't answer: nobody knows yet
		}
	}
	if err != nil {
		m.log().Debug("host compose: cannot be changed", "container", t.ID, "err", err)
	}
	return loc, err
}

func shortDigest(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	if len(d) > 12 {
		return d[:12]
	}
	return d
}

func (x *exec) editID() string { return fmt.Sprintf("run-%d", x.run.ID) }

// applyCompose is the "compose" and "deploy" steps of a compose run.
func (x *exec) applyCompose(ctx context.Context) bool {
	h := x.m.host()
	x.step("compose", "running", "")
	if h == nil {
		x.step("compose", "failed", "Farranest cannot change compose files on this machine")
		x.fail(ctx, "Cannot change the compose file: the machine's agent does not allow it")
		return false
	}
	loc, lerr := x.m.hostLocate(ctx, x.t)
	if ctx.Err() != nil {
		return false // Farranest is stopping: the next start decides
	}
	if gitops.IsNeedsPerson(lerr) {
		x.step("compose", "failed", lerr.Error())
		x.fail(ctx, fmt.Sprintf("Farranest cannot change this container's compose file (%s). Nothing was touched", lerr))
		return false
	}
	if loc == nil || loc.Line == 0 {
		x.step("compose", "failed", "The image: line was not found in the host's compose file")
		x.run.Transient = upd.Transient(lerr)
		x.fail(ctx, "Could not find where to change the image in the compose file: update it by hand")
		return false
	}
	if x.run.RevertOf == nil && x.run.To.Digest != "" && x.m.Registry != nil {
		// docker compose pull takes what the tag points to now; the agent
		// can't pull a digest. A tag that moved since the check would bring
		// an image nobody assessed and that isn't old enough yet.
		if mf, err := x.m.Registry.Resolve(ctx, x.to); err == nil && mf.Digest != "" && mf.Digest != x.run.To.Digest {
			x.step("compose", "skipped", fmt.Sprintf("Tag %s already points to another image", x.to.Tag))
			x.supersede(ctx, fmt.Sprintf("Tag %s already points to another image (%s) than the assessed one (%s): nothing was changed; the next check assesses the new one", x.to.Tag, shortDigest(mf.Digest), shortDigest(x.run.To.Digest)))
			return false
		}
	}
	x.run.HostLoc = loc
	x.m.saveRun(ctx, x.run)
	if !x.backup(ctx, h, *loc) {
		return false
	}

	var files []upd.RepoFile
	msg := ""
	if x.run.FixID != 0 {
		d, err := x.m.loadFix(ctx, `WHERE id=?`, x.run.FixID)
		if err != nil {
			x.step("compose", "failed", "The proposal was not found")
			x.fail(ctx, "The fix proposal was not found")
			return false
		}
		fs, err := x.m.rebuildHostFix(ctx, h, d)
		if ctx.Err() != nil {
			return false
		}
		if err != nil {
			x.step("compose", "failed", err.Error())
			x.fail(ctx, fmt.Sprintf("Could not prepare the fix: %s", err))
			return false
		}
		var names []string
		for _, f := range fs {
			files = append(files, upd.RepoFile{Path: f.Path, Content: []byte(f.NewReal), SHA: f.SHA})
			names = append(names, f.Path)
		}
		msg = fmt.Sprintf("AI fix written to %s", strings.Join(names, ", "))
	} else if x.run.To.Tag != x.ref.Tag {
		f, err := h.ReadFile(ctx, loc.MachineID, loc.Path)
		if ctx.Err() != nil {
			return false
		}
		if err != nil || f == nil {
			x.step("compose", "failed", fmt.Sprintf("Could not read %s: %v", loc.Path, err))
			x.run.Transient = upd.Transient(err)
			x.forgetSnapshot(ctx)
			x.fail(ctx, "Could not read the host's compose file")
			return false
		}
		out, line, err := gitops.EditImageLine(f.Content, loc.Service, x.ref, x.to)
		if err != nil {
			x.step("compose", "failed", err.Error())
			x.fail(ctx, fmt.Sprintf("Cannot change the image: line: %s", err))
			return false
		}
		files = []upd.RepoFile{{Path: loc.Path, Content: out, SHA: f.SHA}}
		msg = fmt.Sprintf("%s:%d now says %s", loc.Path, line, x.run.To.Tag)
	}
	if len(files) > 0 {
		// Saved before writing: when the agent's reply is lost or the hub
		// dies, the agent may have written the files all the same, and only
		// the edit's id lets Farranest put them back.
		after := map[string]string{}
		for _, f := range files {
			sum := sha256.Sum256(f.Content)
			after[f.Path] = hex.EncodeToString(sum[:])
		}
		x.run.HostEdit = &upd.HostEdit{ID: x.editID(), MachineID: loc.MachineID, After: after}
		x.m.saveRun(ctx, x.run)
		e, err := h.WriteFiles(ctx, loc.MachineID, x.editID(), files)
		if ctx.Err() != nil {
			return false
		}
		if err != nil {
			x.step("compose", "failed", err.Error())
			x.run.Transient = upd.Transient(err)
			if rerr := h.Restore(ctx, *x.run.HostEdit); rerr != nil {
				x.revertFailed(ctx, fmt.Sprintf("Could not write the compose file: %s", err),
					fmt.Sprintf("the compose file may already say %s and could not be put back: %s", x.run.To.Tag, rerr))
				return false
			}
			x.forgetSnapshot(ctx) // the version never changed
			x.forgetHostEdit(ctx)
			x.run.HostEdit = nil
			x.fail(ctx, fmt.Sprintf("Could not write the compose file (nothing was changed): %s", err))
			return false
		}
		x.run.HostEdit = &e
		x.step("compose", "ok", msg)
	} else {
		x.step("compose", "skipped", "")
	}

	// The state stays "applying" until verify: a restart in between goes back.
	x.step("deploy", "running", "")
	var from, to string
	if x.run.RevertOf != nil && x.run.To.Tag == x.ref.Tag && x.run.To.Digest != "" {
		// Back to an older digest of the same tag: docker compose can only
		// pull the tag, so the image still on the machine gets it back.
		from, to = x.ref.Name()+"@"+x.run.To.Digest, x.ref.Name()+":"+x.run.To.Tag
	}
	if err := h.Up(ctx, *loc, from, to); err != nil {
		if ctx.Err() != nil {
			return false
		}
		// Usually the pull failed, but with an answer lost or a start that
		// went wrong late, the new version may have run.
		x.step("deploy", "failed", err.Error())
		x.run.Transient = upd.Transient(err)
		if fresh, ok := x.waitAgent(ctx); ok {
			x.settle(ctx, fmt.Sprintf("docker compose could not bring up the new version: %s", err), fresh)
		}
		return false
	}
	if !x.waitDeploy(ctx, x.to, "deploy") {
		// The old one may have gone on running, and writing, all this time.
		if fresh, ok := x.waitAgent(ctx); ok {
			x.settle(ctx, "The new version did not start", fresh)
		}
		return false
	}
	return true
}

// keepNew is the compose way to fail after a version change: the new version
// ran and may have migrated its data, and the old image on migrated data can
// break it for good. It stays; the person is told where the previous state
// is, and the AI tries a fix forward. With a copy, only when it is too old to
// put back (staleCopy).
func (x *exec) keepNew(ctx context.Context, reason string) {
	if x.problem(ctx) == "" && !x.monitorDown() {
		x.noAutoFix = true
	}
	x.run.KeptNew = true
	if s := x.run.Snapshot; s != nil {
		x.addStep("revert", "skipped", fmt.Sprintf("Not going back to %s: its data backup is too old", x.run.From.Tag))
		x.fail(ctx, fmt.Sprintf("%s. It stays on %s: Farranest was away while the new version ran, and putting back the data from before updating would lose what the app wrote since. That backup (%s) stays on the machine until %s.", reason, x.run.To.Tag, s.ID, x.copyUntil()))
		return
	}
	x.addStep("revert", "skipped", fmt.Sprintf("Not going back to %s: the new version may have migrated its data", x.run.From.Tag))
	x.fail(ctx, fmt.Sprintf("%s. It stays on %s: going back to %s on already migrated data may break it. The previous version is in tonight's snapshot of the machine and in the copy of the compose file the agent keeps (%s).", reason, x.run.To.Tag, x.run.From.Tag, x.editID()))
}

// revertCompose puts the compose (and any .env the fix changed) back and
// brings the previous version up again.
func (x *exec) revertCompose(ctx context.Context, reason string) {
	if ctx.Err() != nil {
		return // Farranest is stopping: the next start goes on
	}
	h := x.m.host()
	if h == nil || x.run.HostLoc == nil {
		x.revertFailed(ctx, reason, "Farranest can no longer change the compose file of this machine")
		return
	}
	x.addStep("revert", "running", fmt.Sprintf("Put the compose file and the image back to %s", x.run.From.Tag))
	need := x.deployTimeout()
	if x.run.Snapshot != nil && !x.run.DataBack {
		need += 2 * 3600 * x.m.unit() // the most an agent takes to put a copy back
	}
	x.quiet(ctx, need)
	if e := x.run.HostEdit; e != nil {
		if err := h.Restore(ctx, *e); err != nil {
			if ctx.Err() != nil {
				return
			}
			x.revertFailed(ctx, reason, fmt.Sprintf("could not restore the compose file: %s", err))
			return
		}
	}
	if s := x.run.Snapshot; s != nil && !x.run.DataBack {
		// The new version ran and may have migrated the data: the old one
		// goes back onto the copy taken before.
		if err := h.RestoreSnapshot(ctx, *x.run.HostLoc, *s); err != nil {
			if ctx.Err() != nil {
				return
			}
			x.revertFailed(ctx, reason, fmt.Sprintf("the compose file is back as before, but its data could not be put back from the backup (%s); the app stays stopped and the backup stays on the machine (%s) until 7 days after it was made", err, s.ID))
			return
		}
		x.run.DataBack = true // saved before the old version can write again
		x.m.saveRun(context.Background(), x.run)
	}
	var from, to string
	if x.run.From.Tag == x.ref.Tag && x.run.From.Digest != "" {
		// Same tag both ways: the previous image is still on the machine.
		from, to = x.ref.Name()+"@"+x.run.From.Digest, x.ref.Name()+":"+x.run.From.Tag
	}
	if err := h.Up(ctx, *x.run.HostLoc, from, to); err != nil {
		if ctx.Err() != nil {
			return
		}
		x.revertFailed(ctx, reason, fmt.Sprintf("the compose file is back as before, but docker compose could not bring up the previous version: %s", err))
		return
	}
	back := x.ref
	back.Tag, back.Digest = x.run.From.Tag, ""
	if !x.waitDeploy(ctx, back, "revert") {
		if ctx.Err() != nil {
			return
		}
		x.revertFailed(ctx, reason, "the compose file is back as before, but the previous version did not start again")
		return
	}
	x.forgetHostEdit(ctx)
	copied := x.run.Snapshot
	x.forgetSnapshot(ctx)
	if s := copied; x.run.DataBack && (s == nil || s.LeftOut == nil) {
		x.reverted(ctx, fmt.Sprintf("%s. Went back to %s with the compose file as it was and the data in the copy as they were before updating. Farranest does not know whether the copy left anything out.", reason, x.run.From.Tag))
		return
	} else if x.run.DataBack && len(s.LeftOut) > 0 {
		x.reverted(ctx, fmt.Sprintf("%s. Went back to %s with the compose file as it was. The copy of its data is back in %s, but it did not include %s, which stays as the new version left it.", reason, x.run.From.Tag, strings.Join(s.Paths, ", "), strings.Join(s.LeftOut, ", ")))
		return
	}
	if x.run.DataBack {
		x.reverted(ctx, fmt.Sprintf("%s. Went back to %s with the compose file as it was and its data as they were before updating.", reason, x.run.From.Tag))
		return
	}
	if x.newRan && x.backupFailed() {
		x.reverted(ctx, fmt.Sprintf("%s. Went back to %s with the compose file as it was. There was no backup: its data stay as the new image left them.", reason, x.run.From.Tag))
		return
	}
	x.reverted(ctx, fmt.Sprintf("%s. Went back to %s with the compose file as it was.", reason, x.run.From.Tag))
}

func (x *exec) forgetHostEdit(ctx context.Context) {
	if x.run.HostEdit == nil {
		return
	}
	if h := x.m.host(); h != nil {
		if err := h.Forget(ctx, *x.run.HostEdit); err != nil {
			x.m.log().Warn("the compose copy was not deleted", "run", x.run.ID, "err", err)
		}
	}
}

// readHostFixFiles reads the compose and its env files from the host.
func (m *Manager) readHostFixFiles(ctx context.Context, h upd.HostCompose, loc upd.HostLocation) ([]*fixFile, error) {
	comp, err := h.ReadFile(ctx, loc.MachineID, loc.Path)
	if err != nil || comp == nil {
		return nil, fmt.Errorf("could not read %s: %v", loc.Path, err)
	}
	files := []*fixFile{{Path: loc.Path, Kind: "compose", SHA: comp.SHA, Real: string(comp.Content)}}
	for _, p := range envFiles(loc.Path, comp.Content, loc.Service, loc.EnvFiles...) {
		if f, err := h.ReadFile(ctx, loc.MachineID, p); err == nil && f != nil {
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

func (m *Manager) rebuildHostFix(ctx context.Context, h upd.HostCompose, d *fixData) ([]*fixFile, error) {
	if d.Answer == nil || d.Host == nil {
		return nil, errors.New("the proposal is incomplete")
	}
	files, err := m.readHostFixFiles(ctx, h, *d.Host)
	if err != nil {
		return nil, err
	}
	if len(files) != len(d.Sources) {
		return nil, errors.New("the service files changed since the proposal")
	}
	for _, f := range files {
		if d.Sources[f.Path] != f.SHA {
			return nil, fmt.Errorf("%s changed since the proposal", f.Path)
		}
	}
	from, to, err := fixRefs(d.Image, d.ToTag)
	if err != nil {
		return nil, err
	}
	return applyAnswer(files, *d.Answer, d.Host.Path, d.Host.Service, from, to)
}

// autoFix: after a compose update failed and was reverted, the AI proposes a
// fix and Farranest tells the person, who reviews and applies it. The AI read
// untrusted text (logs, release notes): even a new variable can run code in
// the container (DOCKER_MODS, LD_PRELOAD, NODE_OPTIONS…), so nothing it
// proposes is applied without a person.
func (m *Manager) autoFix(ctx context.Context, runID int64) {
	if m.Fixer == nil || m.ReadOnly {
		return
	}
	actor := Actor{Name: "Farranest (AI)", Kind: "system"}
	f, err := m.ProposeFix(ctx, runID, actor)
	if err != nil {
		m.log().Info("automatic fix: no proposal", "run", runID, "err", err)
		return
	}
	if f.State != FixProposed {
		if f.Error != nil {
			m.log().Info("automatic fix: the AI proposed nothing applicable", "run", runID, "why", *f.Error)
		}
		return
	}
	if m.Notify != nil {
		m.Notify(notify.Notification{Kind: "update.fix", Title: fmt.Sprintf("Fix to review: %s", f.ContainerID),
			Message:  "The AI proposes a fix. Farranest never applies what the AI proposes by itself: review it and apply it from the update.",
			Severity: notify.SeverityWarning, Priority: 3, Tags: []string{"package", "wrench"}})
	}
}

// startAutoFix runs autoFix outside the queue: asking the AI takes minutes.
func (x *exec) startAutoFix() {
	failed := x.run.State == RReverted || x.run.State == RFailed && x.run.KeptNew
	if x.run.Mode != "compose" || !failed || x.noAutoFix || x.run.Transient || x.run.FixID != 0 || x.run.RevertOf != nil {
		return
	}
	x.m.bg.Add(1)
	go func() {
		defer x.m.bg.Done()
		ctx, cancel := context.WithTimeout(x.m.ctx(), 10*time.Minute)
		defer cancel()
		x.m.autoFix(ctx, x.run.ID)
	}()
}
