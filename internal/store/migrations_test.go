package store

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// Differences 0001_base.sql has on purpose against the 32 legacy migrations
// (testdata/legacy), as "table.column": columns no query reads or writes.
var removedOnPurpose = map[string]bool{
	"update_policies.pre_runbook": true,
}

// Facts 0001_base.sql changes on purpose: Spanish identifiers renamed and
// English defaults before the first release. The legacy migration script
// does the same to a legacy database.
var changedOnPurpose = map[string]string{
	`column agent_versions.criterio TEXT notnull=1 default="''" pk=0`:        `column agent_versions.criteria TEXT notnull=1 default="''" pk=0`,
	`column agent_versions.autonomy TEXT notnull=1 default="'propone'" pk=0`: `column agent_versions.autonomy TEXT notnull=1 default="'ask'" pk=0`,
	`column users.language TEXT notnull=1 default="'es'" pk=0`:               `column users.language TEXT notnull=1 default="'en'" pk=0`,
}

var (
	reComment = regexp.MustCompile(`--[^\n]*`)
	reSpace   = regexp.MustCompile(`\s+`)
	reCheck   = regexp.MustCompile(`CHECK\s*\([^()]*(?:\([^()]*\)[^()]*)*\)`)
)

func norm(s string) string {
	return strings.TrimSpace(reSpace.ReplaceAllString(reComment.ReplaceAllString(s, ""), " "))
}

// describe reduces a schema to a set of facts that does not depend on column
// order, whitespace, comments or how a column got there (CREATE or ALTER).
func describe(t *testing.T, db *sql.DB) map[string]bool {
	t.Helper()
	facts := map[string]bool{}
	rows, err := db.Query(`SELECT type, name, tbl_name, sql FROM sqlite_master WHERE name NOT LIKE 'sqlite_%' AND sql IS NOT NULL`)
	if err != nil {
		t.Fatal(err)
	}
	type obj struct{ typ, name, tbl, sql string }
	var objs []obj
	for rows.Next() {
		var o obj
		if err := rows.Scan(&o.typ, &o.name, &o.tbl, &o.sql); err != nil {
			t.Fatal(err)
		}
		objs = append(objs, o)
	}
	rows.Close()
	for _, o := range objs {
		switch o.typ {
		case "index":
			facts["index "+o.name+": "+norm(o.sql)] = true
		case "table":
			facts["table "+o.name] = true
			for _, c := range reCheck.FindAllString(norm(o.sql), -1) {
				facts["check "+o.name+": "+c] = true
			}
			if strings.Contains(strings.ToUpper(o.sql), "WITHOUT ROWID") {
				facts["without rowid "+o.name] = true
			}
			cols, err := db.Query(fmt.Sprintf(`SELECT name, type, "notnull", dflt_value, pk FROM pragma_table_info('%s')`, o.name))
			if err != nil {
				t.Fatal(err)
			}
			for cols.Next() {
				var n, typ string
				var nn, pk int
				var d sql.NullString
				if err := cols.Scan(&n, &typ, &nn, &d, &pk); err != nil {
					t.Fatal(err)
				}
				facts[fmt.Sprintf("column %s.%s %s notnull=%d default=%q pk=%d", o.name, n, typ, nn, d.String, pk)] = true
			}
			cols.Close()
			fks, err := db.Query(fmt.Sprintf(`SELECT "from", "table", "to", on_delete FROM pragma_foreign_key_list('%s')`, o.name))
			if err != nil {
				t.Fatal(err)
			}
			for fks.Next() {
				var a, b, c, d string
				if err := fks.Scan(&a, &b, &c, &d); err != nil {
					t.Fatal(err)
				}
				facts[fmt.Sprintf("fk %s.%s -> %s.%s on delete %s", o.name, a, b, c, d)] = true
			}
			fks.Close()
		}
	}
	return facts
}

