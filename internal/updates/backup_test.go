package updates

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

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

func TestBackupOnlyBeyondAPatch(t *testing.T) {
	m, h := backupSetup(t)
	run := apply(t, m, "1.2.4")
	if run.State != RSucceeded || stepOf(run, stepBackup).Name != "" {
		t.Fatalf("a patch has no copy: %+v", run)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.snapLog) != 0 {
		t.Errorf("copies %v", h.snapLog)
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
