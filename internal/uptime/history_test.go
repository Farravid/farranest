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

func TestMachineIncidentsOnlyThoseOfThatMachine(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	mk := func(name string, machine int64) int64 {
		v, err := te.Create(ctx, Config{Name: name, Type: "tcp", Target: name + ".invalid:80", MachineID: machine})
		if err != nil {
			t.Fatal(err)
		}
		return v.ID
	}
	a1, a2, b, none := mk("a1", 1), mk("a2", 1), mk("b", 2), mk("none", 0)
	for _, id := range []int64{a1, a2, b, none} {
		if _, err := te.DB.Exec(`INSERT INTO incidents(monitor_id,status,started_at,cause,message) VALUES(?,?,?,?,?)`, id, "down", 1_700_000_000_000, "check", "down"); err != nil {
			t.Fatal(err)
		}
	}
	got, err := MachineIncidents(ctx, te.DB, 1, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || (got[0].MonitorID != a1 && got[0].MonitorID != a2) || (got[1].MonitorID != a1 && got[1].MonitorID != a2) {
		t.Fatalf("machine 1: %+v, want the incidents of monitors %d and %d only", got, a1, a2)
	}
	if got, _ := MachineIncidents(ctx, te.DB, 3, 50); len(got) != 0 {
		t.Fatalf("machine 3: %d incidents, want 0", len(got))
	}
}

func TestAnOldOpenIncidentIsListedBeforeNewerResolvedOnes(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	stuck, flaky := te.create(t, "stuck"), te.create(t, "flaky")
	const start = int64(1_700_000_000_000)
	add := func(id, at int64, ended any) {
		if _, err := te.DB.Exec(`INSERT INTO incidents(monitor_id,status,started_at,ended_at,cause) VALUES(?,'down',?,?,'check')`, id, at, ended); err != nil {
			t.Fatal(err)
		}
	}
	add(stuck, start, nil)
	for i := int64(1); i <= 5; i++ {
		add(flaky, start+i*1000, start+i*1000+500)
	}
	got, err := Incidents(ctx, te.DB, 0, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 || got[0].StartedAt.UnixMilli() != start+5000 || got[4].MonitorID != stuck {
		t.Fatalf("got %+v, want the 4 newest resolved ones and then the open one", got)
	}
}

func TestCompactCatchesUpAfterAStop(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	id := te.create(t, "web")
	const hour = int64(3600_000)
	now := time.UnixMilli(1_700_000_000_000 / hour * hour)
	old, missed := now.UnixMilli()-40*hour, now.UnixMilli()-30*hour
	for _, at := range []int64{old, missed} {
		if _, err := te.DB.Exec(`INSERT INTO heartbeats(monitor_id,t,status,message) VALUES(?,?,'down','')`, id, at+1000); err != nil {
			t.Fatal(err)
		}
	}
	// Written while it was running, from checks that are no longer all there.
	if _, err := te.DB.Exec(`INSERT INTO rollups(monitor_id,res,t,n,up_n,degraded_n,down_n,other_n) VALUES(?,3600,?,60,59,0,1,0)`, id, old); err != nil {
		t.Fatal(err)
	}
	checks := func(at int64) (n int) {
		te.DB.QueryRow(`SELECT n FROM rollups WHERE monitor_id=? AND res=3600 AND t=?`, id, at).Scan(&n)
		return n
	}
	if err := Compact(ctx, te.DB, now, false); err != nil || checks(missed) != 0 {
		t.Fatalf("without catching up: %d checks, %v", checks(missed), err)
	}
	if err := Compact(ctx, te.DB, now, true); err != nil || checks(missed) != 1 || checks(old) != 60 {
		t.Fatalf("missed hour %d checks, written hour %d, %v", checks(missed), checks(old), err)
	}
}
