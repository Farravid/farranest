package uptime

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/events"
)

const openIncidents = `SELECT count(*) FROM incidents WHERE monitor_id=? AND ended_at IS NULL`

// downWithIncident confirms a failure so the monitor has an open incident.
func (te *testEngine) downWithIncident(t *testing.T, name string) int64 {
	t.Helper()
	id := te.create(t, name)
	for i := 0; i < 2; i++ {
		te.tick(context.Background(), id)
	}
	if te.count(t, openIncidents, id) != 1 {
		t.Fatal("setup: the monitor must be down with an open incident")
	}
	return id
}

func (te *testEngine) endReason(t *testing.T, id int64) string {
	t.Helper()
	var r string
	if err := te.DB.QueryRow(`SELECT end_reason FROM incidents WHERE monitor_id=? ORDER BY id DESC LIMIT 1`, id).Scan(&r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestPausingClosesTheIncidentWithAReason(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	id := te.downWithIncident(t, "app")
	sent := len(te.sent.about(id))

	if _, err := te.SetPaused(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if te.count(t, openIncidents, id) != 0 {
		t.Fatal("a paused monitor cannot keep an open incident")
	}
	if got := te.endReason(t, id); got != reasonPaused {
		t.Fatalf("reason: %q", got)
	}
	if len(te.sent.about(id)) != sent {
		t.Fatalf("closing for a pause must not send a notice: %+v", te.sent.about(id))
	}

	// Resuming does not reopen or «recover» the old incident; a new failure is a new outage.
	if _, err := te.SetPaused(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	if te.count(t, openIncidents, id) != 0 || len(te.sent.about(id)) != sent {
		t.Fatal("resuming must not touch the old incident")
	}
	for i := 0; i < 2; i++ {
		te.tick(ctx, id)
	}
	if te.count(t, openIncidents, id) != 1 || te.count(t, `SELECT count(*) FROM incidents WHERE monitor_id=?`, id) != 2 {
		t.Fatal("still failing after resuming: a new incident")
	}
}

func TestPausingThroughUpdateClosesTheIncident(t *testing.T) {
	te := newTestEngine(t)
	id := te.downWithIncident(t, "app")
	cfg, _, _ := te.Snapshot(id)
	cfg.Paused = true
	if _, err := te.Update(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if te.count(t, openIncidents, id) != 0 || te.endReason(t, id) != reasonPaused {
		t.Fatal("pausing by editing the monitor must close its incident too")
	}
}

func TestArchivingAndDeletingCloseTheIncidentWithAReason(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	a := te.downWithIncident(t, "archived")
	d := te.downWithIncident(t, "deleted")
	if _, err := te.SetArchived(ctx, a, true); err != nil {
		t.Fatal(err)
	}
	if err := te.Delete(ctx, d); err != nil {
		t.Fatal(err)
	}
	if te.count(t, openIncidents, a) != 0 || te.endReason(t, a) != reasonArchived {
		t.Fatal("archiving must close with its reason")
	}
	if te.count(t, openIncidents, d) != 0 || te.endReason(t, d) != reasonDeleted {
		t.Fatal("deleting must close with its reason")
	}
}

func TestStartClosesIncidentsOfAlreadyPausedOrArchivedMonitors(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	paused := te.downWithIncident(t, "paused")
	archived := te.downWithIncident(t, "archived")
	deleted := te.downWithIncident(t, "deleted")
	live := te.downWithIncident(t, "live")
	// What an old version left behind: the flags set, the incidents still open.
	te.DB.Exec(`UPDATE monitors SET config=json_set(config,'$.paused',json('true')) WHERE id=?`, paused)
	te.DB.Exec(`UPDATE monitors SET config=json_set(config,'$.archivedAt','2026-12-02T00:00:00Z') WHERE id=?`, archived)
	// Deleted recently: the compaction that Start runs in the background drops
	// monitors deleted over 30 days ago, with their incidents.
	te.DB.Exec(`UPDATE monitors SET deleted_at=? WHERE id=?`, time.Now().UnixMilli(), deleted)

	e2 := &Engine{DB: te.DB, Hub: events.NewHub(), Notifier: te.sent, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		PublicURL: func() string { return "" }}
	cctx, cancel := context.WithCancel(ctx)
	if err := e2.Start(cctx); err != nil {
		t.Fatal(err)
	}
	cancel()

	for id, want := range map[int64]string{paused: reasonPaused, archived: reasonArchived, deleted: reasonDeleted} {
		if te.count(t, openIncidents, id) != 0 || te.endReason(t, id) != want {
			t.Fatalf("monitor %d: want closed with %q", id, want)
		}
	}
	if te.count(t, openIncidents, live) != 1 {
		t.Fatal("a monitor still watched keeps its incident")
	}

	// Resuming the old paused monitor must not send a recovery for the closed incident.
	sent := len(te.sent.about(paused))
	var st string
	te.DB.QueryRow(`SELECT json_extract(state,'$.status') FROM monitors WHERE id=?`, paused).Scan(&st)
	if Status(st).Bad() {
		t.Fatalf("state still %q", st)
	}
	if len(te.sent.about(paused)) != sent {
		t.Fatal("no notices at start")
	}
}

func TestMaintenanceDoesNotCloseIncidents(t *testing.T) {
	te := newTestEngine(t)
	id := te.downWithIncident(t, "app")
	now := time.Now()
	if _, err := te.OpenWindow(context.Background(), Window{Name: "mant", MonitorIDs: []int64{id}, StartsAt: now.Add(-time.Minute), EndsAt: now.Add(time.Hour), Recurrence: "none"}); err != nil {
		t.Fatal(err)
	}
	if te.count(t, openIncidents, id) != 1 {
		t.Fatal("maintenance is temporary: the incident stays open")
	}
}

// Only a window over every monitor holds alerts outside the monitors.
func TestMaintenanceAll(t *testing.T) {
	te := newTestEngine(t)
	ctx, now := context.Background(), time.Now()
	if _, err := te.OpenWindow(ctx, Window{Name: "one", MonitorIDs: []int64{7}, StartsAt: now.Add(-time.Minute), EndsAt: now.Add(time.Hour), Recurrence: "none"}); err != nil {
		t.Fatal(err)
	}
	if te.MaintenanceAll(now) {
		t.Fatal("a window over one monitor is not a window over everything")
	}
	if _, err := te.OpenWindow(ctx, Window{Name: "all", StartsAt: now.Add(-time.Minute), EndsAt: now.Add(time.Hour), Recurrence: "none"}); err != nil {
		t.Fatal(err)
	}
	if !te.MaintenanceAll(now) || te.MaintenanceAll(now.Add(2*time.Hour)) {
		t.Fatal("the window over everything covers its hour and no more")
	}
}
