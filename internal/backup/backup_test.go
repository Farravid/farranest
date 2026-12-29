package backup

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

func box(t *testing.T, b byte) *secrets.Box {
	t.Helper()
	var k [32]byte
	k[0] = b
	x, err := secrets.New(secrets.Keys{Seal: k})
	if err != nil {
		t.Fatal(err)
	}
	return x
}

// install opens a data directory the way the hub does, with a token sealed
// in the settings and a monitor.
func install(t *testing.T, dir string, bx *secrets.Box) *store.Store {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	set, err := settings.Load(ctx, st, bx, "tcp://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := set.Update(ctx, func(a *settings.All) error {
		a.General.PublicURL = "https://farranest.home.arpa"
		a.Notifications.Ntfy.Token, err = set.Seal(settings.FieldNtfyToken, "tk_example")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`INSERT INTO users(username,role,created_at) VALUES('sam','admin',1);
		INSERT INTO sessions(token_hash,user_id,csrf,created_at,last_seen,expires_at) VALUES(x'01',1,'c',1,1,9999999999999)`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`INSERT INTO monitors(config,created_at) VALUES('{"name":"Shop","type":"http","target":"https://shop.example.com"}',1);
		INSERT INTO services(id,name,created_at) VALUES(1,'Shop',1);
		INSERT INTO service_images(service_id,hash,type,data) VALUES(1,'h','image/png',x'89504e470d0a1a0a00ff')`); err != nil {
		t.Fatal(err)
	}
	return st
}

