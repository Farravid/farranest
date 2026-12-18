package fleet

import (
	"context"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/uptime"
)

func TestUnitsObservation(t *testing.T) {
	now := time.Now()
	units := []agentproto.Unit{
		{Name: "sshd.service", ActiveState: "active"},
		{Name: "nut-monitor.service", ActiveState: "failed"},
		{Name: "upgrade-vm@202.service", ActiveState: "failed"},
		{Name: "docker.service", ActiveState: "failed"},
	}
	o := UnitsObservation(units, map[string]bool{"upgrade-vm@202.service": true}, now)
	if o.Outcome != uptime.OutcomeFail || o.Message != "Fallidas: docker, nut-monitor" {
		t.Fatalf("a job's unit is left to its job monitor: %+v", o)
	}
	if o := UnitsObservation(units[:1], nil, now); o.Outcome != uptime.OutcomeOK {
		t.Fatalf("nothing failed: %+v", o)
	}
}

func TestUnitsMonitor(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "pve", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "un", LastSeen: c.now()})
	count := func() (n int) {
		for _, v := range f.Engine.Views() {
			if v.Type == "units" && v.MachineID == id {
				n++
			}
		}
		return
	}
	f.SetUnits(ctx, id, nil)
	if count() != 0 {
		t.Fatal("no units reported: no monitor")
	}
	f.SetUnits(ctx, id, []agentproto.Unit{{Name: "sshd.service", ActiveState: "active"}})
	f.SetUnits(ctx, id, []agentproto.Unit{{Name: "sshd.service", ActiveState: "failed"}})
	if count() != 1 {
		t.Fatalf("one monitor per machine, got %d", count())
	}
}
