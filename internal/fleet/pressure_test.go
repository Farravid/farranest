package fleet

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/uptime"
)

// report is a machine's reading, with swap high and pressure if it sends any.
func report(f *Fleet, id int64, pressure *float64) {
	swap := 80.0
	f.Ingest(context.Background(), id, agentproto.Metrics{At: f.clock().UnixMilli(), Swap: agentproto.Mem{UsedBytes: 8, TotalBytes: 10, Pct: &swap}, MemPressurePct: pressure})
}

// watched are the machine's thresholds on memory pressure and on swap.
func watched(f *Fleet, id int64) (pressure, swap []uptime.View) {
	for _, v := range f.Engine.Views() {
		if v.MachineID != id || v.Type != "threshold" {
			continue
		}
		switch v.Metric {
		case "memPressure":
			pressure = append(pressure, v)
		case "swap":
			swap = append(swap, v)
		}
	}
	return
}

func expect(t *testing.T, f *Fleet, id int64, when string, pressure, swap int) {
	t.Helper()
	if p, s := watched(f, id); len(p) != pressure || len(s) != swap {
		t.Fatalf("%s: %d thresholds on pressure and %d on swap, want %d and %d", when, len(p), len(s), pressure, swap)
	}
}

func TestPressureIsAMetric(t *testing.T) {
	five := 5.0
	if got := Flatten(agentproto.Metrics{MemPressurePct: &five}); got["memPressure"] != 5 {
		t.Fatalf("series: %v", got)
	}
	if _, there := Flatten(agentproto.Metrics{})["memPressure"]; there {
		t.Fatal("an old agent has no reading, not zero")
	}
	// What an agent without it sends must not read as zero pressure either.
	var m agentproto.Metrics
	if err := json.Unmarshal([]byte(`{"swap":{"usedBytes":1,"totalBytes":2}}`), &m); err != nil || m.MemPressurePct != nil {
		t.Fatalf("%v, %v", m.MemPressurePct, err)
	}
}

func TestNewMachineWatchesPressureOrSwap(t *testing.T) {
	f, _ := newFleet(t)
	zero := 0.0
	with := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "SHA256:a"})
	report(f, with, &zero)
	expect(t, f, with, "with pressure", 1, 0)
	p, _ := watched(f, with)
	if v := p[0]; v.Above != 10 || v.Window != 10 || v.Severity != "warning" || v.Name != "nas · memory pressure > 10 %" {
		t.Errorf("the threshold: %+v", v.Config)
	}
	without := approved(t, f, DemoMachine{Name: "pc", Fingerprint: "SHA256:b"})
	report(f, without, nil)
	expect(t, f, without, "without pressure", 0, 1)
}

func TestPressureReplacesTheSwapThresholdOnce(t *testing.T) {
	f, _ := newFleet(t)
	ctx := context.Background()
	zero := 0.0
	id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "SHA256:a"})
	report(f, id, nil)
	expect(t, f, id, "the old agent", 0, 1)
	_, swap := watched(f, id)
	if _, err := f.DB.ExecContext(ctx, `INSERT INTO incidents(monitor_id,status,started_at,cause) VALUES(?,'down',?,'x')`, swap[0].ID, f.clock().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	before := countMonitors(f, id)

	report(f, id, &zero)
	expect(t, f, id, "the new agent", 1, 0)
	if n := countMonitors(f, id); n != before {
		t.Errorf("%d monitors, before %d", n, before)
	}
	var total, open, noted int
	f.DB.QueryRow(`SELECT count(*), count(*) FILTER (WHERE ended_at IS NULL) FROM incidents`).Scan(&total, &open)
	if total != 1 || open != 0 {
		t.Errorf("%d incidents, %d open: the swap one closes and none opens", total, open)
	}
	f.DB.QueryRow(`SELECT count(*) FROM audit WHERE action='thresholds.pressure'`).Scan(&noted)
	if noted != 1 {
		t.Errorf("%d entries in the audit log", noted)
	}

	// The person removes the new one: neither comes back, whatever the agent sends.
	if _, _, err := f.PutThresholds(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range []*float64{&zero, nil, &zero} {
		f.mu.Lock()
		f.ms[id].pressureSet = false // as after a restart
		f.mu.Unlock()
		report(f, id, p)
		expect(t, f, id, "removed by a person", 0, 0)
	}
}

func TestPressureKeepsASwapThresholdAPersonChanged(t *testing.T) {
	for name, change := range map[string]func(*uptime.Config){
		"limit":    func(c *uptime.Config) { c.Above = 85 },
		"window":   func(c *uptime.Config) { c.Window = 30 },
		"paused":   func(c *uptime.Config) { c.Paused = true },
		"notice":   func(c *uptime.Config) { c.Notify = false },
		"own name": func(c *uptime.Config) { c.Name = "Swap of the NAS" },
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := newFleet(t)
			ctx := context.Background()
			zero := 0.0
			id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "SHA256:a"})
			report(f, id, nil)
			_, swap := watched(f, id)
			c, _, _ := f.Engine.Snapshot(swap[0].ID)
			change(&c)
			if _, err := f.Engine.Update(ctx, c); err != nil {
				t.Fatal(err)
			}
			report(f, id, &zero)
			expect(t, f, id, "changed", 1, 1)

			// Back to the default later: it is the person's now.
			c.Above, c.Window, c.Paused, c.Notify, c.Name = 50, 15, false, true, swap[0].Name
			if _, err := f.Engine.Update(ctx, c); err != nil {
				t.Fatal(err)
			}
			report(f, id, &zero)
			expect(t, f, id, "after the first time", 1, 1)
		})
	}
}

// A machine that was renamed keeps the name its thresholds had, and one with
// every monitor it can have changes one for the other.
func TestPressureReplacesSwapWhenRenamedOrFull(t *testing.T) {
	f, _ := newFleet(t)
	zero := 0.0
	id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "SHA256:a"})
	report(f, id, nil)
	f.mu.Lock()
	f.ms[id].name = "attic"
	f.mu.Unlock()
	for i := countMonitors(f, id); i < maxMachineMonitors; i++ {
		if _, err := f.Engine.Create(context.Background(), uptime.Config{Name: fmt.Sprintf("disk %d", i), Type: "threshold", Target: fmt.Sprintf("/%d", i), Metric: "disk", MachineID: id, Above: 90, Window: 5, Severity: "warning"}); err != nil {
			t.Fatal(err)
		}
	}
	report(f, id, &zero)
	expect(t, f, id, "full", 1, 0)
	if p, _ := watched(f, id); !strings.HasPrefix(p[0].Name, "attic · ") {
		t.Errorf("name %q", p[0].Name)
	}
}
