package uptime

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/store"
)

type sentNotices struct {
	mu  sync.Mutex
	all []notify.Notification
}

func (s *sentNotices) Send(n notify.Notification) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.all = append(s.all, n)
}

func (s *sentNotices) about(id int64) []notify.Notification {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []notify.Notification
	for _, n := range s.all {
		if n.MonitorID == id {
			out = append(out, n)
		}
	}
	return out
}

// testEngine is an engine whose own check loops never run (its context is
// already cancelled): the test drives every check with tick. The probe always
// fails and counts the checks the test asked for.
type testEngine struct {
	*Engine
	sent   *sentNotices
	mu     sync.Mutex
	probes map[int64]int
}

func newTestEngine(t testing.TB) *testEngine {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	te := &testEngine{sent: &sentNotices{}, probes: map[int64]int{}}
	te.Engine = &Engine{DB: st.DB, Hub: events.NewHub(), Notifier: te.sent, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		PublicURL: func() string { return "" },
		Probe: func(ctx context.Context, cfg Config) Observation {
			if ctx.Err() == nil {
				te.mu.Lock()
				te.probes[cfg.ID]++
				te.mu.Unlock()
			}
			return Observation{At: time.Now(), Outcome: OutcomeFail, Message: "connection refused"}
		}}
	ctx, cancel := context.WithCancel(context.Background())
	if err := te.Start(ctx); err != nil {
		t.Fatal(err)
	}
	// No monitors yet: every loop started from now on exits at once.
	cancel()
	return te
}

func (te *testEngine) create(t testing.TB, name string, parents ...int64) int64 {
	t.Helper()
	v, err := te.Create(context.Background(), Config{Name: name, Type: "tcp", Target: name + ".invalid:80", Retries: 2, Notify: true, ParentIDs: parents})
	if err != nil {
		t.Fatal(err)
	}
	return v.ID
}

func (te *testEngine) probed(id int64) int {
	te.mu.Lock()
	defer te.mu.Unlock()
	return te.probes[id]
}

func (te *testEngine) running(id int64) bool {
	te.Engine.mu.Lock()
	defer te.Engine.mu.Unlock()
	return te.mons[id] != nil && te.mons[id].cancel != nil
}

