package updates

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/settings"
)

// fakeGate answers every Decide with mode and records the calls.
type fakeGate struct {
	mu      sync.Mutex
	mode    pilotgate.Mode
	decided []pilotgate.Request
	done    map[int64]error
}

func (g *fakeGate) Decide(_ context.Context, r pilotgate.Request) pilotgate.Decision {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.decided = append(g.decided, r)
	d := pilotgate.Decision{Mode: g.mode}
	if g.mode != pilotgate.Never {
		d.ID = 100 + int64(len(g.decided))
	}
	return d
}

func (g *fakeGate) Done(_ context.Context, id int64, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.done == nil {
		g.done = map[int64]error{}
	}
	g.done[id] = err
}

func (g *fakeGate) decisions() []pilotgate.Request {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]pilotgate.Request(nil), g.decided...)
}

// waitDone waits for the pilot to be told how action id ended: Done runs
// after the run is saved as finished.
func (g *fakeGate) waitDone(t *testing.T, id int64) error {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		g.mu.Lock()
		err, ok := g.done[id]
		g.mu.Unlock()
		if ok {
			return err
		}
		time.Sleep(3 * time.Millisecond)
	}
	t.Fatalf("Done(%d) never called", id)
	return nil
}

func (g *fakeGate) doneCalls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.done)
}

func setupGated(t *testing.T, w *world, mode pilotgate.Mode) (*Manager, *fakeGate) {
	t.Helper()
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	g := &fakeGate{mode: mode}
	m.Gate = g
	m.Check(context.Background())
	got := g.decisions()
	if len(got) != 1 || got[0].Action != pilotgate.UpdatesPatch || got[0].Target != "update:1:app" || len(got[0].Params) == 0 {
		t.Fatalf("the patch must be asked to the pilot once: %+v", got)
	}
	return m, g
}

func waitIdle(t *testing.T, m *Manager) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !m.Idle() {
		if time.Now().After(deadline) {
			t.Fatal("queue never idle")
		}
		time.Sleep(3 * time.Millisecond)
	}
}

func TestPilotAutoRunsPatchAndReportsSuccess(t *testing.T) {
	m, g := setupGated(t, newWorld(), pilotgate.Auto)
	run := waitRun(t, m, mustRuns(t, m)[0].ID)
	if run.State != RSucceeded || run.Actor != "piloto" || run.PilotID != 101 || run.To.Tag != "1.2.4" { // spanish:ok actor name stored by the pilot
		t.Fatalf("%+v", run)
	}
	if err := g.waitDone(t, 101); err != nil {
		t.Fatalf("a verified update must report Done(nil), got %v", err)
	}
	if n := g.doneCalls(); n != 1 {
		t.Fatalf("Done called %d times", n)
	}
}

func TestPilotAutoReportsRevertedRun(t *testing.T) {
	w := newWorld()
	w.unhealthy = true
	m, g := setupGated(t, w, pilotgate.Auto)
	run := waitRun(t, m, mustRuns(t, m)[0].ID)
	if run.State != RReverted || run.PilotID != 101 {
		t.Fatalf("%+v", run)
	}
	if err := g.waitDone(t, 101); err == nil {
		t.Fatal("a reverted update must report Done with an error")
	}
}

func TestPilotAskOrNeverStartsNothing(t *testing.T) {
	for _, mode := range []pilotgate.Mode{pilotgate.Ask, pilotgate.Never} {
		t.Run(string(mode), func(t *testing.T) {
			w := newWorld()
			m, g := setupGated(t, w, mode)
			waitIdle(t, m)
			if runs, _ := m.Runs(context.Background(), "", 10); len(runs) != 0 {
				t.Fatalf("no run may start: %+v", runs)
			}
			it, _, _ := m.Item(context.Background(), "1:app")
			if it.State != StScheduled || w.changeCalls != 0 {
				t.Fatalf("item %s, %d changes", it.State, w.changeCalls)
			}
			if g.doneCalls() != 0 {
				t.Fatal("Done must not be called")
			}
		})
	}
}

