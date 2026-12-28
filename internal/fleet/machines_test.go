package fleet

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/uptime"
)

func fleetOf(t testing.TB, f *Fleet, c *clock, machines, containers int) {
	t.Helper()
	ctx := context.Background()
	for i := range machines {
		id, err := f.PutDemoMachine(ctx, DemoMachine{Name: fmt.Sprintf("host-%02d", i), OS: "linux", Power: "always", Approval: "approved", Fingerprint: fmt.Sprint("fp", i), LastSeen: c.now()})
		if err != nil {
			t.Fatal(err)
		}
		var list []agentproto.Container
		for n := range containers {
			list = append(list, agentproto.Container{Name: fmt.Sprintf("app-%02d", n), State: "running"})
		}
		f.SetContainers(ctx, id, list)
	}
}

func TestMachinesAreTheSameTogetherAndAlone(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	fleetOf(t, f, c, 3, 4)
	ids := map[string]int64{}
	for _, m := range f.Machines() {
		ids[m.Name] = m.ID
	}
	check := func(when string, status map[string]string, alerts map[string]int) {
		t.Helper()
		f.refreshStatuses(ctx)
		all := f.Machines()
		if len(all) != len(ids) {
			t.Fatalf("%s: %d machines, want %d", when, len(all), len(ids))
		}
		for _, m := range all {
			if one, ok := f.Machine(m.ID); !ok || !reflect.DeepEqual(one, m) {
				t.Fatalf("%s: %s differs:\n%+v\n%+v", when, m.Name, m, one)
			}
			if m.Status != status[m.Name] || m.Alerts != alerts[m.Name] {
				t.Errorf("%s: %s is %s with %d alerts, want %s with %d", when, m.Name, m.Status, m.Alerts, status[m.Name], alerts[m.Name])
			}
			f.mu.Lock()
			kept := f.ms[m.ID].status
			f.mu.Unlock()
			if kept != status[m.Name] {
				t.Errorf("%s: %s was refreshed to %s, want %s", when, m.Name, kept, status[m.Name])
			}
		}
	}
	check("at first", map[string]string{"host-00": "up", "host-01": "up", "host-02": "up"}, nil)

	bad := func(id int64, o uptime.Outcome) {
		t.Helper()
		for i := range 5 { // hours apart: a load threshold is confirmed by time
			f.Engine.Apply(id, uptime.Observation{At: time.Now().Add(time.Duration(i-5) * time.Hour), Outcome: o})
		}
		if v, _ := f.Engine.View(id); !v.Status.Bad() {
			t.Fatalf("%s is %s", v.Name, v.Status)
		}
	}
	hot, silent := ids["host-00"], ids["host-01"]
	f.ensureThresholds(ctx, hot, nil, nil, false, false)
	var threshold int64
	for _, v := range f.Engine.Views() {
		if v.Type == "threshold" && v.MachineID == hot {
			threshold = v.ID
		}
	}
	bad(threshold, uptime.OutcomeDegraded)
	f.mu.Lock()
	f.ms[silent].lastSeen = c.now().Add(-time.Hour)
	mon := f.ms[silent].monitorID
	f.mu.Unlock()
	bad(mon, uptime.OutcomeFail)
	check("a threshold fired and a machine down",
		map[string]string{"host-00": "degraded", "host-01": "down", "host-02": "up"}, map[string]int{"host-00": 1, "host-01": 1})

	if err := f.Engine.Delete(ctx, threshold); err != nil {
		t.Fatal(err)
	}
	check("the threshold deleted", map[string]string{"host-00": "up", "host-01": "down", "host-02": "up"}, map[string]int{"host-01": 1})
}

func BenchmarkMachines(b *testing.B) {
	f, c := newFleet(b)
	fleetOf(b, f, c, 10, 30)
	b.ReportAllocs()
	for b.Loop() {
		f.Machines()
	}
}
