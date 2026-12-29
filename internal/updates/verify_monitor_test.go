package updates

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/upd"
)

// monitored starts an update of a container whose monitor says what status
// answers.
func monitored(t *testing.T, w *world, status func() string) (*Manager, *fakeDoer, int64) {
	t.Helper()
	target, mon := gitTarget("1:app", "acme/app:1.2.3"), int64(4)
	target.MonitorID = &mon
	w.add(target)
	m, d := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	m.MonitorStatus = func(id int64) (string, bool) { return status(), id == mon }
	m.Check(context.Background())
	runs := mustRuns(t, m)
	if len(runs) != 1 {
		t.Fatalf("runs: %+v", runs)
	}
	return m, d, runs[0].ID
}

func (d *fakeDoer) all() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.calls)
}

const (
	closeWindow = "DELETE /api/v1/maintenance/9"
	checkApp    = "POST /api/v1/monitors/4/check"
)

func (d *fakeDoer) count(call string) (n int) {
	for _, c := range d.all() {
		if c == call {
			n++
		}
	}
	return n
}

// An app that takes a while to start is not undone, and its monitor stays
// quiet while Farranest waits for it.
func TestVerifyWaitsForASlowApp(t *testing.T) {
	w := newWorld()
	var looks, closedEarly atomic.Int32
	var d *fakeDoer
	var ready atomic.Bool
	m, doer, id := monitored(t, w, func() string {
		if ready.Load() && looks.Load() == 0 && slices.Contains(d.all(), closeWindow) {
			closedEarly.Add(1)
		}
		// Down until Farranest asks for a new check at the end.
		if ready.Load() && d.count(checkApp) > 1 {
			looks.Add(1)
			return "up"
		}
		return "down"
	})
	d = doer
	ready.Store(true)
	run := waitRun(t, m, id)
	if run.State != RSucceeded || w.reverts != 0 {
		t.Fatalf("%s, reverts %d: %v", run.State, w.reverts, run.Diagnosis)
	}
	if closedEarly.Load() != 0 {
		t.Error("the monitor could alert before the verification ended")
	}
	if !slices.Contains(d.all(), closeWindow) {
		t.Errorf("the window stays open: %v", d.all())
	}
}

func TestVerifyUndoesWhenTheMonitorStaysDown(t *testing.T) {
	w := newWorld()
	m, d, id := monitored(t, w, func() string { return "down" })
	run := waitRun(t, m, id)
	if run.State != RReverted || run.Diagnosis == nil || !strings.Contains(*run.Diagnosis, "Its monitor is down") {
		t.Fatalf("%s: %v", run.State, run.Diagnosis)
	}
	var watched time.Duration
	for _, s := range run.Steps {
		if s.Name == "deploy" && s.At != nil {
			watched -= time.Duration(s.At.UnixNano())
		}
		if s.Name == "verify" && s.At != nil {
			watched += time.Duration(s.At.UnixNano())
		}
	}
	if watched < 60*time.Millisecond {
		t.Errorf("undone after %s, before the window ended", watched)
	}
	for !m.Idle() {
		time.Sleep(time.Millisecond)
	}
	if !slices.Contains(d.all(), closeWindow) {
		t.Errorf("the notice is held after the verification: %v", d.all())
	}
}

// A monitor that looks once an hour still says what it saw before the update.
func TestVerifyChecksAMonitorWithALongInterval(t *testing.T) {
	w := newWorld()
	var d *fakeDoer
	var ready atomic.Bool
	m, doer, id := monitored(t, w, func() string {
		if ready.Load() && d.count(checkApp) > 0 {
			return "down"
		}
		return "up"
	})
	d = doer
	ready.Store(true)
	if run := waitRun(t, m, id); run.State != RReverted {
		t.Fatalf("%s: the broken version stays", run.State)
	}
}

// What doesn't come back by waiting is undone at once.
func TestVerifyUndoesAnUnhealthyContainerAtOnce(t *testing.T) {
	w := newWorld()
	w.unhealthy = true
	target := gitTarget("1:app", "acme/app:1.2.3")
	w.add(target)
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays, s.VerifySeconds = 0, 3_600_000 })
	m.Check(context.Background())
	if run := waitRun(t, m, mustRuns(t, m)[0].ID); run.State != RReverted {
		t.Fatal(run.State)
	}
}

