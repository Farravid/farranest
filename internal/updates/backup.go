package updates

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/upd"
)

// The copy of an app's data before it changes version (compose mode, minor
// or bigger): the folders its compose project mounts, copied by the agent
// with the project stopped. It is put back when the update fails or the
// agent finds it broken, and forgotten when the look a day later finds it
// good; the agent drops any copy left after keepCopies (7 days).

const stepBackup = "backup"

// maxSnapshot: bigger data (a geocoder's large index) isn't copied.
const maxSnapshot = 20 << 30

// keepSnapshot is how long the agent keeps a copy nobody forgot.
const keepSnapshot = 7 * 24 * time.Hour

// wantsSnapshot: the version changes by more than a patch.
func wantsSnapshot(mode, change, from, to string, revertOf *int64) bool {
	return mode == "compose" && from != to && revertOf == nil && change != "patch" && change != "digest"
}

// bigChange: without a copy, it waits for a person.
func bigChange(change string) bool { return change == "major" || change == "other" }

// backup takes the copy, if this run planned one. A major without a copy
// doesn't go ahead; a minor goes on as before copies existed.
func (x *exec) backup(ctx context.Context, h upd.HostCompose, loc upd.HostLocation) bool {
	if !x.pending(stepBackup) {
		return true
	}
	x.step(stepBackup, "running", "")
	s, err := h.Snapshot(ctx, loc, x.editID(), maxSnapshot)
	if err != nil {
		if bigChange(x.run.ChangeKind) {
			x.step(stepBackup, "failed", err.Error())
			x.fail(ctx, fmt.Sprintf("Could not back up its data before changing version (%s): a major change is not made without a backup. Nothing was touched", err))
			return false
		}
		x.step(stepBackup, "failed", fmt.Sprintf("No backup (%s): it goes on as before there were backups", err))
		return true
	}
	if len(s.Paths) == 0 {
		x.step(stepBackup, "skipped", "It mounts no data folders: there is nothing to back up")
		return true
	}
	x.run.Snapshot = &s
	x.step(stepBackup, "ok", fmt.Sprintf("%s backed up from %s", sizeWord(s.Bytes), strings.Join(s.Paths, ", ")))
	return true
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
