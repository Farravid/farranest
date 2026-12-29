package updates

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/upd"
)

func snapsOf(h *hostWorld) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return fmt.Sprint(h.snaps)
}

// Until an update ends well, the copy of the one before may be the only one.
func TestBackupKeepsTheOldCopyWhenTheNextUpdateFails(t *testing.T) {
	m, h := backupSetup(t)
	apply(t, m, "1.2.4")
	h.mu.Lock()
	h.upFailsTag = "1.3.0"
	h.mu.Unlock()
	if run := apply(t, m, "1.3.0"); run.State != RReverted {
		t.Fatalf("%+v", run)
	}
	if got := snapsOf(h); got != "map[run-1:1.2.3]" {
		t.Errorf("copies %s", got)
	}
}

// Going back by hand does not touch the data: that update's copy is the only
// one from before the migration.
func TestBackupKeepsTheCopyOfAnUndoneUpdate(t *testing.T) {
	m, h := backupSetup(t)
	first := apply(t, m, "1.2.4")
	back, err := m.Revert(context.Background(), first.ID, Actor{Name: "alex", Kind: "user"}, true)
	if err != nil {
		t.Fatal(err)
	}
	waitRun(t, m, back.ID)
	waitIdle(t, m)
	last := apply(t, m, "1.3.0")
	if last.State != RSucceeded {
		t.Fatalf("%+v", last)
	}
	if got := snapsOf(h); !strings.Contains(got, "run-1:1.2.3") || !strings.Contains(got, fmt.Sprintf("run-%d:", last.ID)) {
		t.Errorf("copies %s", got)
	}
}

