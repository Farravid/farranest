package updates

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/upd"
)

// What to do with a compose run nobody saw end: Farranest restarted, or the
// answer to docker compose was lost. The rule: a copy of the data is deleted
// or put back only when it is known which version ran; otherwise it stays and
// a person is told.

const (
	ranUnknown = iota
	ranOld
	ranNew
)

// waitAgent waits until the machine's agent answers and then sends a container
// list: runs resume before the hub listens, with the list saved before the
// restart. fresh is false when that did not happen within the deploy timeout;
// ok is false when ctx ended.
func (x *exec) waitAgent(ctx context.Context) (fresh, ok bool) {
	h, loc := x.m.host(), x.run.HostLoc
	if h == nil || loc == nil {
		return false, ctx.Err() == nil
	}
	timeout := time.Duration(x.set.DeployTimeoutSeconds) * x.m.unit()
	if timeout <= 0 {
		timeout = 900 * x.m.unit()
	}
	deadline := x.m.now().Add(timeout)
	var answered time.Time
	for {
		if answered.IsZero() {
			_, err := h.ReadFile(ctx, loc.MachineID, loc.Path)
			var refused *fleet.RemoteError // an answer too
			if err == nil || errors.As(err, &refused) {
				answered = x.m.now()
			}
		}
		if !answered.IsZero() && (x.m.ListedAt == nil || x.m.ListedAt(loc.MachineID).After(answered)) {
			return true, ctx.Err() == nil
		}
		if x.m.now().After(deadline) {
			return false, ctx.Err() == nil
		}
		if !x.m.sleep(ctx, x.m.poll()) {
			return false, false
		}
	}
}

// ran is which version the container list says ran last. A container that was
// created and never started did not run.
func (x *exec) ran(ctx context.Context) int {
	t, err := x.m.target(ctx, x.run.ContainerID)
	if err != nil {
		x.t.State = ""
		return ranUnknown
	}
	x.t = t
	from, to := x.run.From, x.run.To
	cur, _ := upd.ParseImageRef(t.Image)
	d := localDigest(t, x.ref)
	switch {
	case from.Tag == to.Tag && d != "" && d == from.Digest, from.Tag != to.Tag && cur.Tag == from.Tag:
		return ranOld
	case cur.Tag != to.Tag:
		return ranUnknown
	case t.State == "created":
		return ranOld
	case from.Tag != to.Tag, d != "" && (from.Digest != "" || d == to.Digest):
		return ranNew
	case x.run.State == RVerifying: // it was seen up
		return ranNew
	}
	return ranUnknown
}

// changesImage: false for a fix of the version that already runs. Its digests
// don't tell: From's comes from the machine and To's from the registry.
func (x *exec) changesImage() bool {
	return x.run.From.Tag != x.run.To.Tag || newDigest(x.run.ChangeKind)
}

// reverting: it had begun to go back when Farranest stopped.
func (x *exec) reverting() bool {
	return slices.ContainsFunc(x.run.Steps, func(s Step) bool { return s.Name == "revert" && (s.Status == "running" || s.Status == "ok") })
}

// resumeCompose finishes a compose run a restart interrupted; false: it was
// verifying the new version, and that goes on.
func (x *exec) resumeCompose(ctx context.Context, fresh bool) bool {
	const why = "Farranest restarted halfway through the update"
	t, terr := x.m.target(ctx, x.run.ContainerID)
	if terr == nil {
		x.t = t
	}
	reverting := x.reverting()
	switch {
	case x.run.HostEdit == nil && x.pending("deploy"):
		if x.run.Snapshot == nil && x.run.RevertOf == nil && x.run.FixID == 0 {
			// The copy may have ended with nobody to hear it.
			x.run.Snapshot = &upd.Snapshot{ID: x.editID(), MachineID: x.run.HostLoc.MachineID}
		}
		x.forgetSnapshot(ctx)
		x.run.Transient = true
		x.fail(ctx, "Farranest restarted halfway through the update before changing anything")
	case !fresh:
		x.unsure(ctx, why)
	case reverting:
		x.resumeRevert(ctx, "Farranest restarted while it was going back")
	case terr != nil:
		x.unsure(ctx, why)
	case x.run.State != RVerifying:
		x.settle(ctx, why, fresh)
	case x.changesImage() && x.ran(ctx) != ranNew:
		x.unsure(ctx, why)
	default:
		return false
	}
	return true
}

