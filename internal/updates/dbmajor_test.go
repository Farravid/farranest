package updates

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func revertCode(t *testing.T, m *Manager, run int64, by Actor) (string, string) {
	t.Helper()
	_, err := m.Revert(context.Background(), run, by, by.Kind == "user")
	var ae *ApplyError
	if !errors.As(err, &ae) {
		t.Fatalf("revert as %s: %v", by.Kind, err)
	}
	return ae.Code, ae.Message
}

// MariaDB 11.4 started on the data 11.8 had converted, and the revert ended
// well. Nobody goes back over a database's major.
func TestRevertOverADatabaseMajor(t *testing.T) {
	pg := func(from, to string) map[string]map[string]string {
		return map[string]map[string]string{"library/postgres:latest": {"PG_MAJOR": to}, "sha256:fresh": {"PG_MAJOR": to}, "sha256:old": {"PG_MAJOR": from}}
	}
	for _, c := range []struct {
		name, image, to string
		tags            []string
		env             map[string]map[string]string
		says            string
	}{
		{"by its tag", "library/postgres:17", "18", []string{"17", "18"}, nil, "PostgreSQL from 18 to 17"},
		{"postgres latest", "library/postgres:latest", "latest", []string{"latest"}, pg("17", "18"), "PostgreSQL from 18 to 17"},
		{"mariadb lts", "library/mariadb:lts", "lts", []string{"lts"}, map[string]map[string]string{"library/mariadb:lts": {"MARIADB_VERSION": "1:11.8.2"}, "sha256:old": {"MARIADB_VERSION": "1:11.4.5"}}, "MariaDB from 11.8 to 11.4"},
		{"the images do not say", "library/postgres:latest", "latest", []string{"latest"}, nil, "cannot tell"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			m, h := dbHost(t, c.image, c.tags...)
			m.DefaultAuto = "none"
			h.env = c.env
			m.Check(ctx)
			run, err := m.Apply(ctx, "1:app", c.to, byPerson, true)
			if err != nil {
				t.Fatal(err)
			}
			if r := waitRun(t, m, run.ID); r.State != RSucceeded {
				t.Fatalf("%+v", r)
			}
			waitIdle(t, m)
			m.Check(ctx)
			h.mu.Lock()
			file, ups := h.files[hostCompose], len(h.ups)
			h.mu.Unlock()
			for _, by := range []Actor{byPerson, byKey, byAI, bySystem} {
				code, msg := revertCode(t, m, run.ID, by)
				if code != "database_major" || !strings.Contains(msg, c.says) || !strings.Contains(msg, "/var/lib/farranest-agent/copias/run-") {
					t.Errorf("%s: %s %s", by.Kind, code, msg)
				}
			}
			// The agent drops the copy after 7 days.
			m.Now = func() time.Time { return time.Now().Add(keepSnapshot + time.Hour) }
			if code, msg := revertCode(t, m, run.ID, byPerson); code != "database_major" || !strings.Contains(msg, "no copy left") {
				t.Errorf("%s %s", code, msg)
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.files[hostCompose] != file || len(h.ups) != ups {
				t.Errorf("something changed: ups %v", h.ups)
			}
		})
	}
}

// Asking for the older version is going back too.
func TestApplyAnOlderDatabaseMajor(t *testing.T) {
	m, _ := dbHost(t, "library/postgres:18", "17", "18")
	m.Check(context.Background())
	for _, by := range []Actor{byPerson, byKey, byAI} {
		if code, msg := applyCode(t, m, "1:app", "17", by); code != "database_major" || !strings.Contains(msg, "PostgreSQL from 18 to 17") {
			t.Errorf("%s: %s %s", by.Kind, code, msg)
		}
	}
}

// Inside the same major it goes back as always.
func TestRevertInsideADatabaseMajor(t *testing.T) {
	ctx := context.Background()
	m, h := dbHost(t, "library/postgres:latest", "latest")
	m.DefaultAuto = "none"
	h.env = map[string]map[string]string{"library/postgres:latest": {"PG_MAJOR": "17"}, "sha256:fresh": {"PG_MAJOR": "17"}, "sha256:old": {"PG_MAJOR": "17"}}
	m.Check(ctx)
	run, err := m.Apply(ctx, "1:app", "", byPerson, true)
	if err != nil {
		t.Fatal(err)
	}
	waitRun(t, m, run.ID)
	waitIdle(t, m)
	m.Check(ctx)
	if run, err = m.Revert(ctx, run.ID, byPerson, true); err != nil {
		t.Fatal(err)
	}
	waitRun(t, m, run.ID)
	waitIdle(t, m)
}

