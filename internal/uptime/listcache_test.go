package uptime

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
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

func TestSystemMonitorsCountOnlyInTheSummaryUptime(t *testing.T) {
	te, ctx := newTestEngine(t), context.Background()
	web := te.create(t, "web")
	host, err := te.Create(ctx, Config{Name: "host-01", Type: "machine", Target: "host-01", MachineID: 1, System: true})
	if err != nil {
		t.Fatal(err)
	}
	te.beat(t, web, StatusUp)
	te.beat(t, host.ID, StatusDown)
	s := te.Summary(ctx)
	if s.Uptime24h == nil {
		t.Fatal("no uptime")
	}
	if s.Total != 1 || *s.Uptime24h != 50 {
		t.Fatalf("total %d, uptime %v; want 1 and 50", s.Total, *s.Uptime24h)
	}
}

func TestYoungMonitorShowsItsDayAsTheMonth(t *testing.T) {
	te := newTestEngine(t)
	young, old := te.create(t, "young"), te.create(t, "old")
	te.beat(t, young, StatusUp)
	te.beat(t, old, StatusUp)
	if _, err := te.DB.Exec(`INSERT INTO rollups(monitor_id,res,t,n,up_n,degraded_n,down_n,other_n) VALUES(?,900,?,4,1,0,3,0)`, old, time.Now().Add(-48*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]float64{young: 100, old: 25} {
		v, _ := te.View(id)
		if v.Uptime30d == nil {
			t.Errorf("%s: no 30 d uptime, want %v", v.Name, want)
		} else if *v.Uptime30d != want {
			t.Errorf("%s: 30 d uptime %v, want %v", v.Name, *v.Uptime30d, want)
		}
	}
}

// A check publishes the shared uptime when it has the monitor, and works it
// out when the monitor is newer than the reading.
func TestCheckPublishesTheSharedUptime(t *testing.T) {
	te := newTestEngine(t)
	old := te.create(t, "old")
	te.beat(t, old, StatusUp)
	te.Views()
	if _, err := te.DB.Exec(`INSERT INTO heartbeats(monitor_id,t,status,latency,message) VALUES(?,?,'down',5,'')`, old, time.Now().Add(-time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	fresh := te.create(t, "fresh")

	ch, cancel := te.Hub.Subscribe()
	defer cancel()
	published := func(id int64) *float64 {
		t.Helper()
		te.Apply(id, Observation{At: time.Now(), Outcome: OutcomeOK})
		for {
			select {
			case ev := <-ch:
				var v struct {
					ID        int64    `json:"id"`
					Uptime24h *float64 `json:"uptime24h"`
				}
				if ev.Type == "monitor" && json.Unmarshal(ev.Data, &v) == nil && v.ID == id {
					return v.Uptime24h
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the check published nothing")
			}
		}
	}
	for _, id := range []int64{old, fresh} {
		if up := published(id); up == nil || *up != 100 {
			t.Fatalf("monitor %d published uptime %v, want 100", id, up)
		}
	}
}

func BenchmarkApply(b *testing.B) {
	te := newTestEngine(b)
	id := te.create(b, "busy")
	for i := range int64(2880) {
		if _, err := te.DB.Exec(`INSERT INTO heartbeats(monitor_id,t,status,latency,message) VALUES(?,?,'up',5,'')`, id, time.Now().UnixMilli()-i*30000-1000); err != nil {
			b.Fatal(err)
		}
	}
	te.Views()
	b.ReportAllocs()
	for b.Loop() {
		te.Apply(id, Observation{At: time.Now(), Outcome: OutcomeOK})
	}
}

// Views keeps its order between requests: every change of the monitors has to
// show in the next one.
func TestViewsFollowTheMonitors(t *testing.T) {
	te, ctx := newTestEngine(t), context.Background()
	want := func(when string, names ...string) {
		t.Helper()
		var got []string
		for _, v := range te.Views() {
			n := v.Name
			if v.Paused {
				n += " paused"
			}
			if v.ArchivedAt != nil {
				n += " archived"
			}
			got = append(got, n)
		}
		if !slices.Equal(got, names) {
			t.Fatalf("%s: %q, want %q", when, got, names)
		}
	}
	want("none yet")
	b, c := te.create(t, "bravo"), te.create(t, "Charlie")
	want("created", "bravo", "Charlie")
	te.create(t, "alpha", b)
	want("created before the others", "alpha", "bravo", "Charlie")

	v, _ := te.View(b)
	cfg := v.Config
	cfg.Name = "delta"
	if _, err := te.Update(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	want("renamed", "alpha", "Charlie", "delta")
	if _, err := te.SetPaused(ctx, c, true); err != nil {
		t.Fatal(err)
	}
	want("paused", "alpha", "Charlie paused", "delta")
	if _, err := te.SetPaused(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	want("resumed", "alpha", "Charlie", "delta")
	if _, err := te.SetArchived(ctx, c, true); err != nil {
		t.Fatal(err)
	}
	want("archived", "alpha", "Charlie archived", "delta")
	if _, err := te.Create(ctx, fromMachine("echo", 3)); err != nil {
		t.Fatal(err)
	}
	want("checked from a machine", "alpha", "Charlie archived", "delta", "echo")
	if _, err := te.PauseCheckedFrom(ctx, 3, "Paused: atlas left"); err != nil {
		t.Fatal(err)
	}
	want("its machine gone", "alpha", "Charlie archived", "delta", "echo paused")
	heir := te.create(t, "foxtrot")
	want("created to replace another", "alpha", "Charlie archived", "delta", "echo paused", "foxtrot")
	if err := te.Replace(ctx, b, heir, nil); err != nil {
		t.Fatal(err)
	}
	want("replaced", "alpha", "Charlie archived", "echo paused", "foxtrot")
	if p := te.Views()[0].ParentIDs; !slices.Equal(p, []int64{heir}) {
		t.Fatalf("alpha hangs from %v, want the heir %d", p, heir)
	}
	if _, err := te.DeleteDetaching(ctx, heir); err != nil {
		t.Fatal(err)
	}
	want("deleted", "alpha", "Charlie archived", "echo paused")
	for _, v := range te.Views() {
		if len(v.ParentIDs) != 0 {
			t.Fatalf("%s still hangs from the deleted monitor", v.Name)
		}
	}
}

func BenchmarkViews(b *testing.B) {
	te := newTestEngine(b)
	for i := range 400 {
		te.create(b, fmt.Sprintf("Service %03d", i*7%400))
	}
	b.ReportAllocs()
	for b.Loop() {
		te.Views()
	}
}
