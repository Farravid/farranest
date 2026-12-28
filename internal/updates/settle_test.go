package updates

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/upd"
)

// The hub died while it was going back and returns hours later: it finishes,
// and does not put the copy back over what the old version wrote since.
func TestResumeFinishesTheWayBack(t *testing.T) {
	for name, c := range map[string]struct {
		image, state, data string
		dataBack           bool
		want, log          string
	}{
		"data back, app stopped":      {"1.2.4", "exited", "1.2.3", true, RReverted, "[copy 1.2.3 forget]"},
		"data not back, app stopped":  {"1.2.4", "exited", "1.2.4", false, RReverted, "[copy 1.2.3 restore 1.2.3 forget]"},
		"the old version is up":       {"1.2.3", "running", "1.2.3", true, RReverted, "[copy 1.2.3 forget]"},
		"the new version went on":     {"1.2.4", "running", "1.2.4", false, RRevertFailed, "[copy 1.2.3]"},
		"someone put another version": {"1.2.5", "running", "1.2.5", false, RRevertFailed, "[copy 1.2.3]"},
	} {
		t.Run(name, func(t *testing.T) {
			m, h := backupSetup(t)
			at := time.Now().Add(-time.Hour)
			run := interrupted(t, m, h, Version{Tag: "1.2.3"}, Version{Tag: "1.2.4"}, RVerifying, "ok", at)
			run.DataBack = c.dataBack
			run.Steps = append(run.Steps, Step{Name: "revert", Status: "running", At: &at})
			m.saveRun(context.Background(), run)
			h.mu.Lock()
			ref, _ := upd.ParseImageRef("acme/app:" + c.image)
			h.setImage("app", ref)
			h.targets["1:app"].State = c.state
			h.data = c.data
			h.mu.Unlock()
			m.enqueue(run.ID)
			got := waitRun(t, m, run.ID)
			waitIdle(t, m)
			h.mu.Lock()
			defer h.mu.Unlock()
			if got.State != c.want || fmt.Sprint(h.snapLog) != c.log || (got.Snapshot == nil) != (c.want == RReverted) {
				t.Fatalf("copies %v: %+v", h.snapLog, got)
			}
			if c.want == RReverted && (h.data != "1.2.3" || !strings.Contains(*got.Diagnosis, "its data as they were")) {
				t.Errorf("data %s: %s", h.data, *got.Diagnosis)
			}
			if c.want == RRevertFailed && (len(h.ups) != 0 || !strings.Contains(*got.Diagnosis, "(run-1) stays on the machine")) {
				t.Errorf("ups %v: %s", h.ups, *got.Diagnosis)
			}
		})
	}
}

// Farranest stops (a normal SIGTERM) in the middle of an order: it decides
// nothing and says nothing; the next start does.
func TestStoppingDecidesNothing(t *testing.T) {
	for name, c := range map[string]struct {
		op         string
		err        error
		want, logs string
	}{
		"during the copy":       {"copy", fleet.Unanswered(context.Canceled), RFailed, "[copy 1.2.3 forget]"},
		"during docker compose": {"up", fleet.Unanswered(context.Canceled), RReverted, "[copy 1.2.3 restore 1.2.3 forget]"},
		"waiting for the app":   {"up", nil, RReverted, "[copy 1.2.3 restore 1.2.3 forget]"},
	} {
		t.Run(name, func(t *testing.T) {
			m, h := backupSetup(t)
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			m.mu.Lock()
			base := m.base
			m.base = ctx
			m.mu.Unlock()
			h.mu.Lock()
			h.hook = func(op string) error {
				if op != c.op {
					return nil
				}
				stop()
				return c.err
			}
			h.mu.Unlock()
			m.Check(base)
			run, err := m.Apply(base, "1:app", "1.2.4", Actor{Name: "alex", Kind: "user"}, true)
			if err != nil {
				t.Fatal(err)
			}
			waitIdle(t, m)
			parked, _ := m.Run(base, run.ID)
			h.mu.Lock()
			failed := 0
			for _, n := range h.notified {
				if n.Kind == "update.failed" {
					failed++
				}
			}
			if finished(parked.State) || fmt.Sprint(h.snaps) != "map[run-1:1.2.3]" || failed != 0 {
				t.Errorf("decided while stopping: copies %v, notices %+v: %+v", h.snaps, h.notified, parked)
			}
			h.hook = nil
			h.mu.Unlock()

			m.mu.Lock()
			m.base = base
			m.mu.Unlock()
			m.enqueue(run.ID)
			got := waitRun(t, m, run.ID)
			h.mu.Lock()
			defer h.mu.Unlock()
			if got.State != c.want || fmt.Sprint(h.snapLog) != c.logs || h.data != "1.2.3" {
				t.Errorf("data %s, copies %v: %+v", h.data, h.snapLog, got)
			}
		})
	}
}

