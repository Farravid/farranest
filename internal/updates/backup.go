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
			x.fail(ctx, "No se pudo copiar sus datos antes de cambiar de versión ("+err.Error()+"): un cambio mayor no se hace sin copia. No se ha tocado nada")
			return false
		}
		x.step(stepBackup, "failed", "Sin copia ("+err.Error()+"): sigue como antes de que hubiera copias")
		return true
	}
	if len(s.Paths) == 0 {
		x.step(stepBackup, "skipped", "No monta carpetas con datos: no hay nada que copiar")
		return true
	}
	x.run.Snapshot = &s
	x.step(stepBackup, "ok", fmt.Sprintf("%s copiados de %s", sizeWord(s.Bytes), strings.Join(s.Paths, ", ")))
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
			x.m.log().Warn("no se borró la copia de los datos", "run", x.run.ID, "err", err)
		}
	}
	x.run.Snapshot = nil
	x.m.saveRun(ctx, x.run)
}

// snapshotKept tells a person where the copy still is.
func (x *exec) snapshotKept() string {
	if x.run.Snapshot == nil {
		return ""
	}
	until := x.run.StartedAt.Add(keepSnapshot).Local().Format("02/01")
	return " La copia de sus datos de antes de actualizar (" + x.run.Snapshot.ID + ") sigue en la máquina hasta el " + until + "."
}

func sizeWord(b int64) string {
	if b < 1<<30 {
		return fmt.Sprintf("%d MB", max(b>>20, 1))
	}
	return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
}
