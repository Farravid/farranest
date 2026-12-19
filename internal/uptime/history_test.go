package uptime

import (
	"context"
	"testing"
	"time"
)

func TestHistory24hBucketsByFiveMinutesKeepingTheWorstStatus(t *testing.T) {
	te := newTestEngine(t)
	id := te.create(t, "web")
	now := time.UnixMilli(1_700_000_000_000 + 3*60_000) // 3 min into a 5 min bucket
	base := now.UnixMilli() - now.UnixMilli()%300000
	ins := func(at int64, status string, lat float64) {
		if _, err := te.DB.Exec(`INSERT INTO heartbeats(monitor_id,t,status,latency,message) VALUES(?,?,?,?,?)`, id, at, status, lat, ""); err != nil {
			t.Fatal(err)
		}
	}
	ins(base-300000+60000, "up", 10)
	ins(base-300000+120000, "down", 30)
	ins(base+60000, "up", 20)
	ins(base+120000, "up", 40)

	h, err := LoadHistory(context.Background(), te.DB, id, "24h", now)
	if err != nil {
		t.Fatal(err)
	}
	if h.Resolution != "5m" || len(h.Points) != 2 {
		t.Fatalf("resolution %q, %d points", h.Resolution, len(h.Points))
	}
	if h.Points[0].Status != StatusDown || h.Points[1].Status != StatusUp {
		t.Fatalf("statuses %v %v", h.Points[0].Status, h.Points[1].Status)
	}
	if p := h.Points[1]; p.T != base || *p.Latency != 30 || *p.Max != 40 {
		t.Fatalf("second bucket %+v", p)
	}
}
