package store

import "testing"

// 0005 fills notified_severity of open incidents people were told about, so
// their recovery reaches the channels that got the outage.
func TestNotifiedSeverityBackfill(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO monitors(id,config,created_at) VALUES(1,'{}',0)`,
		`INSERT INTO incidents(id,monitor_id,status,started_at,ended_at,cause,notified) VALUES
			(1,1,'down',0,NULL,'check',1),
			(2,1,'degraded',0,NULL,'check',1),
			(3,1,'down',0,NULL,'check',0),
			(4,1,'down',0,5,'check',1)`,
		`ALTER TABLE incidents DROP COLUMN notified_severity`,
		`DELETE FROM schema_migrations WHERE name='0005_incident_notified_severity.sql'`,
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
	want := map[int]string{1: "critical", 2: "warning", 3: "", 4: ""}
	for id, w := range want {
		var got string
		if err := s.DB.QueryRow(`SELECT notified_severity FROM incidents WHERE id=?`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != w {
			t.Errorf("incident %d: notified_severity %q, want %q", id, got, w)
		}
	}
}
