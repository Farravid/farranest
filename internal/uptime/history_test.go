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

func seedHeartbeats(t testing.TB, te *testEngine, monitors, beats int) []int64 {
	t.Helper()
	ids := make([]int64, monitors)
	for m := range ids {
		ids[m] = te.create(t, "web"+string(rune('a'+m%26))+string(rune('a'+m/26)))
		for b := 0; b < beats; b++ {
			if _, err := te.DB.Exec(`INSERT INTO heartbeats(monitor_id,t,status,latency,message) VALUES(?,?,?,?,?)`, ids[m], 1_700_000_000_000+int64(b)*30000, "up", 10+b, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	return ids
}

// The monitor list used to ask for each monitor's checks one by one (one
// query per row); HeartbeatsAll answers for all of them with the same data.
func TestHeartbeatsAllMatchesOnePerMonitor(t *testing.T) {
	te := newTestEngine(t)
	ids := seedHeartbeats(t, te, 3, 40)
	empty := te.create(t, "quiet")
	all, err := HeartbeatsAll(context.Background(), te.DB, 30)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := all[empty]; ok {
		t.Error("a monitor without checks must have no entry")
	}
	for _, id := range ids {
		want, err := Heartbeats(context.Background(), te.DB, id, 30)
		if err != nil {
			t.Fatal(err)
		}
		got := all[id]
		if len(got) != 30 || len(want) != 30 {
			t.Fatalf("monitor %d: %d and %d checks, want 30", id, len(got), len(want))
		}
		for i := range want {
			if got[i].T != want[i].T || got[i].Status != want[i].Status || *got[i].Latency != *want[i].Latency {
				t.Fatalf("monitor %d check %d: %+v, want %+v", id, i, got[i], want[i])
			}
		}
		if got[0].T >= got[29].T {
			t.Fatalf("monitor %d: not oldest first", id)
		}
	}
}

// 200 monitors: one query against 200. Run with -bench Heartbeats.
func BenchmarkHeartbeatsPerMonitor(b *testing.B) {
	te := newTestEngine(b)
	ids := seedHeartbeats(b, te, 200, 60)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, id := range ids {
			if _, err := Heartbeats(context.Background(), te.DB, id, 30); err != nil {
				b.Fatal(err)
			}
		}
	}
}

func BenchmarkHeartbeatsAll(b *testing.B) {
	te := newTestEngine(b)
	seedHeartbeats(b, te, 200, 60)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := HeartbeatsAll(context.Background(), te.DB, 30); err != nil {
			b.Fatal(err)
		}
	}
}
