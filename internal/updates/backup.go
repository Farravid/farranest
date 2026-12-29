package updates

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/upd"
)

// The copy of an app's data before it changes version (compose mode, a patch
// or a new image of the same tag too, because either can migrate a database):
// the folders its compose project mounts, copied by the agent with the
// project stopped. It is put back when the update fails or the agent finds it
// broken, and forgotten when the look a day later finds it good; the agent
// drops any copy left after keepCopies (7 days).

const stepBackup = "backup"

const noDataFolders = "It mounts no data folders: there is nothing to back up"

const oldAgentCopy = "The machine's agent does not say whether the copy includes all the data"

// maxSnapshot: bigger data (a geocoder's large index) isn't copied.
const maxSnapshot = 20 << 30

// keepSnapshot is how long the agent keeps a copy nobody forgot.
const keepSnapshot = 7 * 24 * time.Hour

// wantsSnapshot: another image comes, forwards. from == to without a digest
// change is a fix of the version that already runs.
func wantsSnapshot(mode, change, from, to string, revertOf *int64) bool {
	return mode == "compose" && revertOf == nil && (from != to || newDigest(change))
}

// newDigest: with the same tag, another image comes. A major is one too: the
// tag moved to another major of its database.
func newDigest(change string) bool { return change == "digest" || change == "major" }

// copyFacts tells the agent whether the update to come will have a copy of
// the app's data, as far as it is known before trying, and what a failure
// costs with it and without it.
func (m *Manager) copyFacts(ctx context.Context, it *Item) string {
	const head = "Copy of its data before updating: "
	if it.Source != "compose" {
		return head + "none, updating this container this way does not make one. If the new version fails, the previous one starts again on the data as the new one left it.\n"
	}
	without := "If it can't be made, the update goes on all the same"
	if bigChange(it.Available.Change) {
		without = "If it can't be made, the update is not made and nothing is touched; it only goes on without a copy when the app mounts no data"
	}
	s := head + "it will be tried just before. Whether it can be made (the agent may copy, the app mounts data folders, they take under 20 GB, there is room) is only known then.\n"
	if last := m.lastBackup(ctx, it.ContainerID); last != nil {
		if last.Status == "ok" {
			s += "In its last update the copy was made.\n"
		} else {
			s += "In its last update there was no copy:\n" + untrusted("agent", clip(last.Message, 300)) + "\n"
		}
	}
	return s + "With the copy, if the new version fails, the previous one comes back with the data as they were: only what was written after the copy is lost. The copy holds the named volumes and the folders inside the agent's compose.roots; a folder mounted from elsewhere is not in it and does not go back. " + without + ". An update without a copy that fails stays on the new version, because the previous one may not read the data any more.\n"
}

// lastBackup is how the copy went in the container's last update that tried
// it. A step skipRest marked as skipped did not try.
func (m *Manager) lastBackup(ctx context.Context, id string) *Step {
	runs, _ := m.Runs(ctx, id, 20)
	for _, r := range runs {
		for _, s := range r.Steps {
			if s.Name == stepBackup && (s.Status == "ok" || s.Status == "failed" || s.Message == noDataFolders) {
				return &s
			}
		}
	}
	return nil
}

// bigChange: without a copy, it waits for a person.
func bigChange(change string) bool { return change == "major" || change == "other" }

