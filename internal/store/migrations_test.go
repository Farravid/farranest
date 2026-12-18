package store

import "testing"

// 0015 on a database from before: a machine a person edited keeps its name,
// one only Farranest touched takes the agent's hostname from now on.
func TestNameSetFromAudit(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`ALTER TABLE machines DROP COLUMN name_set`,
		`DELETE FROM schema_migrations WHERE name='0015_machines_name_set.sql'`,
		`INSERT INTO machines(id,name,status_since,created_at) VALUES(1,'63edecb62933',0,0),(2,'Servidor',0,0)`,
		`INSERT INTO audit(at,actor,actor_kind,action,target) VALUES(0,'sistema','system','machine.update','machine:1'),(0,'sam','user','machine.update','machine:2')`,
	} {
		if _, err := s.DB.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	s.Close()
	if s, err = Open(dir); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for id, want := range map[int]bool{1: false, 2: true} {
		var set bool
		if err := s.DB.QueryRow(`SELECT name_set FROM machines WHERE id=?`, id).Scan(&set); err != nil || set != want {
			t.Fatalf("machine %d: name_set %v (%v)", id, set, err)
		}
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