func dump(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	out := map[string]string{}
	rows, err := db.Query(`SELECT key, value FROM kv WHERE key NOT LIKE 'backup.%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		rows.Scan(&k, &v)
		out["kv:"+k] = v
	}
	var n string
	db.QueryRow(`SELECT group_concat(config) FROM monitors`).Scan(&n)
	out["monitors"] = n
	n = ""
	db.QueryRow(`SELECT group_concat(service_id||' '||hash||' '||type||' '||hex(data)) FROM service_images`).Scan(&n)
	out["images"] = n
	return out
}

func TestExportRestoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	bx := box(t, 1)
	src := install(t, t.TempDir(), bx)
	defer src.Close()
	want := dump(t, src.DB)

	file := filepath.Join(t.TempDir(), FileName("", time.Now()))
	m, err := Export(ctx, src.DB, file, "1.2.3", bx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if m.Format != Format || m.Version != "1.2.3" || m.Schema != slices.Max(store.Migrations()) {
		t.Fatalf("meta: %+v", m)
	}

	// A fresh install with the same key, already started once.
	dst := t.TempDir()
	fresh, err := store.Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	fresh.Close()
	if err := os.WriteFile(filepath.Join(dst, "farranest.db-wal"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	got, prev, err := Restore(ctx, dst, file, "1.2.3", bx, now)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != "1.2.3" || prev != filepath.Join(dst, "farranest-before-restore-20261219-100000.db") {
		t.Fatalf("restore: %+v %q", got, prev)
	}
	if _, err := Check(ctx, prev, bx); err != nil {
		t.Fatalf("the replaced database is kept as a copy that restores the same way: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "farranest.db-wal")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old WAL left behind: %v", err)
	}

	st, err := store.Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if have := dump(t, st.DB); !mapsEqual(have, want) {
		t.Fatalf("data differs:\n have %v\n want %v", have, want)
	}
	set, err := settings.Load(ctx, st, bx, "tcp://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	if tok := set.Reveal(settings.FieldNtfyToken, set.Get().Notifications.Ntfy.Token); tok != "tk_example" {
		t.Fatalf("secret after restore: %q", tok)
	}
	var users, sessions int
	st.DB.QueryRow(`SELECT (SELECT count(*) FROM users), (SELECT count(*) FROM sessions)`).Scan(&users, &sessions)
	if users != 1 || sessions != 0 {
		t.Fatalf("users kept, sessions cleared: %d users, %d sessions", users, sessions)
	}
	// The restored database is no longer an export: a cp of it is refused.
	if _, err := Check(ctx, filepath.Join(dst, "farranest.db"), bx); !errors.Is(err, ErrNotBackup) {
		t.Fatalf("restored database still stamped: %v", err)
	}
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("an export is for its owner only: %v %v", fi.Mode(), err)
	}
	if fi, err := os.Stat(prev); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the kept database is for its owner only: %v %v", fi.Mode(), err)
	}
	if _, err := os.Stat(filepath.Join(dst, ".restore.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf(".restore.db left: %v", err)
	}
}

// A damaged database is the usual reason to restore: SQLite can't copy it,
// so it is moved aside as it is, with its -wal and -shm.
func TestRestoreOverDamagedDatabase(t *testing.T) {
	ctx := context.Background()
	bx := box(t, 1)
	file := exported(t, bx)
	dst := t.TempDir()
	live := filepath.Join(dst, "farranest.db")
	garbage := []byte(strings.Repeat("not a database at all ", 300))
	os.WriteFile(live, garbage, 0o600)
	os.WriteFile(live+"-wal", []byte("wal"), 0o600)
	os.WriteFile(live+"-shm", []byte("shm"), 0o600)

	_, prev, err := Restore(ctx, dst, file, "1.0.0", bx, time.Now())
	if err != nil {
		t.Fatalf("restore over a damaged database: %v", err)
	}
	if b, _ := os.ReadFile(prev); string(b) != string(garbage) {
		t.Fatal("the damaged database is kept byte for byte")
	}
	if b, _ := os.ReadFile(prev + "-wal"); string(b) != "wal" {
		t.Fatalf("-wal not kept as it was: %q", b)
	}
	for _, ext := range []string{"-wal", "-shm"} {
		// -shm is an index SQLite may rewrite when it opens the file; it only has to go along.
		if _, err := os.Stat(prev + ext); err != nil {
			t.Fatalf("%s not moved with it: %v", ext, err)
		}
		if _, err := os.Stat(live + ext); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s left next to the restored database", ext)
		}
	}
	st, err := store.Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var n int
	st.DB.QueryRow(`SELECT count(*) FROM monitors`).Scan(&n)
	if n != 1 {
		t.Fatalf("restored data: %d monitors", n)
	}
}

func TestCleanTemp(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{".export-0a1b.db", ".restore.db", "farranest.db", "farranest-before-restore-20261219-100000.db"} {
		os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o600)
	}
	CleanTemp(dir)
	entries, _ := os.ReadDir(dir)
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if want := []string{"farranest-before-restore-20261219-100000.db", "farranest.db"}; !slices.Equal(left, want) {
		t.Fatalf("left %v, want %v", left, want)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func exported(t *testing.T, bx *secrets.Box) string {
	t.Helper()
	st := install(t, t.TempDir(), bx)
	defer st.Close()
	file := filepath.Join(t.TempDir(), "copy.db")
	if _, err := Export(context.Background(), st.DB, file, "1.0.0", bx, time.Now()); err != nil {
		t.Fatal(err)
	}
	return file
}

// restoreInto restores into a data directory that already has a database
// and checks it was left as it was.
func restoreInto(t *testing.T, file string, bx *secrets.Box) error {
	t.Helper()
	dir := t.TempDir()
	st := install(t, dir, bx)
	before := dump(t, st.DB)
	st.Close()
	_, prev, err := Restore(context.Background(), dir, file, "1.0.0", bx, time.Now())
	if _, serr := os.Stat(filepath.Join(dir, ".restore.db")); !errors.Is(serr, os.ErrNotExist) {
		t.Fatal(".restore.db left after a refused copy")
	}
	if err != nil && prev != "" {
		t.Fatalf("a refused copy must not touch the data directory, got %q", prev)
	}
	if err != nil {
		st, _ := store.Open(dir)
		defer st.Close()
		if !mapsEqual(dump(t, st.DB), before) {
			t.Fatal("a refused copy changed the database")
		}
	}
	return err
}

func TestRestoreRefusesFutureSchema(t *testing.T) {
	bx := box(t, 1)
	file := exported(t, bx)
	db, _ := openFile(file, false)
	if _, err := db.Exec(`INSERT INTO schema_migrations(name) VALUES ('9999_from_the_future.sql')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if err := restoreInto(t, file, bx); !errors.Is(err, ErrNewer) {
		t.Fatalf("want ErrNewer, got %v", err)
	}
}

func TestRestoreRefusesCorruptCopy(t *testing.T) {
	bx := box(t, 1)
	for name, damage := range map[string]func(b []byte) []byte{
		"pages overwritten": func(b []byte) []byte {
			for i := 4096; i < len(b) && i < 4096*4; i++ {
				b[i] = 0xA5
			}
			return b
		},
		"truncated":  func(b []byte) []byte { return b[:len(b)/2] },
		"not sqlite": func([]byte) []byte { return []byte(strings.Repeat("not a database ", 400)) },
	} {
		t.Run(name, func(t *testing.T) {
			file := exported(t, bx)
			b, _ := os.ReadFile(file)
			os.WriteFile(file, damage(b), 0o600)
			if err := restoreInto(t, file, bx); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("want ErrCorrupt, got %v", err)
			}
		})
	}
}

