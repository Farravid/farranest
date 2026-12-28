package updates

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/upd"
)

var (
	byPerson = Actor{Name: "alex", Kind: "user"}
	byKey    = Actor{Name: "bot", Kind: "apikey"}
	byAI     = Actor{Name: "pilot", Kind: "ai"}
	bySystem = Actor{Name: "Farranest", Kind: "system"}
)

// allYes: the AI and the update agent clear everything, so only a rule can
// hold an update.
func allYes(m *Manager) {
	m.Assessor = clearAll{}
	a := &fakeAgent{answers: map[string]string{"before": `{"verdict":"proceed","text":"Fine."}`, "after": `{"verdict":"ok","text":"Works."}`}}
	m.Agents = perfiles.Func(a.ask)
}

func applyCode(t *testing.T, m *Manager, id, tag string, by Actor) (string, string) {
	t.Helper()
	_, err := m.Apply(context.Background(), id, tag, by, by.Kind == "user")
	var ae *ApplyError
	if !errors.As(err, &ae) {
		t.Fatalf("%s %s as %s: %v", id, tag, by.Kind, err)
	}
	return ae.Code, ae.Message
}

func setAuto(t *testing.T, m *Manager, id, auto string, oneMajor bool) {
	t.Helper()
	m.DefaultAuto = "none"
	m.Check(context.Background())
	waitIdle(t, m)
	zero := 0
	if _, err := m.SetPolicy(context.Background(), id, PolicyInput{Kind: "semver", Constraint: ">=1.0.0", Auto: auto, MinAgeDays: &zero, OneMajor: oneMajor}, "alex"); err != nil {
		t.Fatal(err)
	}
}

// The proposed version is the next stop, applied by itself or by hand; after
// it, the following one.
func TestStopsOneAtATime(t *testing.T) {
	ctx := context.Background()
	w := newWorld()
	w.add(gitTarget("1:cloud", "library/nextcloud:30.0.1"))
	w.publish("library/nextcloud", "30.0.1", "30.0.17", "31.0.2", "31.0.14", "32.0.5")
	m, _ := setup(t, w, nil)
	setAuto(t, m, "1:cloud", "none", false)
	for _, want := range []struct {
		tag  string
		left int
	}{{"30.0.17", 1}, {"31.0.14", 0}} {
		m.Check(ctx)
		it, _, _ := m.Item(ctx, "1:cloud")
		if it.Available == nil || it.Available.Tag != want.tag || it.Stop == nil || it.Stop.Tag != want.tag || it.Stop.Target != "32.0.5" || it.Stop.Left != want.left || it.Stop.Text == "" {
			t.Fatalf("want %s: %+v stop %+v", want.tag, it.Available, it.Stop)
		}
		if it.StopRule == nil || !strings.HasPrefix(it.StopRule.Doc, "https://docs.nextcloud.com/") {
			t.Errorf("rule %+v", it.StopRule)
		}
		for _, by := range []Actor{byPerson, byKey, byAI, bySystem} {
			if code, msg := applyCode(t, m, "1:cloud", "32.0.5", by); code != "skips_stop" || !strings.Contains(msg, want.tag) {
				t.Errorf("%s: %s %s", by.Kind, code, msg)
			}
		}
		run, err := m.Apply(ctx, "1:cloud", "", byPerson, true)
		if err != nil {
			t.Fatal(err)
		}
		if r := waitRun(t, m, run.ID); r.State != RSucceeded || r.To.Tag != want.tag {
			t.Fatalf("%+v", r)
		}
		waitIdle(t, m)
	}
	m.Check(ctx)
	if it, _, _ := m.Item(ctx, "1:cloud"); it.Available == nil || it.Available.Tag != "32.0.5" || it.Stop != nil {
		t.Fatalf("after the stops: %+v %+v", it.Available, it.Stop)
	}
}