func (te *testEngine) count(t *testing.T, q string, id int64) int {
	t.Helper()
	var n int
	if err := te.DB.QueryRow(q, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestArchivedMonitorIsNotCheckedAndNeverAlerts(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	gone := te.create(t, "gone")
	live := te.create(t, "live")
	if !te.running(gone) {
		t.Fatal("a new monitor must have its check loop")
	}
	if _, err := te.SetArchived(ctx, gone, true); err != nil {
		t.Fatal(err)
	}
	if te.running(gone) {
		t.Fatal("archiving must stop the check loop")
	}

	for i := 0; i < 5; i++ {
		if next := te.tick(ctx, gone); next != 0 {
			t.Fatalf("an archived monitor's tick must stop the loop, got next=%s", next)
		}
		te.tick(ctx, live)
	}
	if hb, next := te.Apply(gone, Observation{At: time.Now(), Outcome: OutcomeFail, Message: "late result"}); hb.T != 0 || next != 0 {
		t.Fatalf("a result arriving after archiving must be dropped: %+v %s", hb, next)
	}
	if _, err := te.CheckNow(ctx, gone); err == nil || err.Error() != "archived" {
		t.Fatalf("check now on an archived monitor: %v", err)
	}

	if n := te.probed(gone); n != 0 {
		t.Errorf("archived monitor probed %d times", n)
	}
	if n := te.count(t, `SELECT count(*) FROM heartbeats WHERE monitor_id=?`, gone); n != 0 {
		t.Errorf("archived monitor has %d heartbeats", n)
	}
	if n := te.count(t, `SELECT count(*) FROM incidents WHERE monitor_id=?`, gone); n != 0 {
		t.Errorf("archived monitor opened %d incidents", n)
	}
	if got := te.sent.about(gone); len(got) != 0 {
		t.Errorf("archived monitor notified: %+v", got)
	}
	// The control monitor, same failures, does go down and alert.
	if te.probed(live) != 5 || te.count(t, `SELECT count(*) FROM incidents WHERE monitor_id=? AND ended_at IS NULL`, live) != 1 || len(te.sent.about(live)) == 0 {
		t.Fatalf("control: probed %d, notices %+v", te.probed(live), te.sent.about(live))
	}
	if s := te.Summary(ctx); s.Total != 1 || s.Down != 1 || s.IncidentsOpen != 1 {
		t.Errorf("summary must leave the archived monitor out: %+v", s)
	}

	// Archiving a monitor that is down closes its incident without a notice.
	before := len(te.sent.about(live))
	if _, err := te.SetArchived(ctx, live, true); err != nil {
		t.Fatal(err)
	}
	if n := te.count(t, `SELECT count(*) FROM incidents WHERE monitor_id=? AND ended_at IS NULL`, live); n != 0 {
		t.Errorf("archiving left %d incidents open", n)
	}
	if got := te.sent.about(live); len(got) != before {
		t.Errorf("archiving sent a notice: %+v", got[before:])
	}
	if s := te.Summary(ctx); s.Total != 0 || s.IncidentsOpen != 0 {
		t.Errorf("summary after archiving both: %+v", s)
	}

	// Unarchived, it is checked again.
	if _, err := te.SetArchived(ctx, gone, false); err != nil {
		t.Fatal(err)
	}
	if v, _ := te.View(gone); v.ArchivedAt != nil || !te.running(gone) {
		t.Fatalf("unarchive: %+v running=%v", v.ArchivedAt, te.running(gone))
	}
	if next := te.tick(ctx, gone); next <= 0 || te.probed(gone) != 1 {
		t.Fatalf("unarchived monitor not checked: next=%s probed=%d", next, te.probed(gone))
	}
}

func TestArchivedChildIsLeftOutOfDependencyAlert(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	parent := te.create(t, "router")
	kept := te.create(t, "nas", parent)
	gone := te.create(t, "oldapp", parent)
	fail := func(id int64) { te.Apply(id, Observation{At: time.Now(), Outcome: OutcomeFail, Message: "refused"}) }
	for i := 0; i < 3; i++ {
		fail(parent)
	}
	for i := 0; i < 3; i++ {
		fail(kept)
		fail(gone)
	}
	if v, _ := te.View(gone); v.SuppressedBy == nil || *v.SuppressedBy != parent {
		t.Fatalf("child must be down under its parent: %+v", v)
	}
	if _, err := te.SetArchived(ctx, gone, true); err != nil {
		t.Fatal(err)
	}
	te.Apply(parent, Observation{At: time.Now(), Outcome: OutcomeOK, Message: "200"})
	fail(kept)
	te.announceReleased(time.Now().Add(releaseWait))
	var dep *notify.Notification
	for _, n := range te.sent.about(parent) {
		if n.Kind == "dependency" {
			dep = &n
		}
	}
	if dep == nil {
		t.Fatalf("the child still down must be reported: %+v", te.sent.about(parent))
	}
	if !strings.Contains(dep.Message, "nas") || strings.Contains(dep.Message, "oldapp") {
		t.Errorf("dependency notice must name nas and not the archived oldapp: %q", dep.Message)
	}
}

// Moving a down monitor to another target (by hand or FixDockerChecks)
// starts it afresh: its incident must close, not stay open forever.
func TestTargetChangeClosesTheOpenIncident(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	id := te.create(t, "app")
	for i := 0; i < 2; i++ {
		te.tick(ctx, id)
	}
	const open = `SELECT count(*) FROM incidents WHERE monitor_id=? AND ended_at IS NULL`
	if te.count(t, open, id) != 1 {
		t.Fatal("setup: the monitor must be down with an open incident")
	}
	cfg, _, _ := te.Snapshot(id)
	cfg.Target = "app.invalid:8080"
	if _, err := te.Update(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if n := te.count(t, open, id); n != 0 {
		t.Fatalf("%d incidents left open after the target changed", n)
	}
	for i := 0; i < 2; i++ {
		te.tick(ctx, id)
	}
	if n := te.count(t, open, id); n != 1 {
		t.Fatalf("still failing on the new target: %d open incidents, want 1", n)
	}
}

// An archived monitor that was down comes back with no outage in its state:
// still failing is a new outage (with its incident and alert), not silence.
func TestUnarchivedDownMonitorAlertsAgain(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	id := te.create(t, "app")
	for i := 0; i < 2; i++ {
		te.tick(ctx, id)
	}
	if _, err := te.SetArchived(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if _, err := te.SetArchived(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	before := len(te.sent.about(id))
	for i := 0; i < 2; i++ {
		te.tick(ctx, id)
	}
	if n := te.count(t, `SELECT count(*) FROM incidents WHERE monitor_id=? AND ended_at IS NULL`, id); n != 1 {
		t.Fatalf("still down after unarchiving: %d open incidents, want 1", n)
	}
	if len(te.sent.about(id)) == before {
		t.Fatal("still down after unarchiving: no alert")
	}
}

// A deletion the database refuses, in the monitor or in what its owner
// writes with it, changes nothing: the monitor stays, in memory and there.
func TestFailedDeleteKeepsTheMonitor(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	id := te.create(t, "web")
	live := func() bool {
		return te.running(id) && te.count(t, `SELECT count(*) FROM monitors WHERE id=? AND deleted_at IS NULL`, id) == 1
	}
	fails := errors.New("disk full")
	if err := te.DeleteWith(ctx, id, func(*sql.Tx) error { return fails }); !errors.Is(err, fails) || !live() {
		t.Fatalf("the owner's write failed: err %v, live %v", err, live())
	}
	te.DB.Exec(`CREATE TRIGGER fail BEFORE UPDATE OF deleted_at ON monitors BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	if err := te.Delete(ctx, id); err == nil || !live() {
		t.Fatalf("the monitor's write failed: err %v, live %v", err, live())
	}
	te.DB.Exec(`DROP TRIGGER fail`)
	if err := te.Delete(ctx, id); err != nil || live() {
		t.Fatalf("err %v, live %v", err, live())
	}
}

// The open incident is closed with the monitor or the monitor stays: deleted
// without it, the incident would stay open with nobody left to close it.
func TestDeleteThatCannotCloseTheIncidentKeepsTheMonitor(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	id := te.downWithIncident(t, "web")
	open := func() int {
		return te.count(t, openIncidents, id)
	}
	live := func() bool {
		return te.running(id) && te.count(t, `SELECT count(*) FROM monitors WHERE id=? AND deleted_at IS NULL`, id) == 1
	}
	te.DB.Exec(`CREATE TRIGGER fail BEFORE UPDATE OF ended_at ON incidents BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	if err := te.Delete(ctx, id); err == nil || !live() || open() != 1 {
		t.Fatalf("the incident's write failed: err %v, live %v, open incidents %d", err, live(), open())
	}
	te.DB.Exec(`DROP TRIGGER fail`)
	if err := te.Delete(ctx, id); err != nil || live() || open() != 0 {
		t.Fatalf("err %v, live %v, open incidents %d", err, live(), open())
	}
	// The owner's write fails after it: the incident is open again too.
	id = te.downWithIncident(t, "mail")
	if err := te.DeleteWith(ctx, id, func(*sql.Tx) error { return errors.New("disk full") }); err == nil || !live() || open() != 1 {
		t.Fatalf("the owner's write failed: err %v, live %v, open incidents %d", err, live(), open())
	}
}