// interrupted saves a compose run that a restart left in state, with its copy
// made and its deploy step in status since at.
func interrupted(t *testing.T, m *Manager, h *hostWorld, from, to Version, state, deploy string, at time.Time) *Run {
	t.Helper()
	ctx := context.Background()
	m.Check(ctx)
	hl, err := h.Locate(ctx, 1, "app", "/opt/appdata/app", []string{hostCompose}, "app", m.cached("1:app").Image)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := h.Snapshot(ctx, *hl, "run-1", maxSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	run := &Run{ContainerID: "1:app", Name: "app", From: from, To: to, Mode: "compose", Actor: "system", ActorKind: "system",
		ChangeKind: "patch", State: state, StartedAt: at, HostLoc: hl, Snapshot: &snap,
		Steps: []Step{{Name: stepBackup, Status: "ok", At: &at}, {Name: "compose", Status: "ok", At: &at}, {Name: "deploy", Status: deploy, At: &at},
			{Name: "verify", Status: "pending"}, {Name: "notify", Status: "pending"}}}
	if deploy == "pending" {
		run.Steps[0].Status, run.Steps[1].Status, run.Steps[2].At, run.Snapshot = "running", "running", nil, nil
	}
	if err := m.saveRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	return run
}

// The hub comes back in the middle of a verification and the app is unhealthy.
// Soon after, the copy goes back; hours later that would lose what the app
// wrote since, so it stays on the new version and keeps the copy.
func TestBackupTooOldIsNotPutBack(t *testing.T) {
	for _, state := range []string{RVerifying, RApplying} {
		for ago, restored := range map[time.Duration]bool{0: true, time.Hour: false} {
			t.Run(fmt.Sprint(state, ago), func(t *testing.T) {
				m, h := backupSetup(t)
				run := interrupted(t, m, h, Version{Tag: "1.2.3"}, Version{Tag: "1.2.4"}, state, "ok", time.Now().Add(-ago))
				h.mu.Lock()
				ref, _ := upd.ParseImageRef("acme/app:1.2.4")
				h.setImage("app", ref)
				h.targets["1:app"].Health = "unhealthy"
				h.data = "1.2.4"
				h.mu.Unlock()
				m.enqueue(run.ID)
				got := waitRun(t, m, run.ID)
				waitIdle(t, m)
				h.mu.Lock()
				defer h.mu.Unlock()
				if back := h.data == "1.2.3"; back != restored || got.KeptNew == restored || (got.Snapshot == nil) != restored || (len(h.snaps) == 0) != restored {
					t.Fatalf("data %s, copies %v: %+v", h.data, h.snaps, got)
				}
				if !restored && (got.State != RFailed || !strings.Contains(*got.Diagnosis, "would lose what the app wrote since")) {
					t.Fatalf("%+v", got)
				}
			})
		}
	}
}

// Runs resume before the agents connect and with the container list saved
// before the restart: nothing is decided until both are back.
func TestBackupResumeWaitsForTheAgent(t *testing.T) {
	for name, c := range map[string]struct {
		deploy, runs, state, log, ups string
	}{
		"during the copy":       {"pending", "sha256:old", RFailed, "[copy 1.2.3 forget]", "[]"},
		"the new image ran":     {"running", "sha256:fresh", RReverted, "[copy 1.2.3 restore 1.2.3 forget]", "[app latest acme/app@sha256:old]"},
		"the new image did not": {"running", "sha256:old", RReverted, "[copy 1.2.3 forget]", "[app latest acme/app@sha256:old]"},
	} {
		t.Run(name, func(t *testing.T) {
			m, h := latestSetup(t)
			run := interrupted(t, m, h, Version{Tag: "latest", Digest: "sha256:old"}, Version{Tag: "latest", Digest: "sha256:fresh"}, RApplying, c.deploy, time.Now())
			var listed time.Time
			m.ListedAt = func(int64) time.Time {
				h.mu.Lock()
				defer h.mu.Unlock()
				return listed
			}
			h.mu.Lock()
			h.offline = true
			h.mu.Unlock()
			m.enqueue(run.ID)
			time.Sleep(15 * time.Millisecond)
			h.mu.Lock()
			h.offline = false
			h.mu.Unlock()
			time.Sleep(15 * time.Millisecond)
			if r, _ := m.Run(context.Background(), run.ID); finished(r.State) {
				t.Fatalf("decided with the list from before the restart: %+v", r)
			}
			h.mu.Lock()
			h.targets["1:app"].Digests = []string{"docker.io/acme/app@" + c.runs}
			listed = time.Now()
			h.mu.Unlock()
			got := waitRun(t, m, run.ID)
			h.mu.Lock()
			defer h.mu.Unlock()
			if got.State != c.state || fmt.Sprint(h.snapLog) != c.log || fmt.Sprint(h.ups) != c.ups {
				t.Fatalf("copies %v, ups %v: %+v", h.snapLog, h.ups, got)
			}
			if c.deploy == "pending" && (!got.Transient || !strings.Contains(*got.Diagnosis, "before changing anything")) {
				t.Error(*got.Diagnosis)
			}
		})
	}
}

// A run that ended before its copy says nothing about copies.
func TestAgentIsNotToldOfACopyNobodyTried(t *testing.T) {
	m, h := latestSetup(t)
	ctx := context.Background()
	m.Check(ctx)
	h.mu.Lock()
	h.digests["acme/app:latest"] = "sha256:moved"
	h.mu.Unlock()
	run, err := m.Apply(ctx, "1:app", "latest", Actor{Name: "alex", Kind: "user"}, true)
	if err != nil {
		t.Fatal(err)
	}
	waitRun(t, m, run.ID)
	waitIdle(t, m)
	if run, _ = m.Run(ctx, run.ID); !run.Superseded || stepOf(run, stepBackup).Status != "skipped" {
		t.Fatalf("%+v", run)
	}
	it := *m.cached("1:app")
	it.Available = &Available{Tag: "1.3.0", Change: "minor"}
	if got := m.copyFacts(ctx, &it); strings.Contains(got, "In its last update") {
		t.Error(got)
	}
}

// With containers left stopped, or nobody knowing how the copy ended, bringing
// the new version up would hide it: even a patch stops there.
func TestBackupThatLeavesTheAppDownStopsTheUpdate(t *testing.T) {
	for want, err := range map[string]error{
		"Start them by hand":      errors.New("the copy was made, but they did not start again: docker start: exit status 1"),
		"agent stopped answering": fleet.Unanswered(fleet.ErrNotConnected),
	} {
		m, h := backupSetup(t)
		h.snapErr = err
		run := apply(t, m, "1.2.4")
		h.mu.Lock()
		if run.State != RFailed || !strings.Contains(*run.Diagnosis, want) || !strings.Contains(*run.Diagnosis, err.Error()) || len(h.ups) != 0 || h.files[hostCompose] != testCompose {
			t.Errorf("ups %v: %+v", h.ups, run)
		}
		h.mu.Unlock()
	}
}

// Another update ended, and dropped this one's copy, while the agent was
// thinking: the notice does not say that the copy is still there.
func TestReviewDayReadsTheCopyAgain(t *testing.T) {
	m, h := backupSetup(t)
	var run Run
	a := &fakeAgent{answers: map[string]string{
		"before": `{"verdict":"proceed","text":"Nothing odd.","checks":[]}`,
		"after":  `{"verdict":"ok","text":"Fine."}`,
		"24h":    `{"verdict":"broken","text":"It lost its cache."}`,
	}}
	m.Agents = perfiles.Func(func(ctx context.Context, system, user string) (string, error) {
		if strings.HasPrefix(user, "Phase: 24h") {
			r, _ := m.Run(ctx, run.ID)
			(&exec{m: m, run: &r}).forgetSnapshot(ctx)
		}
		return a.ask(ctx, system, user)
	})
	run = apply(t, m, "1.2.4")
	later := time.Now().Add(100 * time.Second)
	m.Now = func() time.Time { return later }
	m.reviewDay(context.Background())
	got, _ := m.Run(context.Background(), run.ID)
	if stepOf(got, stepReviewDay).Status != "failed" || got.Snapshot != nil {
		t.Errorf("%+v", got)
	}
	n := h.notices(2)
	if last := n[len(n)-1]; last.Kind != "update.review" || strings.Contains(last.Message, "stays on the machine") {
		t.Errorf("%+v", last)
	}
}