// backup takes the copy, if this run planned one. A major without a copy
// doesn't go ahead; anything smaller goes on as before copies existed.
func (x *exec) backup(ctx context.Context, h upd.HostCompose, loc upd.HostLocation) bool {
	if !x.pending(stepBackup) {
		return true
	}
	x.step(stepBackup, "running", "")
	s, err := h.Snapshot(ctx, loc, x.editID(), maxSnapshot)
	if ctx.Err() != nil {
		return false // Farranest is stopping: the next start drops the copy and says so
	}
	if err != nil && strings.Contains(err.Error(), agentproto.NotStartedAgain) {
		// The update would only bring its own service up: a database stopped
		// for the copy would stay down.
		x.step(stepBackup, "failed", err.Error())
		x.fail(ctx, fmt.Sprintf("Its containers were stopped to back up its data and not all of them started again (%s). The version was not changed. Start them by hand", err))
		return false
	}
	if fleet.NoAnswer(err) {
		x.step(stepBackup, "failed", err.Error())
		x.run.Transient = true
		x.fail(ctx, fmt.Sprintf("The machine's agent stopped answering while it backed up the data (%s). The version was not changed", err))
		return false
	}
	if err != nil {
		if bigChange(x.run.ChangeKind) {
			x.step(stepBackup, "failed", err.Error())
			x.fail(ctx, fmt.Sprintf("Could not back up its data before changing version (%s): a major change is not made without a backup. Nothing was touched", err))
			return false
		}
		if x.run.From.Tag == x.run.To.Tag {
			x.step(stepBackup, "failed", fmt.Sprintf("No backup (%s): it goes on, and if the new image fails the previous one comes back with the data as the new one left them", err))
			return true
		}
		x.step(stepBackup, "failed", fmt.Sprintf("No backup (%s): it goes on as before there were backups", err))
		return true
	}
	s.LeftOut = slices.DeleteFunc(s.LeftOut, systemMount)
	if x.run.Database != nil && (s.LeftOut == nil || len(s.LeftOut) > 0) {
		if len(s.Paths) > 0 {
			x.run.Snapshot = &s
			x.forgetSnapshot(ctx)
		}
		if s.LeftOut == nil {
			x.step(stepBackup, "failed", oldAgentCopy)
			x.fail(ctx, "The machine's agent is too old to say whether the copy includes all the data, and the major version of a database is not changed without a complete copy. The version was not changed. Update the agent (reinstall it on the machine) and apply it again")
			return false
		}
		left := strings.Join(s.LeftOut, ", ")
		x.step(stepBackup, "failed", fmt.Sprintf("The copy does not include %s", left))
		x.fail(ctx, fmt.Sprintf("The copy would not include %s, which is outside the agent's compose.roots, and the major version of a database is not changed without a complete copy. The version was not changed. Add its folder to compose.roots, or mount it read-only if the database does not write there", left))
		return false
	}
	if len(s.Paths) == 0 && s.LeftOut == nil && bigChange(x.run.ChangeKind) {
		x.step(stepBackup, "failed", oldAgentCopy)
		x.fail(ctx, "There is nothing Farranest can copy, and the machine's agent is too old to say whether the app has data elsewhere: a major change is not made without a backup. The version was not changed. Update the agent (reinstall it on the machine) and apply it again")
		return false
	}
	if len(s.Paths) == 0 && len(s.LeftOut) > 0 && bigChange(x.run.ChangeKind) {
		left := strings.Join(s.LeftOut, ", ")
		x.step(stepBackup, "failed", fmt.Sprintf("No backup: what it mounts is outside the agent's compose.roots (%s)", left))
		x.fail(ctx, fmt.Sprintf("Its data cannot be backed up, because %s is outside the agent's compose.roots, and a major change is not made without a backup. The version was not changed. Add its folder to compose.roots, or mount it read-only if the app does not write there", left))
		return false
	}
	if len(s.Paths) == 0 && len(s.LeftOut) > 0 {
		x.step(stepBackup, "failed", fmt.Sprintf("No backup: what it mounts is outside the agent's compose.roots (%s)", strings.Join(s.LeftOut, ", ")))
		return true
	}
	if len(s.Paths) == 0 && x.run.Database != nil {
		x.step(stepBackup, "failed", noDataFolders)
		x.fail(ctx, "It mounts no data folders that Farranest can copy, and the major version of a database is not changed without a copy. Nothing was touched")
		return false
	}
	if len(s.Paths) == 0 {
		x.step(stepBackup, "skipped", noDataFolders)
		return true
	}
	x.run.Snapshot = &s
	if len(s.LeftOut) > 0 {
		x.step(stepBackup, "ok", fmt.Sprintf("%s backed up from %s. Not included: %s", sizeWord(s.Bytes), strings.Join(s.Paths, ", "), strings.Join(s.LeftOut, ", ")))
		return true
	}
	x.step(stepBackup, "ok", fmt.Sprintf("%s backed up from %s", sizeWord(s.Bytes), strings.Join(s.Paths, ", ")))
	return true
}

// systemMount: p belongs to the machine's system, not to an app, although the
// app could write to it. The agent leaves out sockets, devices and read-only
// mounts by itself.
func systemMount(p string) bool {
	switch p {
	case "/etc/localtime", "/etc/timezone", "/etc/hosts", "/etc/hostname", "/etc/resolv.conf", "/etc/machine-id":
		return true
	}
	return slices.ContainsFunc([]string{"/dev", "/proc", "/sys", "/run/dbus", "/run/udev", "/usr/share/zoneinfo"},
		func(dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") })
}

func (x *exec) backupFailed() bool {
	return slices.ContainsFunc(x.run.Steps, func(s Step) bool { return s.Name == stepBackup && s.Status == "failed" })
}

// staleCopy: this run resumed after a restart, and the new version has been
// running for so long that putting the copy back would lose more than a
// failed verification may cost.
func (x *exec) staleCopy() bool {
	i := slices.IndexFunc(x.run.Steps, func(s Step) bool { return s.Name == "deploy" && s.At != nil })
	return x.resumed && x.run.Snapshot != nil && i >= 0 && x.m.now().Sub(*x.run.Steps[i].At) > 2*x.m.verifyWindow(x.pol, x.set)
}

// forgetOlder drops the copies of the container's earlier updates that went
// well, now that this one did too and has its own. The copy of an update that
// failed, that the agent found broken a day later or that a person undid,
// from Farranest or by hand (the next run did not start from its version),
// stays for the person: it may be the only one from before a migration.
func (x *exec) forgetOlder(ctx context.Context) {
	if x.run.Snapshot == nil {
		return
	}
	runs := x.m.queryRuns(ctx, `WHERE container_id=? ORDER BY id`, x.run.ContainerID)
	for i, r := range runs {
		if i+1 < len(runs) && runs[i+1].From.Tag != r.To.Tag {
			continue
		}
		if r.State != RSucceeded || r.ID >= x.run.ID || slices.ContainsFunc(runs, func(u Run) bool { return u.RevertOf != nil && *u.RevertOf == r.ID }) {
			continue
		}
		broken := slices.ContainsFunc(r.Steps, func(s Step) bool { return s.Name == stepReviewDay && s.Status == "failed" })
		if r.Snapshot != nil && !broken {
			(&exec{m: x.m, run: &r}).forgetSnapshot(ctx)
		}
	}
}

// forgetSnapshot drops the copy; a failure only leaves it to the agent's
// 7-day cleanup.
func (x *exec) forgetSnapshot(ctx context.Context) {
	s := x.run.Snapshot
	if s == nil {
		return
	}
	if h := x.m.host(); h != nil {
		if err := h.ForgetSnapshot(ctx, *s); err != nil {
			x.m.log().Warn("the data backup was not deleted", "run", x.run.ID, "err", err)
		}
	}
	x.run.Snapshot = nil
	x.m.saveRun(ctx, x.run)
}

func sizeWord(b int64) string {
	if b < 1<<30 {
		return fmt.Sprintf("%d MB", (b+1<<20-1)>>20) // some data is never 0 MB
	}
	return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
}
