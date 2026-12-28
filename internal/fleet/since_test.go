package fleet

import (
	"context"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/uptime"
)

// The time shown with a state is that of the change to it, before and after the
// status loop stores it, and after a restart of the hub.
func TestStatusSinceIsOfTheStateShown(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	_, id, _, _ := connectAgent(t, f)
	f.refreshStatuses(ctx)
	check := func(when, status string, since time.Time) {
		t.Helper()
		m, _ := f.Machine(id)
		if m.Status != status || m.StatusSince.UnixMilli() != since.UnixMilli() {
			t.Errorf("%s: %s since %s, want %s since %s", when, m.Status, m.StatusSince.Format(time.TimeOnly), status, since.Format(time.TimeOnly))
		}
	}
	stored := func() (since int64) {
		t.Helper()
		if err := f.DB.QueryRow(`SELECT status_since FROM machines WHERE id=?`, id).Scan(&since); err != nil {
			t.Fatal(err)
		}
		return since
	}

	// It goes to sleep: off since the goodbye, before the loop sees it.
	c.add(time.Hour)
	slept, before := c.now(), stored()
	f.Bye(ctx, id)
	c.add(5 * time.Second)
	check("asleep", "off", slept)
	if stored() != before {
		t.Error("reading wrote to the database")
	}
	f.refreshStatuses(ctx)
	check("asleep, stored", "off", slept)

	// It wakes up: up since now, not since it went to sleep.
	c.add(time.Hour)
	woke := c.now()
	p := &checkPeer{}
	f.attach(ctx, id, p, agentproto.Inventory{Hostname: "pc", OS: "linux"})
	c.add(5 * time.Second)
	check("awake", "up", woke)

	// A restart of the hub keeps it.
	g := &Fleet{DB: f.DB, Hub: f.Hub, Audit: f.Audit, Review: f.Review, Box: f.Box, Log: f.Log, Engine: f.Engine, now: c.now, ms: map[int64]*mstate{}}
	if err := g.load(ctx); err == nil {
		f.mu.Lock()
		f.ms = g.ms
		f.mu.Unlock()
	} else {
		t.Fatal(err)
	}
	check("restarted", "up", woke)

	// Silent, without a goodbye: from when it counted as silent.
	f.mu.Lock()
	gone := f.ms[id].lastSeen.Add(3 * max(f.interval(), f.ms[id].interval))
	f.mu.Unlock()
	c.add(time.Hour)
	m, _ := f.Machine(id)
	check("silent", m.Status, gone)
	if m.Status == "up" {
		t.Error("still up after an hour of silence")
	}
	f.refreshStatuses(ctx)
	check("silent, stored", m.Status, gone)

	// It speaks again before the loop runs: up since then.
	c.add(time.Hour)
	back := c.now()
	f.Ingest(ctx, id, metricsAt(back, 5))
	c.add(5 * time.Second)
	check("back", "up", back)
}

// A change that comes from a monitor takes the monitor's time, before the
// status loop stores it.
func TestStatusSinceOfAMonitorChange(t *testing.T) {
	f, c := newFleet(t)
	t0 := c.now()
	at := func(d time.Duration) *time.Time { x := t0.Add(d); return &x }
	threshold := func(s uptime.Status, d time.Duration) uptime.View {
		v := uptime.View{Type: "threshold", MachineID: 1, Status: s}
		v.StatusSince = at(d)
		return v
	}
	down := uptime.View{ID: 7, Status: uptime.StatusDown}
	down.StatusSince = at(3 * time.Minute)
	c.add(time.Hour)
	for _, x := range []struct {
		name, stored, shown string
		views               []uptime.View
		want                time.Duration
	}{
		{"the first threshold to fire", "up", "degraded", []uptime.View{threshold(uptime.StatusDown, 5*time.Minute), threshold(uptime.StatusDown, 2*time.Minute)}, 2 * time.Minute},
		{"one that fired while it was away", "up", "degraded", []uptime.View{threshold(uptime.StatusDown, -time.Minute)}, 0},
		{"the last threshold to clear", "degraded", "up", []uptime.View{threshold(uptime.StatusUp, 2*time.Minute), threshold(uptime.StatusUp, 5*time.Minute)}, 5 * time.Minute},
		{"its own monitor confirms", "degraded", "down", []uptime.View{down}, 3 * time.Minute},
	} {
		m := &mstate{id: 1, monitorID: 7, approval: "approved", status: x.stored, statusSince: t0, lastSeen: c.now()}
		if got := f.sinceLocked(m, x.shown, x.views); got.Sub(t0) != x.want {
			t.Errorf("%s: %s after, want %s", x.name, got.Sub(t0), x.want)
		}
	}
}