// auto: major goes through the stops, one run each.
func TestStopsByItself(t *testing.T) {
	ctx := context.Background()
	w := newWorld()
	w.add(gitTarget("1:cloud", "library/nextcloud:30.0.1"))
	w.publish("library/nextcloud", "30.0.1", "30.0.17", "31.0.2", "31.0.14", "32.0.5")
	m, _ := setup(t, w, nil)
	allYes(m)
	setAuto(t, m, "1:cloud", "major", false)
	for range 4 {
		m.Check(ctx)
		waitIdle(t, m)
	}
	runs, err := m.Runs(ctx, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	var tags []string
	for i := len(runs) - 1; i >= 0; i-- {
		tags = append(tags, runs[i].To.Tag)
	}
	if got := strings.Join(tags, " "); got != "30.0.17 31.0.14 32.0.5" {
		it, _, _ := m.Item(ctx, "1:cloud")
		t.Fatalf("%s: %s %v %+v", got, it.State, it.Error, it.Available)
	}
}

// A person asks for one major at a time in an image without a rule.
func TestStopsAskedByAPerson(t *testing.T) {
	ctx := context.Background()
	w := newWorld()
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	w.publish("acme/app", "1.2.3", "1.2.4", "2.0.0", "2.4.1", "3.0.0")
	m, _ := setup(t, w, nil)
	setAuto(t, m, "1:app", "none", false)
	m.Check(ctx)
	if it, _, _ := m.Item(ctx, "1:app"); it.Stop != nil {
		t.Fatalf("no rule: %+v", it.Stop)
	}
	setAuto(t, m, "1:app", "none", true)
	m.Check(ctx)
	it, _, _ := m.Item(ctx, "1:app")
	if !it.Strategy.OneMajor || it.Available == nil || it.Available.Tag != "1.2.4" || it.Stop == nil || it.Stop.Left != 1 || it.StopRule != nil {
		t.Fatalf("%+v %+v %+v", it.Strategy, it.Available, it.Stop)
	}
	if code, _ := applyCode(t, m, "1:app", "2.4.1", byPerson); code != "skips_stop" {
		t.Error(code)
	}
}

func TestStopMissingInTheRegistry(t *testing.T) {
	ctx := context.Background()
	w := newWorld()
	w.add(gitTarget("1:git", "gitlab/gitlab-ce:17.8.1-ce.0"))
	w.publish("gitlab/gitlab-ce", "17.8.1-ce.0", "18.0.1-ce.0", "18.1.0-ce.0")
	m, _ := setup(t, w, nil)
	setAuto(t, m, "1:git", "none", false)
	m.Check(ctx)
	it, _, _ := m.Item(ctx, "1:git")
	if it.State != StError || it.Available != nil || it.Error == nil || !strings.Contains(*it.Error, "17.11") || it.Stop == nil || it.Stop.Missing == "" {
		t.Fatalf("%s %+v %+v", it.State, it.Available, it.Stop)
	}
	if code, msg := applyCode(t, m, "1:git", "18.1.0-ce.0", byPerson); code != "skips_stop" || !strings.Contains(msg, "17.11") {
		t.Errorf("%s %s", code, msg)
	}
}

// nextcloud:latest moved two majors ahead.
func TestStopMovingTag(t *testing.T) {
	ctx := context.Background()
	w := newWorld()
	tg := gitTarget("1:cloud", "library/nextcloud:latest")
	tg.Digests = []string{"nextcloud@sha256:old"}
	w.add(tg)
	w.publish("library/nextcloud", "latest", "30.0.17", "31.0.14", "32.0.5")
	w.env = map[string]map[string]string{"library/nextcloud:latest": {"NEXTCLOUD_VERSION": "32.0.5"}, "sha256:old": {"NEXTCLOUD_VERSION": "30.0.17"}}
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	m.Check(ctx)
	it, _, _ := m.Item(ctx, "1:cloud")
	if it.State != StError || it.Error == nil || !strings.Contains(*it.Error, "31.0.14") {
		t.Fatalf("%s %v", it.State, it.Error)
	}
	if code, _ := applyCode(t, m, "1:cloud", "latest", byPerson); code != "skips_stop" {
		t.Error(code)
	}
	// The image doesn't say its version: a person decides, nobody else.
	w.mu.Lock()
	w.env = nil
	w.mu.Unlock()
	m.Check(ctx)
	if it, _, _ = m.Item(ctx, "1:cloud"); it.State != StAwaiting || it.Error == nil {
		t.Fatalf("%s %v", it.State, it.Error)
	}
	for _, by := range []Actor{byKey, byAI, bySystem} {
		if code, _ := applyCode(t, m, "1:cloud", "", by); code != "approval_required" {
			t.Errorf("%s: %s", by.Kind, code)
		}
	}
}

// dbHost: a database in a compose file of the machine, at mode auto: major.
func dbHost(t *testing.T, image string, tags ...string) (*Manager, *hostWorld) {
	t.Helper()
	tg := composeTarget("app", image)
	repo, tag, _ := strings.Cut(image, ":")
	tg.Digests = []string{repo + "@sha256:" + repo + tag}
	if tag == "latest" || tag == "lts" { // the tag moved
		tg.Digests = []string{repo + "@sha256:old"}
	}
	m, h := setupHost(t, tg)
	h.publish(repo, tags...)
	h.mu.Lock()
	h.files[hostCompose] = strings.Replace(h.files[hostCompose], "acme/app:1.2.3", image, 1)
	h.data = tag
	h.mu.Unlock()
	m.DefaultAuto = "major"
	allYes(m)
	return m, h
}

// Whatever the tag looks like, a database's major waits for a person.
func TestDatabaseMajorNeverAlone(t *testing.T) {
	env := func(k, from, to string, key string) map[string]map[string]string {
		return map[string]map[string]string{key: {k: to}, "sha256:old": {k: from}}
	}
	for _, c := range []struct {
		name, image string
		tags        []string
		env         map[string]map[string]string
		to, why     string
	}{
		{"postgres latest", "library/postgres:latest", []string{"latest"}, env("PG_MAJOR", "17", "18", "library/postgres:latest"), "latest", "PostgreSQL goes from 17 to 18"},
		{"mariadb lts", "library/mariadb:lts", []string{"lts"}, env("MARIADB_VERSION", "1:11.4.5+maria~ubu2404", "1:11.8.2+maria~ubu2404", "library/mariadb:lts"), "lts", "MariaDB goes from 11.4 to 11.8"},
		{"unknown", "library/postgres:latest", []string{"latest"}, nil, "latest", "Neither the tag nor the image says"},
		{"pgvector", "pgvector/pgvector:pg17", []string{"pg17", "pg18"}, nil, "pg18", "PostgreSQL goes from 17 to 18"},
		{"postgis", "postgis/postgis:17-3.5", []string{"17-3.5", "18-3.6"}, nil, "18-3.6", "PostgreSQL goes from 17 to 18"},
		{"timescale", "timescale/timescaledb:2.20.0-pg16", []string{"2.20.0-pg16", "2.21.0-pg17"}, nil, "2.21.0-pg17", "PostgreSQL goes from 16 to 17"},
		{"immich", "immich-app/postgres:16-vectorchord0.4.3", []string{"16-vectorchord0.4.3", "17-vectorchord0.4.3"}, nil, "17-vectorchord0.4.3", "PostgreSQL goes from 16 to 17"},
		{"in the image only", "acme/db:1.0.0", []string{"1.0.0", "1.0.1"}, map[string]map[string]string{"acme/db:1.0.0": {"PG_MAJOR": "16"}, "acme/db:1.0.1": {"PG_MAJOR": "17"}}, "1.0.1", "PostgreSQL goes from 16 to 17"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			m, h := dbHost(t, c.image, c.tags...)
			h.env = c.env
			m.Check(ctx)
			waitIdle(t, m)
			if runs, _ := m.Runs(ctx, "", 10); len(runs) != 0 {
				t.Fatalf("applied by itself: %+v", runs[0])
			}
			for _, by := range []Actor{byKey, byAI, bySystem} {
				if code, _ := applyCode(t, m, "1:app", c.to, by); code != "approval_required" && !(by == bySystem && code == "pinned") {
					t.Errorf("%s: %s", by.Kind, code)
				}
			}
			it, _, _ := m.Item(ctx, "1:app")
			var db *Database
			if it.Available != nil {
				db = it.Available.Database
			}
			if db == nil && it.Beyond != nil {
				db = it.Beyond.Database
			}
			if db == nil || !strings.Contains(db.Why, c.why) || db.Text == "" || db.Doc == "" || db.NoCopy {
				t.Fatalf("%+v", db)
			}
			run, err := m.Apply(ctx, "1:app", c.to, byPerson, true)
			if err != nil {
				t.Fatal(err)
			}
			waitRun(t, m, run.ID)
			waitIdle(t, m)
			r, _ := m.Run(ctx, run.ID)
			if r.ChangeKind != "major" || r.Database == nil || stepOf(r, stepBackup).Status != "ok" {
				t.Errorf("%s %+v %+v", r.ChangeKind, r.Database, stepOf(r, stepBackup))
			}
		})
	}
}