// The answer to docker compose is lost: the container list tells whether the
// new version ran, and without a new list the copy stays for a person.
func TestLostAnswerOfDockerCompose(t *testing.T) {
	for name, c := range map[string]struct {
		listed    bool
		want, log string
	}{
		"a new list":  {true, RReverted, "[copy 1.2.3 restore 1.2.3 forget]"},
		"no new list": {false, RRevertFailed, "[copy 1.2.3]"},
	} {
		t.Run(name, func(t *testing.T) {
			m, h := backupSetup(t)
			m.ListedAt = func(int64) time.Time {
				if c.listed {
					return time.Now()
				}
				return time.Time{}
			}
			h.hook = func(op string) error {
				if op == "up" && len(h.ups) == 1 {
					return fleet.Unanswered(fleet.ErrNotConnected)
				}
				return nil
			}
			run := apply(t, m, "1.2.4")
			h.mu.Lock()
			defer h.mu.Unlock()
			if run.State != c.want || fmt.Sprint(h.snapLog) != c.log || (run.Snapshot == nil) != c.listed {
				t.Fatalf("copies %v: %+v", h.snapLog, run)
			}
		})
	}
}

// After a restart no container list arrives: the saved one says that the old
// version runs, but the new one may have migrated the data.
func TestResumeWithoutANewListTouchesNothing(t *testing.T) {
	for _, state := range []string{RApplying, RVerifying} {
		t.Run(state, func(t *testing.T) {
			m, h := backupSetup(t)
			m.ListedAt = func(int64) time.Time { return time.Time{} }
			run := interrupted(t, m, h, Version{Tag: "1.2.3"}, Version{Tag: "1.2.4"}, state, "running", time.Now())
			m.enqueue(run.ID)
			got := waitRun(t, m, run.ID)
			waitIdle(t, m)
			h.mu.Lock()
			defer h.mu.Unlock()
			if got.State != RRevertFailed || got.Snapshot == nil || fmt.Sprint(h.snapLog) != "[copy 1.2.3]" || len(h.ups) != 0 || h.restores != 0 ||
				!strings.Contains(*got.Diagnosis, "not known which version ran last") || !strings.Contains(*got.Diagnosis, "(run-1) stays") {
				t.Fatalf("copies %v, ups %v: %+v", h.snapLog, h.ups, got)
			}
		})
	}
}

// An agent that answers with an error is there: no need to wait it out.
func TestAnErrorIsAnAnswer(t *testing.T) {
	m, h := backupSetup(t)
	set := m.Settings()
	set.DeployTimeoutSeconds = 60000 // a minute
	m.Settings = func() settings.Updates { return set }
	run := interrupted(t, m, h, Version{Tag: "1.2.3"}, Version{Tag: "1.2.4"}, RApplying, "running", time.Now())
	h.mu.Lock()
	h.readErr = &fleet.RemoteError{Msg: "open /opt/appdata/app/compose.yaml: permission denied"}
	h.mu.Unlock()
	m.enqueue(run.ID)
	if got := waitRun(t, m, run.ID); got.State != RReverted {
		t.Fatalf("%+v", got)
	}
}

// Someone went back by hand, outside Farranest: the next update does not start
// from the version the copy was made for.
func TestBackupKeepsTheCopyOfAnUpdateUndoneByHand(t *testing.T) {
	m, h := backupSetup(t)
	apply(t, m, "1.2.4")
	h.mu.Lock()
	ref, _ := upd.ParseImageRef("acme/app:1.2.3")
	h.setImage("app", ref)
	h.files[hostCompose] = testCompose
	h.mu.Unlock()
	if run := apply(t, m, "1.3.0"); run.State != RSucceeded {
		t.Fatalf("%+v", run)
	}
	if got := snapsOf(h); !strings.Contains(got, "run-1:1.2.3") {
		t.Errorf("copies %s", got)
	}
}

// Someone went back by hand while the agent was looking at the update a day
// later: its «ok» is not about the version that runs now.
func TestReviewDayKeepsTheCopyOfAnUndoneUpdate(t *testing.T) {
	m, h := backupSetup(t)
	a := &fakeAgent{answers: map[string]string{
		"before": `{"verdict":"proceed","text":"Nothing odd.","checks":[]}`,
		"after":  `{"verdict":"ok","text":"Fine."}`,
		"24h":    `{"verdict":"ok","text":"Fine."}`,
	}}
	m.Agents = perfiles.Func(func(ctx context.Context, system, user string) (string, error) {
		if strings.HasPrefix(user, "Phase: 24h") {
			h.mu.Lock()
			ref, _ := upd.ParseImageRef("acme/app:1.2.3")
			h.setImage("app", ref)
			h.mu.Unlock()
		}
		return a.ask(ctx, system, user)
	})
	run := apply(t, m, "1.2.4")
	later := time.Now().Add(100 * time.Second)
	m.Now = func() time.Time { return later }
	m.reviewDay(context.Background())
	got, _ := m.Run(context.Background(), run.ID)
	if a.n("24h") != 1 || got.Snapshot == nil || snapsOf(h) != "map[run-1:1.2.3]" {
		t.Errorf("copies %s: %+v", snapsOf(h), got)
	}
}