// resumeInPlace finishes a swap in place that a restart interrupted, or the
// way back from it; false:
// the new container is up, and verifying it goes on.
func (x *exec) resumeInPlace(ctx context.Context) bool {
	why, reverting := "Farranest restarted halfway through the update", x.reverting()
	if reverting {
		why = "Farranest restarted while it was going back"
	}
	var ip upd.InPlace
	if x.m.InPlace != nil {
		ip = x.m.InPlace()
	}
	if ip == nil {
		x.revertFailed(ctx, why, "in-place updating is turned off, so Farranest cannot look at the container")
		return true
	}
	timeout := time.Duration(x.set.DeployTimeoutSeconds) * x.m.unit()
	if timeout <= 0 {
		timeout = 900 * x.m.unit()
	}
	deadline := x.m.now().Add(timeout)
	for {
		rec, err := ip.Recover(ctx, x.t.Name, x.run.StartedAt)
		switch {
		case err != nil && ctx.Err() != nil: // the next start goes on
		case upd.Transient(err) && x.m.now().Before(deadline):
			// After a reboot, the proxy may come up later than Farranest.
			x.m.sleep(ctx, x.m.poll())
			continue
		case err != nil:
			x.revertFailed(ctx, why, err.Error())
		case reverting && rec.Image != x.run.OldImageID:
			x.rollback(ctx, why)
		case reverting:
			x.reverted(ctx, fmt.Sprintf("%s. The previous image was restored.", why))
		case rec.NewID != "":
			x.run.NewID, x.run.OldImageID = rec.NewID, rec.OldImageID
			// The list from before the restart may not have it.
			if x.waitDeploy(ctx, x.to, "recreate") {
				return false
			}
			x.rollback(ctx, "The new version did not start")
		case rec.Restored:
			x.reverted(ctx, fmt.Sprintf("%s. The previous image was restored.", why))
		default:
			x.run.Transient = true
			x.fail(ctx, "Farranest restarted halfway through the update before changing anything")
		}
		return true
	}
}

// settle ends an update whose docker compose up may or may not have run.
func (x *exec) settle(ctx context.Context, reason string, fresh bool) {
	ran := ranUnknown
	if fresh {
		ran = x.ran(ctx)
	}
	switch {
	case ctx.Err() != nil:
	case ran == ranNew:
		// It may have migrated its data.
		x.rollback(ctx, reason)
	case ran == ranOld:
		// The compose may say the new version while the old one runs: the
		// next docker compose up would bring it unverified. The old one kept
		// writing: putting the copy back would lose that.
		x.forgetSnapshot(ctx)
		x.revertCompose(ctx, reason)
	case fresh && x.run.Snapshot == nil && (x.run.From.Tag == x.run.To.Tag || x.run.RevertOf != nil):
		x.revertCompose(ctx, reason) // no copy, and it goes back either way
	default:
		x.unsure(ctx, reason)
	}
}

// resumeRevert finishes a way back that a restart cut. The copy goes back
// again unless it already was and nothing else ran on it.
func (x *exec) resumeRevert(ctx context.Context, reason string) {
	ran := x.ran(ctx)
	if ctx.Err() != nil {
		return
	}
	up := !slices.Contains([]string{"", "created", "exited", "dead"}, x.t.State)
	x.run.DataBack = x.run.DataBack && !up || (x.run.DataBack || x.run.Snapshot != nil) && ran == ranOld && up
	if x.run.Snapshot != nil && !x.run.DataBack {
		if ran == ranUnknown {
			x.unsure(ctx, reason)
			return
		}
		if up && x.staleCopy() {
			x.revertFailed(ctx, reason, fmt.Sprintf("%s went on running, and putting back the data from before updating would lose what the app wrote since. The compose file may already say %s, and the backup (%s) stays on the machine until %s", x.run.To.Tag, x.run.From.Tag, x.run.Snapshot.ID, x.copyUntil()))
			return
		}
	}
	x.revertCompose(ctx, reason)
}

// unsure leaves everything as it is for a person.
func (x *exec) unsure(ctx context.Context, reason string) {
	if s := x.run.Snapshot; s != nil {
		x.revertFailed(ctx, reason, fmt.Sprintf("it is not known which version ran last, so nothing else was touched. The compose file may say %s, and the backup of the data from before updating (%s) stays on the machine until %s", x.run.To.Tag, s.ID, x.copyUntil()))
		return
	}
	x.revertFailed(ctx, reason, fmt.Sprintf("it is not known which version ran last, so nothing else was touched. The compose file may say %s", x.run.To.Tag))
}