// Same major: the usual rules.
func TestDatabaseSameMajorGoesOn(t *testing.T) {
	ctx := context.Background()
	m, h := dbHost(t, "library/postgres:latest", "latest")
	h.env = map[string]map[string]string{"library/postgres:latest": {"PG_MAJOR": "17"}, "sha256:old": {"PG_MAJOR": "17"}}
	m.Check(ctx)
	it, _, _ := m.Item(ctx, "1:app")
	if it.State == StAwaiting || it.State == StError || it.Available == nil || it.Available.Change != "digest" || it.Available.Database != nil {
		t.Fatalf("%s %+v", it.State, it.Available)
	}
}

// The new major doesn't hide the current one's versions.
func TestDatabaseMajorLeavesTheMinors(t *testing.T) {
	ctx := context.Background()
	m, _ := dbHost(t, "timescale/timescaledb:2.20.0-pg16", "2.20.0-pg16", "2.20.1-pg16", "2.20.1-pg17")
	m.Check(ctx)
	it, _, _ := m.Item(ctx, "1:app")
	if it.Available == nil || it.Available.Tag != "2.20.1-pg16" || it.Available.Database != nil {
		t.Fatalf("%+v beyond %+v", it.Available, it.Beyond)
	}
}

// Without a copy of the data it isn't applied.
func TestDatabaseMajorNeedsTheCopy(t *testing.T) {
	for _, c := range []struct {
		name string
		mut  func(*hostWorld)
		says string
	}{
		{"the copy fails", func(h *hostWorld) { h.snapErr = errors.New("no space left") }, "no space left"},
		{"nothing to copy", func(h *hostWorld) { h.noData = true }, "no data folders"},
		{"the data are on another disk", func(h *hostWorld) { h.leftOut = []string{"/mnt/pool/pg"} }, "/mnt/pool/pg"},
		{"only the data, and on another disk", func(h *hostWorld) { h.noData, h.leftOut = true, []string{"/mnt/pool/pg"} }, "/mnt/pool/pg"},
		{"an agent that does not say", func(h *hostWorld) { h.oldAgent = true }, "reinstall"},
		{"an agent that does not say, nothing to copy", func(h *hostWorld) { h.oldAgent, h.noData = true, true }, "reinstall"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			m, h := dbHost(t, "library/postgres:17", "17", "18")
			c.mut(h)
			m.Check(ctx)
			if it, _, _ := m.Item(ctx, "1:app"); it.Available == nil && it.Beyond == nil {
				t.Fatalf("%+v", it)
			}
			run, err := m.Apply(ctx, "1:app", "18", byPerson, true)
			if err != nil {
				t.Fatal(err)
			}
			waitRun(t, m, run.ID)
			waitIdle(t, m)
			r, _ := m.Run(ctx, run.ID)
			h.mu.Lock()
			defer h.mu.Unlock()
			if r.State != RFailed || stepOf(r, stepBackup).Status != "failed" || len(h.ups) != 0 || !strings.Contains(h.files[hostCompose], "library/postgres:17") {
				t.Errorf("%s %+v ups %v", r.State, stepOf(r, stepBackup), h.ups)
			}
			if r.Diagnosis == nil || !strings.Contains(*r.Diagnosis, c.says) || r.Snapshot != nil || len(h.snaps) != 0 {
				t.Errorf("%v %+v kept %v", *r.Diagnosis, r.Snapshot, h.snaps)
			}
		})
	}
	// In git Farranest can't copy the data: a person does it by hand.
	ctx := context.Background()
	w := newWorld()
	w.add(gitTarget("1:db", "library/postgres:16.4"))
	m, _ := setup(t, w, nil)
	m.Check(ctx)
	if code, _ := applyCode(t, m, "1:db", "17.0", byPerson); code != "no_copy" {
		t.Error(code)
	}
}

