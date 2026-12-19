package uptime

import (
	"context"
	"strings"
	"testing"
	"time"
)

func (s *sentNotices) kinds() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, n := range s.all {
		out = append(out, n.Kind+" "+n.Title)
	}
	return strings.Join(out, "|")
}

// A planned window is announced when it opens and when it closes; one that
// Farranest opens around its own action is not.
func TestMaintenanceWindowsAreAnnounced(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	now := time.Now()
	quiet, err := te.OpenWindow(ctx, Window{Name: "Restart of web", StartsAt: now, EndsAt: now.Add(3 * time.Minute), Quiet: true})
	if err != nil {
		t.Fatal(err)
	}
	id, err := te.OpenWindow(ctx, Window{Name: "NAS disks", StartsAt: now.Add(-time.Minute), EndsAt: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if got := te.sent.kinds(); got != "maintenance.started Maintenance started: NAS disks" {
		t.Fatalf("after opening: %q", got)
	}
	te.CloseWindow(ctx, quiet)
	te.CloseWindow(ctx, id)
	if got := te.sent.kinds(); got != "maintenance.started Maintenance started: NAS disks|maintenance.ended Maintenance ended: NAS disks" {
		t.Fatalf("after closing: %q", got)
	}
}

// After a restart a window already open is not announced again.
func TestRestartDoesNotAnnounceOpenWindows(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	now := time.Now()
	te.OpenWindow(ctx, Window{Name: "NAS disks", StartsAt: now.Add(-time.Minute), EndsAt: now.Add(time.Hour)})
	again := &sentNotices{}
	e2 := &Engine{DB: te.DB, Hub: te.Hub, Notifier: again, Log: te.Log, PublicURL: te.PublicURL, Probe: te.Probe}
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := e2.Start(c); err != nil {
		t.Fatal(err)
	}
	e2.announceWindows(time.Now())
	if got := again.kinds(); got != "" {
		t.Errorf("restart announced %q", got)
	}
}

func TestMuted(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	m := te.create(t, "db")
	now := time.Now()
	ins := func(acked, silenced any) int64 {
		res, err := te.DB.Exec(`INSERT INTO incidents(monitor_id,status,started_at,cause,acked_at,silenced_until) VALUES(?,?,?,?,?,?)`, m, "down", now.UnixMilli(), "x", acked, silenced)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	plain := ins(nil, nil)
	acked := ins(now.UnixMilli(), nil)
	silenced := ins(nil, now.Add(time.Hour).UnixMilli())
	expired := ins(nil, now.Add(-time.Minute).UnixMilli())
	for _, c := range []struct {
		ids  []int64
		want bool
	}{
		{nil, false},
		{[]int64{plain}, false},
		{[]int64{acked}, true},
		{[]int64{silenced}, true},
		{[]int64{expired}, false},
		{[]int64{acked, silenced}, true},
		{[]int64{acked, plain}, false},
	} {
		if got := Muted(ctx, te.DB, c.ids, now); got != c.want {
			t.Errorf("Muted(%v) = %v, want %v", c.ids, got, c.want)
		}
	}
}
