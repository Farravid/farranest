package store

import "testing"

// Migration 0016 over a database in use: nothing is lost, it applies once, and
// a finding can end and come back while two open ones cannot live together.
func TestFindingsOverData(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DROP TABLE house_findings`,
		`DELETE FROM schema_migrations WHERE name='0016_house_findings.sql'`,
		`INSERT INTO monitors(id,config,created_at) VALUES(1,'{}',0)`,
		`INSERT INTO audit(at,actor,action,target) VALUES(0,'admin','a','b')`,
	} {
		if _, err := s.DB.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	s.Close()
	for i := range 2 {
		if s, err = Open(dir); err != nil {
			t.Fatal(err)
		}
		var monitors, audit, findings int
		if err := s.DB.QueryRow(`SELECT (SELECT count(*) FROM monitors),(SELECT count(*) FROM audit),(SELECT count(*) FROM house_findings)`).Scan(&monitors, &audit, &findings); err != nil || monitors != 1 || audit != 1 || findings != i {
			t.Fatal(monitors, audit, findings, err)
		}
		if i == 0 {
			ins := `INSERT INTO house_findings(kind,resource,name,level,title,detail,first_seen,last_seen) VALUES('k','r','n',1,'t','d',1,1)`
			if _, err := s.DB.Exec(ins); err != nil {
				t.Fatal(err)
			}
			if _, err := s.DB.Exec(ins); err == nil {
				t.Error("two open rows of the same finding")
			}
		}
		s.Close()
	}
	if s, err = Open(dir); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, q := range []string{
		`UPDATE house_findings SET ended_at=2`,
		`INSERT INTO house_findings(kind,resource,name,level,title,detail,first_seen,last_seen) VALUES('k','r','n',1,'t','d',3,3)`,
	} {
		if _, err := s.DB.Exec(q); err != nil {
			t.Error(q, err)
		}
	}
}