func openRaw(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// The squashed base must be the schema the 32 legacy migrations produced, minus
// what removedOnPurpose lists.
func TestBaseSchemaMatchesLegacy(t *testing.T) {
	legacy := openRaw(t)
	files, err := filepath.Glob("testdata/legacy/*.sql")
	if err != nil || len(files) != 32 {
		t.Fatalf("want 32 legacy migrations, got %d (%v)", len(files), err)
	}
	sort.Strings(files)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := legacy.Exec(string(b)); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
	base := openRaw(t)
	b, err := os.ReadFile("migrations/0001_base.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := base.Exec(string(b)); err != nil {
		t.Fatal(err)
	}

	want, got := describe(t, legacy), describe(t, base)
	for old, now := range changedOnPurpose {
		if !want[old] {
			t.Errorf("changedOnPurpose: legacy has no %s", old)
		}
		delete(want, old)
		want[now] = true
	}
	for f := range want {
		if got[f] {
			continue
		}
		// a removed column takes its column fact and the indexes' text with it
		allowed := false
		for r := range removedOnPurpose {
			if strings.HasPrefix(f, "column "+r+" ") {
				allowed = true
			}
		}
		if !allowed {
			t.Errorf("missing in base: %s", f)
		}
	}
	for f := range got {
		if !want[f] {
			t.Errorf("extra in base: %s", f)
		}
	}
}

func TestOpenAppliesBase(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	if err := s.DB.QueryRow(`SELECT count(*) FROM schema_migrations WHERE name='0001_base.sql'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("0001_base.sql not recorded: %d %v", n, err)
	}
}

// An empty database takes every migration, and opening it again applies none
// twice. CI runs this as the migrations job; upgrades from published releases
// join it once there are releases.
func TestMigrateEmpty(t *testing.T) {
	dir := t.TempDir()
	for range 2 {
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		files, _ := migrations.ReadDir("migrations")
		var applied int
		if err := s.DB.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&applied); err != nil {
			t.Fatal(err)
		}
		s.Close()
		if applied != len(files) {
			t.Fatalf("applied %d of %d migrations", applied, len(files))
		}
	}
}

// Choices of a guest's power made before power_set are in the audit log.
func TestGuestPowerChoicesSurviveTheUpgrade(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`ALTER TABLE proxmox_objects DROP COLUMN power_set`,
		`ALTER TABLE proxmox_objects DROP COLUMN power_from`,
		`ALTER TABLE proxmox_links DROP COLUMN guest`,
		`DELETE FROM schema_migrations WHERE name='0009_proxmox_power_links.sql'`,
		`INSERT INTO proxmox_objects(ref,first_seen) VALUES('qemu/100',0),('qemu/101',0)`,
		`INSERT INTO audit(at,actor,action,target) VALUES(0,'admin','proxmox.power','proxmox:qemu/100')`,
	} {
		if _, err := s.DB.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	s.Close()
	if s, err = Open(dir); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var chosen string
	if err := s.DB.QueryRow(`SELECT group_concat(ref) FROM proxmox_objects WHERE power_set=1`).Scan(&chosen); err != nil || chosen != "qemu/100" {
		t.Fatalf("chosen %q, %v", chosen, err)
	}
}

// The table of the changes of apps comes to a database that is in use.
func TestAppEditsOverData(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DROP TABLE app_edits`,
		`DELETE FROM schema_migrations WHERE name='0013_app_edits.sql'`,
		`INSERT INTO monitors(id,config,created_at) VALUES(1,'{}',0)`,
	} {
		if _, err := s.DB.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	s.Close()
	for range 2 {
		if s, err = Open(dir); err != nil {
			t.Fatal(err)
		}
		var monitors, edits int
		if err := s.DB.QueryRow(`SELECT (SELECT count(*) FROM monitors),(SELECT count(*) FROM app_edits)`).Scan(&monitors, &edits); err != nil || monitors != 1 || edits != 0 {
			t.Fatal(monitors, edits, err)
		}
		s.Close()
	}
}

// The titles of conversations leave the activity, and only them.
func TestChatSubjectsLeaveTheActivity(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DELETE FROM schema_migrations WHERE name='0024_chat_subjects.sql'`,
		`INSERT INTO agent_activity(agent,mode,at,subject) VALUES('assistant','chat',0,'my secret is 1234'),('watchdog','diagnosis',0,'sonarr')`,
	} {
		if _, err := s.DB.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	s.Close()
	if s, err = Open(dir); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var got string
	if err := s.DB.QueryRow(`SELECT group_concat(subject) FROM (SELECT subject FROM agent_activity ORDER BY id)`).Scan(&got); err != nil || got != "Conversation,sonarr" {
		t.Fatalf("%q, %v", got, err)
	}
}