// A fix of the version that already runs changes no image: a restart while it
// is verified goes on verifying.
func TestResumeVerifyingAFixGoesOn(t *testing.T) {
	for _, to := range []string{"sha256:new", "sha256:moved", ""} {
		t.Run(to, func(t *testing.T) {
			m, h := backupSetup(t)
			run := interrupted(t, m, h, Version{Tag: "1.2.4", Digest: "sha256:new"}, Version{Tag: "1.2.4", Digest: to}, RVerifying, "ok", time.Now())
			run.FixID, run.Snapshot = 1, nil
			m.saveRun(context.Background(), run)
			h.mu.Lock()
			ref, _ := upd.ParseImageRef("acme/app:1.2.4")
			h.setImage("app", ref)
			h.targets["1:app"].Digests = []string{"docker.io/acme/app@sha256:new"}
			h.mu.Unlock()
			m.enqueue(run.ID)
			if got := waitRun(t, m, run.ID); got.State != RSucceeded {
				t.Fatalf("%+v", got)
			}
		})
	}
}

// Farranest stops while the agent looks at the app: the update does not end
// well without that look.
func TestStoppingDuringTheLookAfterAsksAgain(t *testing.T) {
	m, _ := backupSetup(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	m.mu.Lock()
	base := m.base
	m.base = ctx
	m.mu.Unlock()
	a := &fakeAgent{answers: map[string]string{
		"before": `{"verdict":"proceed","text":"Nothing odd.","checks":[]}`,
		"after":  `{"verdict":"ok","text":"Fine."}`,
	}}
	m.Agents = perfiles.Func(func(c context.Context, system, user string) (string, error) {
		if strings.HasPrefix(user, "Phase: after") && ctx.Err() == nil {
			stop()
			return "", context.Canceled
		}
		return a.ask(c, system, user)
	})
	m.Check(base)
	run, err := m.Apply(base, "1:app", "1.2.4", Actor{Name: "alex", Kind: "user"}, true)
	if err != nil {
		t.Fatal(err)
	}
	waitIdle(t, m)
	if parked, _ := m.Run(base, run.ID); finished(parked.State) {
		t.Fatalf("ended while stopping: %+v", parked)
	}
	m.mu.Lock()
	m.base = base
	m.mu.Unlock()
	m.enqueue(run.ID)
	got := waitRun(t, m, run.ID)
	if got.State != RSucceeded || stepOf(got, stepReviewAfter).Status != "ok" || a.n("after") != 1 {
		t.Fatalf("%+v", got)
	}
}

// The list saved before a restart may be from the moment docker compose had
// removed the old container and not made the new one yet.
func TestResumeWithTheContainerMissingFromTheList(t *testing.T) {
	for name, c := range map[string]struct {
		comes     bool
		deploy    string
		want, log string
	}{
		"it comes back with the new version": {true, "running", RReverted, "[copy 1.2.3 restore 1.2.3 forget]"},
		"it never comes back":                {false, "running", RRevertFailed, "[copy 1.2.3]"},
		"it is gone and nothing had changed": {false, "pending", RFailed, "[copy 1.2.3 forget]"},
	} {
		t.Run(name, func(t *testing.T) {
			m, h := backupSetup(t)
			run := interrupted(t, m, h, Version{Tag: "1.2.3"}, Version{Tag: "1.2.4"}, RApplying, c.deploy, time.Now())
			listed := time.Time{}
			m.ListedAt = func(int64) time.Time {
				h.mu.Lock()
				defer h.mu.Unlock()
				return listed
			}
			h.mu.Lock()
			app := h.targets["1:app"]
			delete(h.targets, "1:app")
			h.data = "1.2.4"
			h.mu.Unlock()
			m.enqueue(run.ID)
			time.Sleep(15 * time.Millisecond)
			h.mu.Lock()
			if c.comes {
				h.targets["1:app"] = app
				ref, _ := upd.ParseImageRef("acme/app:1.2.4")
				h.setImage("app", ref)
			}
			listed = time.Now()
			h.mu.Unlock()
			got := waitRun(t, m, run.ID)
			waitIdle(t, m)
			h.mu.Lock()
			defer h.mu.Unlock()
			failed := 0
			for _, n := range h.notified {
				if n.Kind == "update.failed" {
					failed++
				}
			}
			if got.State != c.want || fmt.Sprint(h.snapLog) != c.log || failed != 1 {
				t.Fatalf("copies %v, notices %d: %+v", h.snapLog, failed, got)
			}
		})
	}
}