func TestRestoreRefusesOtherKeyAndPlainDatabase(t *testing.T) {
	file := exported(t, box(t, 1))
	if err := restoreInto(t, file, box(t, 2)); !errors.Is(err, ErrKey) {
		t.Fatalf("other key: %v", err)
	}
	// A database copied by hand, without the stamp of an export.
	dir := t.TempDir()
	install(t, dir, box(t, 1)).Close()
	if err := restoreInto(t, filepath.Join(dir, "farranest.db"), box(t, 1)); !errors.Is(err, ErrNotBackup) {
		t.Fatalf("plain database: %v", err)
	}
}

func TestRestoreRefusesWhileHubRuns(t *testing.T) {
	bx := box(t, 1)
	file := exported(t, bx)
	dir := t.TempDir()
	lock, err := store.Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, _, err := Restore(context.Background(), dir, file, "1.0.0", bx, time.Now()); err == nil || !strings.Contains(err.Error(), "stop it first") {
		t.Fatalf("want refusal, got %v", err)
	}
}

func TestAutoCopiesAndRetention(t *testing.T) {
	ctx := context.Background()
	bx := box(t, 1)
	data := t.TempDir()
	st := install(t, data, bx)
	defer st.Close()
	out := t.TempDir()
	os.WriteFile(filepath.Join(out, "farranest-mine.db"), []byte("x"), 0o600)
	conf := settings.SelfBackup{Enabled: false, Dir: out, EveryHours: 24, Keep: 2}
	now := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	a := &Auto{DB: st.DB, DataDir: data, Version: "1.0.0", Box: bx, Conf: func() settings.SelfBackup { return conf },
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), now: func() time.Time { return now }}

	a.Tick(ctx)
	if _, ok := a.Status(ctx); ok {
		t.Fatal("off: no copy")
	}
	conf.Enabled = true
	for i := 0; i < 4; i++ {
		a.Tick(ctx)
		a.Tick(ctx) // not due yet
		now = now.Add(25 * time.Hour)
	}
	entries, _ := os.ReadDir(out)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	want := []string{"farranest-auto-20261203-050000.db", "farranest-auto-20261204-060000.db", "farranest-mine.db"}
	if !slices.Equal(names, want) {
		t.Fatalf("files: %v, want %v", names, want)
	}
	s, _ := a.Status(ctx)
	if s.Error != "" || s.File != filepath.Join(out, want[1]) || s.Bytes == 0 {
		t.Fatalf("status: %+v", s)
	}
	if _, err := Check(ctx, s.File, bx); err != nil {
		t.Fatalf("an automatic copy restores like a download: %v", err)
	}
	if fi, _ := os.Stat(s.File); fi.Mode().Perm() != 0o600 {
		t.Fatalf("automatic copy mode %v", fi.Mode())
	}

	conf.Dir = filepath.Join(out, "farranest-mine.db", "sub") // under a file: cannot be created
	a.Tick(ctx)
	if s, _ := a.Status(ctx); s.Error == "" {
		t.Fatal("a failure is recorded")
	}
}

// If Farranest dies during a copy, what it leaves must not look like a copy:
// it would count as one of those to keep and push a good one out.
func TestAutoCopyHasItsNameOnlyWhenWhole(t *testing.T) {
	ctx := context.Background()
	bx := box(t, 1)
	data, out := t.TempDir(), t.TempDir()
	st := install(t, data, bx)
	defer st.Close()
	if _, err := st.DB.Exec(`CREATE TABLE padding(b BLOB); INSERT INTO padding SELECT randomblob(20000000)`); err != nil {
		t.Fatal(err)
	}
	half := filepath.Join(out, autoTemp)
	os.WriteFile(half, []byte("half a copy"), 0o600)
	conf := settings.SelfBackup{Enabled: true, Dir: out, EveryHours: 24, Keep: 2}
	a := &Auto{DB: st.DB, DataDir: data, Version: "1.0.0", Box: bx, Conf: func() settings.SelfBackup { return conf }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	done := make(chan struct{})
	go func() { a.Tick(ctx); close(done) }()
	first := int64(-1)
	for running := true; running; {
		select {
		case <-done:
			running = false
		case <-time.After(200 * time.Microsecond):
		}
		entries, _ := os.ReadDir(out)
		for _, e := range entries {
			if fi, err := e.Info(); err == nil && isAuto(e.Name()) && first < 0 {
				first = fi.Size()
			}
		}
	}
	if s, _ := a.Status(ctx); s.Error != "" || first != s.Bytes {
		t.Fatalf("seen with %d bytes under its final name: %+v", first, s)
	}
	if entries, _ := os.ReadDir(out); len(entries) != 1 {
		t.Fatalf("left behind: %v", entries)
	}
}