// The tag jumped to another major after the last check, or that check is
// from a Farranest that did not look.
func TestApplyLooksAgain(t *testing.T) {
	ctx := context.Background()
	m, h := dbHost(t, "library/postgres:latest", "latest")
	m.DefaultAuto = "none"
	h.env = map[string]map[string]string{"library/postgres:latest": {"PG_MAJOR": "17"}, "sha256:fresh": {"PG_MAJOR": "17"}, "sha256:old": {"PG_MAJOR": "17"}}
	m.Check(ctx)
	if it, _, _ := m.Item(ctx, "1:app"); it.Available == nil || it.Available.Database != nil {
		t.Fatalf("%+v", it.Available)
	}
	h.mu.Lock()
	h.env["library/postgres:latest"] = map[string]string{"PG_MAJOR": "18"}
	h.digests["library/postgres:latest"] = "sha256:eighteen"
	h.mu.Unlock()
	for _, by := range []Actor{byKey, byAI, bySystem} {
		m.Check(ctx)
		it, _, _ := m.Item(ctx, "1:app")
		c := it
		c.State, c.Available = StAvailable, &Available{Tag: "latest", Digest: "sha256:seventeen", Change: "digest"}
		m.store(ctx, &c)
		if code, _ := applyCode(t, m, "1:app", "", by); code != "approval_required" {
			t.Errorf("%s: %s", by.Kind, code)
		}
		// Now everyone sees why it waits.
		if it, _, _ = m.Item(ctx, "1:app"); it.State != StAwaiting || it.Available.Database == nil || it.Available.Change != "major" {
			t.Errorf("%s: %s %+v", by.Kind, it.State, it.Available)
		}
	}
	it, _, _ := m.Item(ctx, "1:app")
	c := it
	c.Available = &Available{Tag: "latest", Digest: "sha256:seventeen", Change: "digest"}
	m.store(ctx, &c)
	if code, _ := applyCode(t, m, "1:app", "", byPerson); code != "database_major" {
		t.Errorf("a person reads it first: %s", code)
	}
	run, err := m.Apply(ctx, "1:app", "", byPerson, true)
	if err != nil {
		t.Fatal(err)
	}
	r := waitRun(t, m, run.ID)
	waitIdle(t, m)
	if r.State != RSucceeded || r.Database == nil || stepOf(r, stepBackup).Status != "ok" {
		t.Errorf("%+v", r)
	}
}

// A check between a key's request and the person's yes forgets the warning;
// the person read it in the request.
func TestApprovedAfterACheck(t *testing.T) {
	ctx := context.Background()
	m, h := dbHost(t, "acme/db:1.0.0", "1.0.0", "1.0.1", "1.0.2")
	h.env = map[string]map[string]string{"acme/db:1.0.0": {"PG_MAJOR": "16"}, "acme/db:1.0.1": {"PG_MAJOR": "17"}, "acme/db:1.0.2": {"PG_MAJOR": "17"}}
	m.Check(ctx)
	if code, _ := applyCode(t, m, "1:app", "1.0.1", byKey); code != "approval_required" {
		t.Fatal(code)
	}
	it, _, _ := m.Item(ctx, "1:app")
	db := it.DatabaseFor("1.0.1")
	if db == nil {
		t.Fatalf("%+v", it.Beyond)
	}
	seen := db.Why
	m.Check(ctx)
	if it, _, _ = m.Item(ctx, "1:app"); it.DatabaseFor("1.0.1") != nil {
		t.Fatal("the check was to forget it")
	}
	// The tag carries another major now: that is not what was approved.
	h.mu.Lock()
	h.env["acme/db:1.0.1"] = map[string]string{"PG_MAJOR": "18"}
	h.mu.Unlock()
	var ae *ApplyError
	if _, err := m.ApplyApproved(ctx, "1:app", "1.0.1", seen, byKey); !errors.As(err, &ae) || ae.Code != "database_major" {
		t.Fatalf("another major: %v", err)
	}
	h.mu.Lock()
	h.env["acme/db:1.0.1"] = map[string]string{"PG_MAJOR": "17"}
	h.mu.Unlock()
	m.Check(ctx)
	run, err := m.ApplyApproved(ctx, "1:app", "1.0.1", seen, byKey)
	if err != nil {
		t.Fatal(err)
	}
	if r := waitRun(t, m, run.ID); r.State != RSucceeded || r.To.Tag != "1.0.1" {
		t.Errorf("%+v", r)
	}
	waitIdle(t, m)
}
