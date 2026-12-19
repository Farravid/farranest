// Package backup makes consistent copies of Farranest's own database and
// restores one while the hub is stopped (ARCHITECTURE.md, "Backing up
// Farranest").
//
// A copy is one SQLite file made with VACUUM INTO, so it is consistent while
// the hub keeps writing. It holds everything, settings included; secrets stay
// sealed with FARRANEST_SECRET_KEY, which never goes in the copy. A kv entry
// stamped into the copy says which Farranest made it and carries a value
// sealed with that key, so a restore can tell the key differs before any
// secret turns out unreadable.
package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/store"

	_ "modernc.org/sqlite"
)

// Format is the layout of a copy. A restore refuses any other.
const Format = 1

const metaKey = "backup.meta"

// keyProbe is sealed into the copy to check the key at restore time.
const keyProbe = "farranest-backup"

// Meta describes a copy.
type Meta struct {
	Format    int       `json:"format"`
	Version   string    `json:"version"` // of the Farranest that made it
	CreatedAt time.Time `json:"createdAt"`
	Schema    string    `json:"schema"` // newest migration applied
	KeyCheck  string    `json:"keyCheck"`
}

var (
	ErrCorrupt   = errors.New("the copy is damaged: SQLite's integrity check failed")
	ErrNotBackup = errors.New("the file is not a Farranest copy")
	ErrFormat    = errors.New("the copy was made in a format this Farranest does not read")
	ErrNewer     = errors.New("the copy comes from a newer Farranest: update Farranest first, then restore")
	ErrKey       = errors.New("the copy was made with a different FARRANEST_SECRET_KEY: start the restore with the key of the Farranest that made it")
)

// Export writes a consistent copy of db to dst, which must not exist.
func Export(ctx context.Context, db *sql.DB, dst, version string, box *secrets.Box, now time.Time) (Meta, error) {
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, dst); err != nil {
		os.Remove(dst)
		return Meta{}, fmt.Errorf("vacuum into: %w", err)
	}
	m, err := stamp(ctx, dst, version, box, now)
	if err != nil {
		os.Remove(dst)
	}
	return m, err
}

func stamp(ctx context.Context, path, version string, box *secrets.Box, now time.Time) (Meta, error) {
	db, err := openFile(path, false)
	if err != nil {
		return Meta{}, err
	}
	defer db.Close()
	m := Meta{Format: Format, Version: version, CreatedAt: now.UTC()}
	if m.Schema, err = newestMigration(ctx, db); err != nil {
		return Meta{}, err
	}
	if m.KeyCheck, err = box.Seal(keyProbe); err != nil {
		return Meta{}, err
	}
	if err := (&store.Store{DB: db}).PutJSON(ctx, metaKey, m); err != nil {
		return Meta{}, err
	}
	return m, nil
}

func openFile(path string, readOnly bool) (*sql.DB, error) {
	dsn := "file:" + strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(path) + "?_pragma=busy_timeout(5000)"
	if readOnly {
		dsn += "&mode=ro"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, db.Ping()
}

func newestMigration(ctx context.Context, db *sql.DB) (string, error) {
	var name sql.NullString
	err := db.QueryRowContext(ctx, `SELECT max(name) FROM schema_migrations`).Scan(&name)
	return name.String, err
}

// Check opens a copy read-only and says whether this Farranest, with this
// key, can restore it: integrity, format, schema and key.
func Check(ctx context.Context, path string, box *secrets.Box) (Meta, error) {
	if _, err := os.Stat(path); err != nil {
		return Meta{}, err
	}
	db, err := openFile(path, true)
	if err != nil {
		return Meta{}, ErrCorrupt
	}
	defer db.Close()
	var res string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check(1)`).Scan(&res); err != nil || res != "ok" {
		return Meta{}, ErrCorrupt
	}
	var m Meta
	found, err := (&store.Store{DB: db}).GetJSON(ctx, metaKey, &m)
	if err != nil || !found {
		return Meta{}, ErrNotBackup
	}
	if m.Format != Format {
		return m, ErrFormat
	}
	rows, err := db.QueryContext(ctx, `SELECT name FROM schema_migrations`)
	if err != nil {
		return m, ErrNotBackup
	}
	defer rows.Close()
	known := store.Migrations()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return m, err
		}
		if !slices.Contains(known, name) {
			return m, ErrNewer
		}
	}
	if err := rows.Err(); err != nil {
		return m, err
	}
	if p, err := box.Open(m.KeyCheck); err != nil || p != keyProbe {
		return m, ErrKey
	}
	return m, nil
}

// Restore replaces the database in dataDir with the copy at src. It refuses
// while a hub holds the data directory, and keeps the database it replaces
// as a copy next to it, whose path it returns ("" when there was none).
func Restore(ctx context.Context, dataDir, src, version string, box *secrets.Box, now time.Time) (Meta, string, error) {
	lock, err := store.Lock(dataDir)
	if err != nil {
		if errors.Is(err, store.ErrLocked) {
			return Meta{}, "", errors.New("Farranest is running with this data directory: stop it first (docker compose stop farranest)")
		}
		return Meta{}, "", err
	}
	defer lock.Close()
	m, err := Check(ctx, src, box)
	if err != nil {
		return m, "", err
	}
	live := filepath.Join(dataDir, "farranest.db")
	prev := ""
	if _, err := os.Stat(live); err == nil {
		prev = filepath.Join(dataDir, "farranest-before-restore-"+now.UTC().Format("20060102-150405")+".db")
		if err := saveCurrent(ctx, live, prev, version, box, now); err != nil {
			return m, "", fmt.Errorf("could not keep the current database, nothing was replaced: %w", err)
		}
	}
	tmp := filepath.Join(dataDir, ".restore.db")
	if err := copyFile(src, tmp); err != nil {
		os.Remove(tmp)
		return m, prev, err
	}
	if err := os.Rename(tmp, live); err != nil {
		os.Remove(tmp)
		return m, prev, err
	}
	// The old WAL was checkpointed into the old file; its salts don't match
	// the new one anyway, but leave nothing that could be replayed.
	for _, ext := range []string{"-wal", "-shm"} {
		if err := os.Remove(live + ext); err != nil && !errors.Is(err, os.ErrNotExist) {
			return m, prev, err
		}
	}
	return m, prev, nil
}

// saveCurrent copies the live database (stopped hub, so no writer) with the
// same stamp as an export, so it can be restored the same way.
func saveCurrent(ctx context.Context, live, dst, version string, box *secrets.Box, now time.Time) error {
	db, err := openFile(live, false)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return err
	}
	_, err = Export(ctx, db, dst, version, box, now)
	return err
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// FileName is the name a copy gets: farranest-<prefix>20261219-104500.db.
func FileName(prefix string, now time.Time) string {
	return "farranest-" + prefix + now.UTC().Format("20060102-150405") + ".db"
}

// autoPrefix marks the copies the schedule makes: retention deletes only these.
const autoPrefix = "auto-"

func isAuto(name string) bool {
	return strings.HasPrefix(name, "farranest-"+autoPrefix) && strings.HasSuffix(name, ".db")
}
