package updates

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/upd"

	"github.com/farravid/farranest/internal/perfiles"
)

func backupSetup(t *testing.T) (*Manager, *hostWorld) {
	t.Helper()
	m, h := setupHost(t, composeTarget("app", "acme/app:1.2.3"))
	h.mu.Lock()
	h.tags["acme/app"] = append(h.tags["acme/app"], "1.3.0")
	h.created["acme/app:1.3.0"] = time.Now().Add(-30 * 24 * time.Hour)
	h.digests["acme/app:1.3.0"] = "sha256:130"
	h.mu.Unlock()
	m.DefaultAuto = "none"
	return m, h
}

func apply(t *testing.T, m *Manager, tag string) Run {
	t.Helper()
	ctx := context.Background()
	m.Check(ctx)
	run, err := m.Apply(ctx, "1:app", tag, Actor{Name: "alex", Kind: "user"}, true)
	if err != nil {
		t.Fatal(err)
	}
	waitRun(t, m, run.ID)
	waitIdle(t, m)
	run, _ = m.Run(ctx, run.ID)
	return run
}

// What the copy left out does not come back, and the message says so.
func TestRollbackSaysWhatDidNotComeBack(t *testing.T) {
	for name, c := range map[string]struct {
		mut  func(*hostWorld)
		says string
		kept bool // without a copy it stays on the new version
	}{
		"left out":                   {func(h *hostWorld) { h.leftOut = []string{"/mnt/pool/media"} }, "/mnt/pool/media", false},
		"an agent that does not say": {func(h *hostWorld) { h.oldAgent = true }, "does not know whether", false},
		"nothing copied":             {func(h *hostWorld) { h.noData, h.leftOut = true, []string{"/mnt/pool/media"} }, "It stays on 1.3.0", true},
	} {
		t.Run(name, func(t *testing.T) {
			m, h := backupSetup(t)
			h.failTag = "1.3.0"
			c.mut(h)
			run := apply(t, m, "1.3.0")
			if run.KeptNew != c.kept || (run.State == RReverted) == c.kept || run.Diagnosis == nil || strings.Contains(*run.Diagnosis, "its data as they were") || !strings.Contains(*run.Diagnosis, c.says) {
				t.Errorf("%s %v", run.State, *run.Diagnosis)
			}
			if s := stepOf(run, stepBackup); len(h.leftOut) > 0 && !strings.Contains(s.Message, "/mnt/pool/media") {
				t.Errorf("%+v", s)
			}
		})
	}
}