func TestPersonOrKeyApplyBypassesPilot(t *testing.T) {
	ctx := context.Background()
	for _, actor := range []Actor{{Name: "sam", Kind: "user"}, {Name: "key:hermes", Kind: "apikey"}} {
		t.Run(actor.Kind, func(t *testing.T) {
			m, g := setupGated(t, newWorld(), pilotgate.Never)
			r, err := m.Apply(ctx, "1:app", "", actor, actor.Kind == "user")
			if err != nil {
				t.Fatal(err)
			}
			r = waitRun(t, m, r.ID)
			waitIdle(t, m)
			if r.State != RSucceeded || r.PilotID != 0 || r.Actor != actor.Name {
				t.Fatalf("%+v", r)
			}
			if n := len(g.decisions()); n != 1 {
				t.Fatalf("Decide called %d times; only the automatic check may ask", n)
			}
			if g.doneCalls() != 0 {
				t.Fatal("Done must not be called for an update a person or key asked for")
			}
		})
	}
}

// An update Farranest can't start must not spend a pilot action on every 5-minute
// pass of the window: one whose compose couldn't be read isn't scheduled,
// and one that start refuses waits for the next check.
func TestRefusedUpdatesDontLoopThePilot(t *testing.T) {
	ctx := context.Background()
	m, h := setupHost(t, composeTarget("app", "acme/app:1.2.3"))
	h.offline = true
	g := &fakeGate{mode: pilotgate.Auto}
	m.Gate = g
	m.Check(ctx)
	targets, _ := h.Targets(ctx)
	for i := 0; i < 5; i++ {
		m.autoApply(ctx, targets)
	}
	if n := len(g.decisions()); n != 0 {
		t.Fatalf("compose unreadable: %d pilot actions", n)
	}
	if it, _, _ := m.Item(ctx, "1:app"); it.State != StAvailable || it.Error == nil {
		t.Fatalf("%+v", it)
	}

	// Not on Farranest's host: start refuses it in place.
	w := newWorld()
	w.digests["acme/web:latest"] = "sha256:new"
	w.add(Target{ID: "1:web", Name: "web", Image: "acme/web:latest", Digests: []string{"docker.io/acme/web@sha256:old"}})
	m2, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	g2 := &fakeGate{mode: pilotgate.Auto}
	m2.Gate = g2
	var mu sync.Mutex
	told := false // the page must learn it is no longer «Programada»
	m2.Publish = func(ev string, data any) {
		if d, ok := data.(map[string]any); ok && ev == "update" && d["containerId"] == "1:web" {
			mu.Lock()
			told = true
			mu.Unlock()
		}
	}
	m2.Check(ctx)
	targets, _ = w.Targets(ctx)
	for i := 0; i < 5; i++ {
		m2.autoApply(ctx, targets)
	}
	if n := len(g2.decisions()); n != 1 {
		t.Fatalf("refused by start: %d pilot actions, want 1", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if !told {
		t.Fatal("taking it out of the automatic ones published no update event")
	}
}

// A run that ended because the tag moved didn't fail: the pilot is told so,
// and its journal doesn't say "failed".
func TestSupersededRunIsNotAPilotFailure(t *testing.T) {
	ctx := context.Background()
	web := composeTarget("web", "acme/web:latest")
	web.Digests = []string{"docker.io/acme/web@sha256:old"}
	m, h := setupHost(t, web)
	g := &fakeGate{mode: pilotgate.Auto}
	m.Gate = g
	open := m.Settings
	m.Settings = func() settings.Updates { // the check schedules it without starting it
		s := open()
		s.Windows = []settings.UpdateWindow{{From: "00:00", To: "00:00"}}
		return s
	}
	m.Check(ctx)
	m.Settings = open
	h.mu.Lock()
	h.digests["acme/web:latest"] = "sha256:rebuilt"
	h.mu.Unlock()
	targets, _ := h.Targets(ctx)
	m.autoApply(ctx, targets)
	ds := g.decisions()
	if len(ds) != 1 {
		t.Fatalf("%d pilot actions", len(ds))
	}
	if err := g.waitDone(t, 101); !errors.Is(err, pilotgate.ErrSkipped) {
		t.Fatalf("superseded not reported as skipped: %v", err)
	}
	if rs := runsOf(t, m, 1); !rs[0].Superseded {
		t.Fatalf("%+v", rs[0])
	}
}
