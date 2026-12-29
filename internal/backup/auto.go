package backup

import (
	"context"
	"database/sql"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

// Status is the outcome of the newest automatic copy.
type Status struct {
	At    time.Time `json:"at"`
	File  string    `json:"file,omitempty"`
	Bytes int64     `json:"bytes,omitempty"`
	Error string    `json:"error,omitempty"`
}

const statusKey = "backup.auto"

// Auto writes a copy to a folder on a schedule and keeps the newest few
// (Settings › Backup and restore).
type Auto struct {
	DB      *sql.DB
	DataDir string
	Version string
	Box     *secrets.Box
	Conf    func() settings.SelfBackup
	Log     *slog.Logger
	now     func() time.Time
}

func (a *Auto) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

// Dir is where the copies go: the configured folder, or backups/ in the data directory.
func (a *Auto) Dir() string {
	if d := a.Conf().Dir; d != "" {
		return d
	}
	return filepath.Join(a.DataDir, "backups")
}

func (a *Auto) Status(ctx context.Context) (Status, bool) {
	var s Status
	ok, err := (&store.Store{DB: a.DB}).GetJSON(ctx, statusKey, &s)
	return s, ok && err == nil
}

// Run checks every few minutes whether a copy is due.
func (a *Auto) Run(ctx context.Context) {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		a.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Tick makes a copy when the schedule is on and the last one (good or not)
// is older than the interval.
func (a *Auto) Tick(ctx context.Context) {
	c := a.Conf()
	if !c.Enabled {
		return
	}
	now := a.clock()
	if last, ok := a.Status(ctx); ok && now.Sub(last.At) < time.Duration(c.EveryHours)*time.Hour {
		return
	}
	st := a.run(ctx, c, now)
	if st.Error != "" {
		a.Log.Warn("automatic copy of Farranest failed", "dir", a.Dir(), "err", st.Error)
	}
	(&store.Store{DB: a.DB}).PutJSON(ctx, statusKey, st)
}

func (a *Auto) run(ctx context.Context, c settings.SelfBackup, now time.Time) Status {
	st := Status{At: now}
	dir := a.Dir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		st.Error = err.Error()
		return st
	}
	dst := filepath.Join(dir, FileName(autoPrefix, now))
	// Under its own name only when whole: prune counts what has it. What an
	// earlier copy that died halfway left goes first.
	tmp := filepath.Join(dir, autoTemp)
	os.Remove(tmp)
	os.Remove(tmp + "-journal")
	_, err := Export(ctx, a.DB, tmp, a.Version, a.Box, now)
	if err == nil {
		if err = os.Rename(tmp, dst); err != nil {
			os.Remove(tmp)
		}
	}
	if err != nil {
		st.Error = err.Error()
		return st
	}
	st.File = dst
	if fi, err := os.Stat(dst); err == nil {
		st.Bytes = fi.Size()
	}
	if err := prune(dir, c.Keep); err != nil {
		st.Error = "copy made, but old copies could not be removed: " + err.Error()
	}
	return st
}

// prune keeps the newest keep automatic copies in dir; other files are left alone.
func prune(dir string, keep int) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var autos []string
	for _, e := range entries {
		if !e.IsDir() && isAuto(e.Name()) {
			autos = append(autos, e.Name())
		}
	}
	// The name holds the UTC time, so name order is age order.
	sort.Sort(sort.Reverse(sort.StringSlice(autos)))
	for _, n := range autos[min(keep, len(autos)):] {
		if err := os.Remove(filepath.Join(dir, n)); err != nil {
			return err
		}
	}
	return nil
}