// A major with its data out of reach has no copy: it is not made, and the
// person is told which folder is missing. What is of the system is not data.
func TestMajorWithDataOutOfReach(t *testing.T) {
	for name, c := range map[string]struct {
		left     []string
		oldAgent bool
		says     string // "": it goes on
	}{
		"data outside":             {[]string{"/etc/localtime", "/mnt/pool/data"}, false, "because /mnt/pool/data is outside"},
		"only the system's":        {[]string{"/etc/localtime", "/run/dbus", "/sys"}, false, ""},
		"no data":                  {nil, false, ""},
		"an agent that can't tell": {nil, true, "too old"},
		"a name like the system's": {[]string{"/devel/app"}, false, "/devel/app"},
	} {
		t.Run(name, func(t *testing.T) {
			m, h := backupSetup(t)
			h.noData, h.leftOut, h.oldAgent = true, c.left, c.oldAgent
			run := apply(t, m, "2.0.0")
			if run.ChangeKind != "major" {
				t.Fatalf("change %s", run.ChangeKind)
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			if c.says == "" {
				if run.State != RSucceeded || stepOf(run, stepBackup).Status != "skipped" {
					t.Errorf("%s %+v", run.State, stepOf(run, stepBackup))
				}
				return
			}
			if run.State != RFailed || run.KeptNew || run.Diagnosis == nil || !strings.Contains(*run.Diagnosis, c.says) || strings.Contains(*run.Diagnosis, "localtime") {
				t.Errorf("%s %v", run.State, run.Diagnosis)
			}
			if len(h.ups) != 0 || h.files[hostCompose] != testCompose {
				t.Errorf("touched: %v", h.ups)
			}
		})
	}
}

// A minor that fails goes back to the old version with its data as it was.
func TestBackupFailedMinorRestoresTheData(t *testing.T) {
	m, h := backupSetup(t)
	h.failTag = "1.3.0"
	run := apply(t, m, "1.3.0")
	if run.State != RReverted || run.KeptNew || run.Diagnosis == nil || !strings.Contains(*run.Diagnosis, "its data as they were") {
		t.Fatalf("%+v", run)
	}
	if s := stepOf(run, stepBackup); s.Status != "ok" || !strings.Contains(s.Message, "/opt/appdata/app/db") {
		t.Errorf("backup step %+v", s)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.data != "1.2.3" || fmt.Sprint(h.snapLog) != "[copy 1.2.3 restore 1.2.3 forget]" || len(h.snaps) != 0 {
		t.Errorf("data %s, copies %v %v", h.data, h.snapLog, h.snaps)
	}
	if !strings.Contains(h.files[hostCompose], "acme/app:1.2.3") {
		t.Errorf("compose: %s", h.files[hostCompose])
	}
	if run.Snapshot != nil {
		t.Error("a copy put back is forgotten")
	}
}

// A patch can migrate the database too: if it fails, its data go back with it.
func TestBackupFailedPatchRestoresTheData(t *testing.T) {
	m, h := backupSetup(t)
	h.failTag = "1.2.4"
	run := apply(t, m, "1.2.4")
	if run.ChangeKind != "patch" || run.State != RReverted || run.KeptNew {
		t.Fatalf("%+v", run)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.data != "1.2.3" || fmt.Sprint(h.snapLog) != "[copy 1.2.3 restore 1.2.3 forget]" || !strings.Contains(h.files[hostCompose], "acme/app:1.2.3") {
		t.Errorf("data %s, copies %v, compose %s", h.data, h.snapLog, h.files[hostCompose])
	}
}

// latestSetup is an app on «latest» whose tag points to a new image.
func latestSetup(t *testing.T) (*Manager, *hostWorld) {
	t.Helper()
	app := composeTarget("app", "acme/app:latest")
	app.Digests = []string{"docker.io/acme/app@sha256:old"}
	m, h := setupHost(t, app)
	m.DefaultAuto = "none"
	h.mu.Lock()
	h.files[hostCompose] = strings.Replace(testCompose, "1.2.3", "latest", 1)
	h.created["acme/app:latest"] = time.Now().Add(-30 * 24 * time.Hour)
	h.digests["acme/app:latest"] = "sha256:fresh"
	h.mu.Unlock()
	return m, h
}

// The same tag with another image can be any version.
func TestBackupFailedDigestRestoresTheData(t *testing.T) {
	m, h := latestSetup(t)
	h.failTag = "latest"
	run := apply(t, m, "latest")
	if run.ChangeKind != "digest" || run.State != RReverted || stepOf(run, stepBackup).Status != "ok" {
		t.Fatalf("%+v", run)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.data != "1.2.3" || fmt.Sprint(h.snapLog) != "[copy 1.2.3 restore 1.2.3 forget]" || fmt.Sprint(h.ups) != "[app latest  app latest acme/app@sha256:old]" {
		t.Errorf("data %s, copies %v, ups %v", h.data, h.snapLog, h.ups)
	}
}

// Farranest restarted between the copy and the end of a digest update: the
// copy goes back only if the new image ran. If it did not, the old one went on
// writing after the copy.
func TestBackupResumedDigest(t *testing.T) {
	for running, want := range map[string]string{"sha256:old": "[copy 1.2.3 forget]", "sha256:fresh": "[copy 1.2.3 restore 1.2.3 forget]"} {
		t.Run(running, func(t *testing.T) {
			m, h := latestSetup(t)
			ctx := context.Background()
			m.Check(ctx)
			hl, err := h.Locate(ctx, 1, "app", "/opt/appdata/app", []string{hostCompose}, "app", "acme/app:latest")
			if err != nil {
				t.Fatal(err)
			}
			snap, err := h.Snapshot(ctx, *hl, "run-1", maxSnapshot)
			if err != nil {
				t.Fatal(err)
			}
			h.mu.Lock()
			h.targets["1:app"].Digests = []string{"docker.io/acme/app@" + running}
			h.mu.Unlock()
			run := &Run{ContainerID: "1:app", Name: "app", From: Version{Tag: "latest", Digest: "sha256:old"}, To: Version{Tag: "latest", Digest: "sha256:fresh"},
				Mode: "compose", Actor: "system", ActorKind: "system", ChangeKind: "digest", State: RApplying, StartedAt: time.Now(), HostLoc: hl, Snapshot: &snap,
				Steps: []Step{{Name: "backup", Status: "ok"}, {Name: "compose", Status: "skipped"}, {Name: "deploy", Status: "running"}, {Name: "verify", Status: "pending"}, {Name: "notify", Status: "pending"}}}
			if err := m.saveRun(ctx, run); err != nil {
				t.Fatal(err)
			}
			m.enqueue(run.ID)
			got := waitRun(t, m, run.ID)
			h.mu.Lock()
			defer h.mu.Unlock()
			if got.State != RReverted || fmt.Sprint(h.snapLog) != want {
				t.Fatalf("copies %v, want %s: %+v", h.snapLog, want, got)
			}
		})
	}
}

// Without a copy a patch goes on, the step says why, and a failure stays on
// the new version instead of putting the old one on migrated data.
func TestBackupMissingLetsAPatchGoOn(t *testing.T) {
	for name, c := range map[string]struct {
		set          func(*hostWorld)
		status, text string
	}{
		"copy fails":     {func(h *hostWorld) { h.snapErr = errors.New("not enough room to copy 8.0 GB") }, "failed", "No backup (not enough room to copy 8.0 GB)"},
		"no data folder": {func(h *hostWorld) { h.noData = true }, "skipped", "It mounts no data folders"},
	} {
		t.Run(name, func(t *testing.T) {
			m, h := backupSetup(t)
			c.set(h)
			run := apply(t, m, "1.2.4")
			if s := stepOf(run, stepBackup); run.State != RSucceeded || run.Snapshot != nil || s.Status != c.status || !strings.Contains(s.Message, c.text) {
				t.Fatalf("%+v", run)
			}

			m, h = backupSetup(t)
			c.set(h)
			h.failTag = "1.2.4"
			if run = apply(t, m, "1.2.4"); run.State != RFailed || !run.KeptNew {
				t.Fatalf("%+v", run)
			}
		})
	}
}

// A digest without a copy goes on too, and one that fails goes back all the
// same, saying what happens to the data.
func TestBackupMissingLetsADigestGoOn(t *testing.T) {
	for _, fails := range []bool{false, true} {
		m, h := latestSetup(t)
		h.snapErr = errors.New("not enough room to copy 8.0 GB")
		want := RSucceeded
		if fails {
			h.failTag, want = "latest", RReverted
		}
		run := apply(t, m, "latest")
		if msg := stepOf(run, stepBackup).Message; run.State != want || !strings.Contains(msg, "No backup (not enough room") || !strings.Contains(msg, "the data as the new one left them") {
			t.Fatalf("%+v", run)
		}
		if fails && !strings.Contains(*run.Diagnosis, "its data stay as the new image left them") {
			t.Fatalf("%s", *run.Diagnosis)
		}
	}
}

// A new copy takes the place of the one from the update before, unless that
// one was found broken a day later: its copy is for the person.
func TestBackupKeepsOnePerApp(t *testing.T) {
	for _, broken := range []bool{false, true} {
		m, h := backupSetup(t)
		ctx := context.Background()
		first := apply(t, m, "1.2.4")
		if first.State != RSucceeded || first.Snapshot == nil {
			t.Fatalf("%+v", first)
		}
		if broken {
			first.Steps = append(first.Steps, Step{Name: stepReviewDay, Status: "failed"})
			if err := m.saveRun(ctx, &first); err != nil {
				t.Fatal(err)
			}
		}
		second := apply(t, m, "1.3.0")
		first, _ = m.Run(ctx, first.ID)
		h.mu.Lock()
		_, old := h.snaps[fmt.Sprintf("run-%d", first.ID)]
		_, now := h.snaps[fmt.Sprintf("run-%d", second.ID)]
		h.mu.Unlock()
		if second.State != RSucceeded || second.Snapshot == nil || !now || old != broken || (first.Snapshot != nil) != broken {
			t.Errorf("broken %v: old copy %v, new copy %v\n%+v", broken, old, now, first)
		}
	}
}

// The agent is told, before an update, whether it will have a copy and what a
// failure costs.
func TestAgentKnowsAboutTheCopy(t *testing.T) {
	const back = "the previous one comes back with the data as they were"
	facts := func(m *Manager, tag, change string) string {
		it := *m.cached("1:app")
		it.Available = &Available{Tag: tag, Change: change}
		return m.factsBefore(context.Background(), &it, composeTarget("app", "acme/app:1.2.3"))
	}
	has := func(got string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("missing %q in:\n%s", w, got)
			}
		}
	}

	m, _ := backupSetup(t)
	m.Check(context.Background())
	first := facts(m, "1.2.4", "patch")
	has(first, "it will be tried just before", back, "the update goes on all the same", "stays on the new version")
	if strings.Contains(first, "In its last update") {
		t.Errorf("there was no update before:\n%s", first)
	}
	has(facts(m, "2.0.0", "major"), back, "the update is not made and nothing is touched")
	apply(t, m, "1.2.4")
	has(facts(m, "1.3.0", "minor"), "In its last update the copy was made.")

	m, h := backupSetup(t)
	h.snapErr = errors.New("its data takes 91.0 GB, more than the limit")
	apply(t, m, "1.2.4")
	has(facts(m, "1.3.0", "minor"), "In its last update there was no copy:\n<<<untrusted_data", "91.0 GB")

	m, h = backupSetup(t)
	h.noData = true
	apply(t, m, "1.2.4")
	has(facts(m, "1.3.0", "minor"), "In its last update there was no copy:", "It mounts no data folders")

	w := newWorld()
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	m, _ = setup(t, w, nil)
	m.DefaultAuto = "none"
	m.Check(context.Background())
	got := facts(m, "1.2.4", "patch")
	has(got, "Copy of its data before updating: none", "on the data as the new one left it")
	if strings.Contains(got, back) {
		t.Errorf("it promises a copy:\n%s", got)
	}
}

func TestBackupMissingStopsAMajorNotAMinor(t *testing.T) {
	m, h := backupSetup(t)
	h.snapErr = errors.New("its data takes 91.0 GB, more than the limit")
	run := apply(t, m, "1.3.0")
	if run.State != RSucceeded || !strings.Contains(stepOf(run, stepBackup).Message, "No backup") {
		t.Fatalf("a minor goes on without a copy: %+v", run)
	}

	m2, h2 := backupSetup(t)
	h2.snapErr = h.snapErr
	run = apply(t, m2, "2.0.0")
	if run.State != RFailed || run.Diagnosis == nil || !strings.Contains(*run.Diagnosis, "a major change is not made without a backup") {
		t.Fatalf("a major without a copy: %+v", run)
	}
	h2.mu.Lock()
	defer h2.mu.Unlock()
	if len(h2.ups) != 0 || !strings.Contains(h2.files[hostCompose], "acme/app:1.2.3") {
		t.Errorf("nothing may change: ups %v\n%s", h2.ups, h2.files[hostCompose])
	}
}

// The agent's «broken» puts the copy back; its «ok» a day later forgets it.
func TestBackupFollowsTheAgent(t *testing.T) {
	m, h := backupSetup(t)
	a := &fakeAgent{answers: map[string]string{
		"before": `{"verdict":"proceed","text":"Nothing odd.","checks":[]}`,
		"after":  `{"verdict":"broken","text":"The migration failed."}`,
	}}
	m.Agents = perfiles.Func(a.ask)
	run := apply(t, m, "1.3.0")
	h.mu.Lock()
	log := fmt.Sprint(h.snapLog)
	h.mu.Unlock()
	if run.State != RReverted || log != "[copy 1.2.3 restore 1.2.3 forget]" {
		t.Fatalf("roto: %s %+v", log, run)
	}

	m2, h2 := backupSetup(t)
	a2 := &fakeAgent{answers: map[string]string{
		"before": `{"verdict":"proceed","text":"Nothing odd.","checks":[]}`,
		"after":  `{"verdict":"ok","text":"Bien."}`,
		"24h":    `{"verdict":"ok","text":"Sigue bien."}`,
	}}
	m2.Agents = perfiles.Func(a2.ask)
	run = apply(t, m2, "1.3.0")
	if run.State != RSucceeded || run.Snapshot == nil {
		t.Fatalf("the copy stays until the look a day later: %+v", run)
	}
	later := time.Now().Add(100 * time.Second)
	m2.Now = func() time.Time { return later }
	m2.reviewDay(context.Background())
	run, _ = m2.Run(context.Background(), run.ID)
	h2.mu.Lock()
	defer h2.mu.Unlock()
	if run.Snapshot != nil || fmt.Sprint(h2.snapLog) != "[copy 1.2.3 forget]" || h2.data != "1.3.0" {
		t.Errorf("after «ok»: %v %+v", h2.snapLog, run.Snapshot)
	}
}

func TestSizeWord(t *testing.T) {
	for b, want := range map[int64]string{0: "0 MB", 5: "1 MB", 1 << 20: "1 MB", 3 << 29: "1.5 GB"} {
		if got := sizeWord(b); got != want {
			t.Errorf("%d: %q, want %q", b, got, want)
		}
	}
}

// docker compose answered well and the container never became the new one: the
// app went on writing with the old version, and the copy would undo that. If
// the new one ran and died, it may have migrated the data: the copy goes back.
func TestBackupIsOnlyPutBackIfTheNewVersionRan(t *testing.T) {
	for name, c := range map[string]struct{ image, state, log string }{
		"the old one went on": {"1.2.3", "running", "[copy 1.2.3 forget]"},
		"the new one died":    {"1.2.4", "exited", "[copy 1.2.3 restore 1.2.3 forget]"},
	} {
		t.Run(name, func(t *testing.T) {
			m, h := backupSetup(t)
			first := true
			h.hook = func(op string) error {
				if op == "up" && first {
					first = false
					ref, _ := upd.ParseImageRef("acme/app:" + c.image)
					h.setImage("app", ref)
					h.targets["1:app"].State = c.state
				}
				return nil
			}
			run := apply(t, m, "1.2.4")
			h.mu.Lock()
			defer h.mu.Unlock()
			if run.State != RReverted || fmt.Sprint(h.snapLog) != c.log || !strings.Contains(h.files[hostCompose], "1.2.3") {
				t.Fatalf("copies %v: %+v", h.snapLog, run)
			}
		})
	}
}
