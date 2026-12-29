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

// keyField is the secrets field of the probe: it only proves which key made
// the copy.
const keyField = "backup.keycheck"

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

// Export writes a consistent copy of db to dst, which must not exist. The
// copy holds password hashes and sealed secrets: only the owner reads it.
func Export(ctx context.Context, db *sql.DB, dst, version string, box *secrets.Box, now time.Time) (Meta, error) {
	// VACUUM INTO accepts an empty file: creating it first means it never
	// exists with the umask's permissions.
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return Meta{}, err
	}
	f.Close()
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, dst); err != nil {
		os.Remove(dst)
		return Meta{}, fmt.Errorf("vacuum into: %w", err)
	}
	if err := os.Chmod(dst, 0o600); err != nil {
		os.Remove(dst)
		return Meta{}, err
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
	if m.KeyCheck, err = box.Seal(keyField, keyProbe); err != nil {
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
	if !box.HasKey(keyField, m.KeyCheck) {
		return m, ErrKey
	}
	return m, nil
}

// Restore replaces the database in dataDir with the copy at src. It refuses
// while a hub holds the data directory. The database it replaces is kept
// next to it, whose path it returns ("" when there was none): as a stamped
// copy when SQLite can still read it, else moved aside as it is, with its
// -wal and -shm, because a damaged database is the usual reason to restore.
//
// The restored database loses the stamp, so a plain copy of it is not taken
// for an export, and its sessions, so everyone signs in again.
func Restore(ctx context.Context, dataDir, src, version string, box *secrets.Box, now time.Time) (Meta, string, error) {
	lock, err := store.Lock(dataDir)
	if err != nil {
		if errors.Is(err, store.ErrLocked) {
			return Meta{}, "", errors.New("Farranest is running with this data directory: stop it first (docker compose stop farranest)")
		}
		return Meta{}, "", err
	}
	defer lock.Close()
	// Check the file that will be renamed into place, not src, which could
	// change between the check and the copy.
	tmp := filepath.Join(dataDir, ".restore.db")
	os.Remove(tmp)
	if err := copyFile(src, tmp); err != nil {
		os.Remove(tmp)
		return Meta{}, "", err
	}
	m, err := Check(ctx, tmp, box)
	if err == nil {
		err = unstamp(ctx, tmp)
	}
	if err != nil {
		os.Remove(tmp)
		return m, "", err
	}
	live := filepath.Join(dataDir, "farranest.db")
	prev := ""
	if _, err := os.Stat(live); err == nil {
		prev = filepath.Join(dataDir, "farranest-before-restore-"+now.UTC().Format("20060102-150405")+".db")
		if err := saveCurrent(ctx, live, prev, version, box, now); err != nil {
			os.Remove(prev)
			if err := moveAside(live, prev); err != nil {
				os.Remove(tmp)
				return m, "", fmt.Errorf("could not keep the current database, nothing was replaced: %w", err)
			}
		}
	}
	// A -wal left next to the new file would be read with it if its header
	// happened to match; with the old database saved, nothing in them is needed.
	for _, ext := range []string{"-wal", "-shm"} {
		if err := os.Remove(live + ext); err != nil && !errors.Is(err, os.ErrNotExist) {
			os.Remove(tmp)
			return m, prev, err
		}
	}
	if err := os.Rename(tmp, live); err != nil {
		os.Remove(tmp)
		return m, prev, err
	}
	return m, prev, syncDir(dataDir)
}

// unstamp removes what must not survive a restore: the stamp and the sessions.
func unstamp(ctx context.Context, path string) error {
	db, err := openFile(path, false)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `DELETE FROM kv WHERE key=?`, metaKey); err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `DELETE FROM sessions`)
	return err
}

// moveAside renames a database SQLite can't copy, with its -wal and -shm.
func moveAside(live, dst string) error {
	if err := os.Rename(live, dst); err != nil {
		return err
	}
	for _, ext := range []string{"-wal", "-shm"} {
		if err := os.Rename(live+ext, dst+ext); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// CleanTemp removes what an export or a restore that died halfway left in
// the data directory. The hub calls it holding the lock, so neither is running.
func CleanTemp(dataDir string) {
	left, _ := filepath.Glob(filepath.Join(dataDir, ".export-*.db"))
	for _, f := range append(left, filepath.Join(dataDir, ".restore.db"), filepath.Join(dataDir, ".restore.db-journal")) {
		os.Remove(f)
	}
}

// saveCurrent copies the live database (stopped hub, so no writer) with the
// same stamp as an export, so it can be restored the same way. Read-only and
// without a checkpoint: if SQLite can't copy it, the file and its -wal must
// be moved aside exactly as they were (only the -shm, an index SQLite
// rebuilds from the -wal, may be rewritten by the attempt).
func saveCurrent(ctx context.Context, live, dst, version string, box *secrets.Box, now time.Time) error {
	db, err := openFile(live, true)
	if err != nil {
		return err
	}
	defer db.Close()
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

// autoTemp is an automatic copy until it is whole.
const autoTemp = ".farranest-auto.tmp"

func isAuto(name string) bool {
	return strings.HasPrefix(name, "farranest-"+autoPrefix) && strings.HasSuffix(name, ".db")
}