// Only the image tells, and the check had not looked at that tag: the person
// reads it before it is applied.
func TestDatabaseMajorIsReadFirst(t *testing.T) {
	ctx := context.Background()
	m, h := dbHost(t, "acme/db:1.0.0", "1.0.0", "1.0.1", "1.0.2")
	h.env = map[string]map[string]string{"acme/db:1.0.0": {"PG_MAJOR": "16"}, "acme/db:1.0.1": {"PG_MAJOR": "17"}, "acme/db:1.0.2": {"PG_MAJOR": "17"}}
	m.Check(ctx)
	code, msg := applyCode(t, m, "1:app", "1.0.1", byPerson)
	if code != "database_major" || !strings.Contains(msg, "pg_dumpall") {
		t.Fatalf("%s %s", code, msg)
	}
	if _, err := m.Apply(ctx, "1:app", "1.0.1", byPerson, true); err != nil {
		t.Fatal(err)
	}
}

// The update agent reads the stop and its reason.
func TestStopInTheAgentsFacts(t *testing.T) {
	w := newWorld()
	w.add(gitTarget("1:cloud", "library/nextcloud:30.0.1"))
	w.publish("library/nextcloud", "30.0.1", "30.0.17", "32.0.5")
	m, _ := setup(t, w, nil)
	it := &Item{ContainerID: "1:cloud", Name: "cloud", Image: "library/nextcloud:30.0.1", CurrentTag: "30.0.1",
		Available: &Available{Tag: "30.0.17", Created: time.Now(), Change: "patch"},
		Stop:      &upd.Stop{Tag: "30.0.17", Target: "32.0.5", Left: 1, Text: "Version 32.0.5 can't be reached in one go"},
		StopRule:  &upd.StopRule{Kind: "major", Doc: "https://docs.nextcloud.com/x"}}
	facts := m.factsBefore(context.Background(), it, gitTarget("1:cloud", it.Image))
	for _, s := range []string{it.Stop.Text, it.StopRule.Doc} {
		if !strings.Contains(facts, s) {
			t.Errorf("%q not in %s", s, facts)
		}
	}
}
