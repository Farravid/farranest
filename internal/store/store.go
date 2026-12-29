// Package store opens Farranest's SQLite database (WAL) and applies migrations.
package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Store struct{ DB *sql.DB }

func Open(dir string) (*Store, error) {
	path := filepath.Join(dir, "farranest.db")
	if dir == ":memory:" {
		path = "file::memory:?cache=shared"
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	dsn := path + sep + "_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(ON)&_pragma=cache_size(-8000)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	conns := 4
	if testing.Testing() {
		// A query made while rows or a transaction are open needs a second
		// connection: a few at once would stop the hub. Here one is enough to hang.
		conns = 1
	}
	db.SetMaxOpenConns(conns)
	if err := db.Ping(); err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	s := &Store{DB: db}
	if err := s.migrate(); err != nil {
		return nil, err
	}
	return s, nil
}

// Close also waits for the queries under way: sql.DB.Close leaves their
// connections open, and they still write the database's files.
func (s *Store) Close() error {
	err := s.DB.Close()
	for end := time.Now().Add(5 * time.Second); s.DB.Stats().OpenConnections > 0 && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	return err
}

func (s *Store) migrate() error {
	if _, err := s.DB.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (name TEXT PRIMARY KEY)`); err != nil {
		return err
	}
	for _, name := range Migrations() {
		var done int
		if err := s.DB.QueryRow(`SELECT count(*) FROM schema_migrations WHERE name=?`, name).Scan(&done); err != nil {
			return err
		}
		if done > 0 {
			continue
		}
		body, _ := migrations.ReadFile("migrations/" + name)
		tx, err := s.DB.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(string(body)); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %s: %w", name, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations(name) VALUES (?)`, name); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Migrations names every migration this build knows, in the order they run.
func Migrations() []string {
	entries, _ := migrations.ReadDir("migrations")
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

// Lock takes the data directory for this process: the hub holds it while it
// runs, so `farranest restore` can tell it must not replace the database.
// The lock goes away with the process, also when it crashes.
func Lock(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, "farranest.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, ErrLocked
	}
	return f, nil
}

// ErrLocked: another Farranest process is using the data directory.
var ErrLocked = errors.New("another Farranest process is using the data directory")

// GetJSON reads a kv entry into out; it reports false when the key is absent.
func (s *Store) GetJSON(ctx context.Context, key string, out any) (bool, error) {
	var v string
	err := s.DB.QueryRowContext(ctx, `SELECT value FROM kv WHERE key=?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal([]byte(v), out)
}

func (s *Store) PutJSON(ctx context.Context, key string, v any) error {
	return putJSON(ctx, s.DB, key, v)
}

// PutJSONTx is PutJSON inside a transaction.
func PutJSONTx(ctx context.Context, tx *sql.Tx, key string, v any) error {
	return putJSON(ctx, tx, key, v)
}

func putJSON(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO kv(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, string(b))
	return err
}