// A run that Farranest resumes opens a window of its own, for the one from
// before the restart may be about to end, and closes that one.
func TestResumedVerifyKeepsQuiet(t *testing.T) {
	w := newWorld()
	target, mon := gitTarget("1:app", "acme/app:1.2.4"), int64(4)
	target.MonitorID = &mon
	w.add(target)
	m, d := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	ctx := context.Background()
	m.Check(ctx)
	run := Run{ContainerID: "1:app", Name: "app", From: Version{Tag: "1.2.3"}, To: Version{Tag: "1.2.4"}, Mode: "commit", State: RVerifying,
		StartedAt: time.Now(), Maintenance: 5, Change: &upd.Change{CommitSHA: "abc"}, Steps: []Step{{Name: "maintenance"}, {Name: "verify"}, {Name: "notify"}}}
	if err := m.saveRun(ctx, &run); err != nil {
		t.Fatal(err)
	}
	m.resumeRuns(ctx)
	if r := waitRun(t, m, run.ID); r.State != RSucceeded {
		t.Fatal(r.State, r.Diagnosis)
	}
	for !m.Idle() {
		time.Sleep(time.Millisecond)
	}
	want := []string{"POST /api/v1/maintenance", "DELETE /api/v1/maintenance/5", checkApp, closeWindow}
	if got := d.all(); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// windows is a Doer that knows which maintenance windows are open.
type windows struct {
	fakeDoer
	next int64
	open map[string]time.Time // path to end
	gap  bool                 // at some point none was left
}

func (d *windows) Do(ctx context.Context, c caller.Caller, method, path string, body any, h map[string]string) (int, json.RawMessage, error) {
	d.fakeDoer.Do(ctx, c, method, path, body, h)
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case method == "POST" && path == "/api/v1/maintenance":
		d.next++
		d.open[fmt.Sprintf("%s/%d", path, d.next)] = body.(map[string]any)["endsAt"].(time.Time)
		return 201, json.RawMessage(fmt.Sprintf(`{"id":%d}`, d.next)), nil
	case method == "DELETE":
		delete(d.open, path)
		d.gap = d.gap || len(d.open) == 0
	}
	return 204, nil, nil
}

// left is how long the monitor stays quiet from now.
func (d *windows) left() (left time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, end := range d.open {
		left = max(left, time.Until(end))
	}
	return left
}

// revertSpy looks at the windows when the way back begins.
type revertSpy struct {
	upd.GitOps
	look func()
}

func (g revertSpy) Revert(ctx context.Context, ch upd.Change, msg string) (upd.Change, error) {
	g.look()
	return g.GitOps.Revert(ctx, ch, msg)
}

// Undoing an update is told once: its monitor stays quiet until the previous
// version has had time to start, and not for longer.
func TestMonitorIsQuietWhileAnUpdateIsUndone(t *testing.T) {
	for _, why := range []string{"monitor", "logs"} {
		t.Run(why, func(t *testing.T) {
			w := newWorld()
			target, mon := gitTarget("1:app", "acme/app:1.2.4"), int64(4)
			target.MonitorID = &mon
			w.add(target)
			// An hour to deploy: more than what is left of the verification's window.
			m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays, s.DeployTimeoutSeconds = 0, 3_600_000 })
			d := &windows{open: map[string]time.Time{}}
			var atRevert, atNotice time.Duration
			m.Doer = d
			m.GitOps = func() upd.GitOps { return revertSpy{w, func() { atRevert = d.left() }} }
			m.Notify = func(notify.Notification) { atNotice = d.left() }
			m.MonitorStatus = func(int64) (string, bool) { return map[bool]string{true: "down", false: "up"}[why == "monitor"], true }
			ctx := context.Background()
			m.Check(ctx)
			if why == "logs" {
				w.mu.Lock()
				for range 400 {
					w.logs["1:app"] = append(w.logs["1:app"], LogLine{Line: "FATAL: could not open database"})
				}
				w.mu.Unlock()
			}
			run := Run{ContainerID: "1:app", Name: "app", From: Version{Tag: "1.2.3"}, To: Version{Tag: "1.2.4"}, Mode: "commit", State: RVerifying,
				StartedAt: time.Now(), Change: &upd.Change{CommitSHA: "abc"}, Steps: []Step{{Name: "maintenance"}, {Name: "verify"}, {Name: "notify"}}}
			if err := m.saveRun(ctx, &run); err != nil {
				t.Fatal(err)
			}
			m.resumeRuns(ctx)
			if r := waitRun(t, m, run.ID); r.State != RReverted {
				t.Fatal(r.State, r.Diagnosis)
			}
			for !m.Idle() {
				time.Sleep(time.Millisecond)
			}
			if atRevert < time.Hour {
				t.Errorf("the way back may take an hour and the window has %s left", atRevert)
			}
			if atNotice <= 0 {
				t.Error("the monitor could alert before the update was undone")
			}
			if d.gap {
				t.Errorf("the monitor could alert: %v", d.all())
			}
			if left := d.left(); left > time.Minute { // the verification's 60 ms
				t.Errorf("if the previous version doesn't start, its notice waits %s", left)
			}
		})
	}
}
