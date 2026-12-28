package uptime

import (
	"context"
	"testing"
	"time"
)

func (te *testEngine) beat(t testing.TB, id int64, st Status) {
	t.Helper()
	if _, err := te.DB.Exec(`INSERT INTO heartbeats(monitor_id,t,status,latency,message) VALUES(?,?,?,?,?)`, id, time.Now().Add(-time.Hour).UnixMilli()+id*10, string(st), 5, ""); err != nil {
		t.Fatal(err)
	}
}

// The checks behind the summary's uptime are read every 30 s, but which
// monitors count, and how many are up, is as of now.
func TestSummaryFollowsTheMonitorsBetweenReadings(t *testing.T) {
	te, ctx := newTestEngine(t), context.Background()
	good, bad := te.create(t, "good"), te.create(t, "bad")
	te.beat(t, good, StatusUp)
	te.beat(t, bad, StatusDown)
	want := func(when string, total, paused int, uptime float64) {
		t.Helper()
		s := te.Summary(ctx)
		if s.Total != total || s.Paused != paused || s.Uptime24h == nil || *s.Uptime24h != uptime {
			t.Fatalf("%s: total %d, paused %d, uptime %v; want %d, %d, %v", when, s.Total, s.Paused, s.Uptime24h, total, paused, uptime)
		}
	}
	want("at first", 2, 0, 50)

	te.Apply(good, Observation{At: time.Now(), Outcome: OutcomeOK})
	if s := te.Summary(ctx); s.Up != 1 {
		t.Fatalf("up = %d right after a check passed, want 1", s.Up)
	}
	if _, err := te.SetPaused(ctx, good, true); err != nil {
		t.Fatal(err)
	}
	want("paused", 2, 1, 50)
	te.create(t, "new")
	want("created", 3, 1, 50)
	if _, err := te.SetArchived(ctx, bad, true); err != nil {
		t.Fatal(err)
	}
	want("archived", 2, 1, 100)
	if _, err := te.SetArchived(ctx, bad, false); err != nil {
		t.Fatal(err)
	}
	want("back", 3, 1, 50)
	if err := te.Delete(ctx, bad); err != nil {
		t.Fatal(err)
	}
	want("deleted", 2, 1, 100)

	te.upAt = te.upAt.Add(-uptimeTTL - time.Second)
	te.beat(t, good, StatusDown)
	if s := te.Summary(ctx); *s.Uptime24h == 100 {
		t.Fatal("a new failure still does not count after the reading expired")
	}
}
