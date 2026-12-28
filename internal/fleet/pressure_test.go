package fleet

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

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

// silence reports without pressure, every half minute.
func silence(f *Fleet, c *clock, id int64, d time.Duration) {
	for end := c.now().Add(d); c.now().Before(end); {
		c.add(30 * time.Second)
		report(f, id, nil)
	}
}

// A machine that stops sending its pressure goes back to swap after an hour of
// reports, and pressure replaces it again if it returns.
func TestSwapReturnsWhenPressureIsLost(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	zero := 0.0
	id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "SHA256:a"})
	report(f, id, &zero)
	pressure, _ := watched(f, id)
	if _, err := f.DB.ExecContext(ctx, `INSERT INTO incidents(monitor_id,status,started_at,cause) VALUES(?,'down',?,'x')`, pressure[0].ID, c.now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	before := countMonitors(f, id)

	silence(f, c, id, 50*time.Minute)
	report(f, id, &zero)
	silence(f, c, id, 50*time.Minute)
	expect(t, f, id, "50 minutes twice", 1, 0)
	c.add(5 * time.Hour) // off: that time has no reports
	report(f, id, nil)
	expect(t, f, id, "back from being off", 1, 0)
	silence(f, c, id, 11*time.Minute)
	expect(t, f, id, "an hour", 0, 1)
	silence(f, c, id, 2*time.Hour)
	expect(t, f, id, "for good", 0, 1)
	if n := countMonitors(f, id); n != before {
		t.Errorf("%d monitors, before %d", n, before)
	}
	var open, noted int
	f.DB.QueryRow(`SELECT count(*) FROM incidents WHERE ended_at IS NULL`).Scan(&open)
	f.DB.QueryRow(`SELECT count(*) FROM audit WHERE action='thresholds.pressure'`).Scan(&noted)
	if open != 0 || noted != 1 {
		t.Errorf("%d incidents open, %d entries in the audit log", open, noted)
	}

	report(f, id, &zero)
	expect(t, f, id, "pressure again", 1, 0)
	silence(f, c, id, 30*time.Minute)
	expect(t, f, id, "no hour yet", 1, 0)
	silence(f, c, id, 31*time.Minute)
	expect(t, f, id, "lost again", 0, 1)
}

func TestSwapDoesNotReturnOverAPersonsDecision(t *testing.T) {
	zero := 0.0
	t.Run("pressure changed", func(t *testing.T) {
		f, c := newFleet(t)
		id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "SHA256:a"})
		report(f, id, &zero)
		p, _ := watched(f, id)
		cfg, _, _ := f.Engine.Snapshot(p[0].ID)
		cfg.Above = 20
		if _, err := f.Engine.Update(context.Background(), cfg); err != nil {
			t.Fatal(err)
		}
		silence(f, c, id, 2*time.Hour)
		expect(t, f, id, "changed", 1, 0)
	})
	t.Run("pressure removed", func(t *testing.T) {
		f, c := newFleet(t)
		id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "SHA256:a"})
		report(f, id, &zero)
		if _, _, err := f.PutThresholds(context.Background(), id, nil); err != nil {
			t.Fatal(err)
		}
		silence(f, c, id, 2*time.Hour)
		expect(t, f, id, "removed", 0, 0)
	})
	t.Run("swap removed before", func(t *testing.T) {
		f, c := newFleet(t)
		id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "SHA256:a"})
		report(f, id, nil)
		if _, _, err := f.PutThresholds(context.Background(), id, nil); err != nil {
			t.Fatal(err)
		}
		if _, _, err := f.PutThresholds(context.Background(), id, []Threshold{{Metric: "memPressure", Above: 10, Window: 10, Severity: "warning", Enabled: true}}); err != nil {
			t.Fatal(err)
		}
		report(f, id, &zero)
		silence(f, c, id, 2*time.Hour)
		if _, s := watched(f, id); len(s) != 0 {
			t.Error("the swap threshold a person removed is back")
		}
	})
}

// What named the swap threshold names the one on pressure, and back.
func TestReplacedThresholdHandsOverItsPlace(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	zero := 0.0
	id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "SHA256:a"})
	report(f, id, nil)
	_, s := watched(f, id)
	kid, err := f.Engine.Create(ctx, uptime.Config{Name: "shop", Type: "push", Interval: 3600, ParentIDs: []int64{s[0].ID}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Engine.OpenWindow(ctx, uptime.Window{Name: "w", MonitorIDs: []int64{s[0].ID}, StartsAt: time.Now(), EndsAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	named := func(when string, want int64) {
		t.Helper()
		cfg, _, _ := f.Engine.Snapshot(kid.ID)
		ws, _ := uptime.ListWindows(ctx, f.DB, time.Now())
		if !slices.Equal(cfg.ParentIDs, []int64{want}) || len(ws) != 1 || !slices.Equal(ws[0].MonitorIDs, []int64{want}) {
			t.Errorf("%s: parents %v and windows %+v, want %d", when, cfg.ParentIDs, ws, want)
		}
	}
	report(f, id, &zero)
	p, _ := watched(f, id)
	named("on pressure", p[0].ID)
	silence(f, c, id, 61*time.Minute)
	_, s = watched(f, id)
	named("on swap again", s[0].ID)
}

// A person changes the threshold between the look at it and its removal.
func TestReplaceSwapReadsTheThresholdAgain(t *testing.T) {
	f, _ := newFleet(t)
	ctx := context.Background()
	id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "SHA256:a"})
	report(f, id, nil)
	_, s := watched(f, id)
	cfg, _, _ := f.Engine.Snapshot(s[0].ID)
	parent := cfg.ParentIDs[0]
	cfg.Above = 85
	if _, err := f.Engine.Update(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	f.replaceSwap(ctx, id, parent, s[0].ID, 0, "nas")
	expect(t, f, id, "changed meanwhile", 0, 1)
	if !f.pressureReplacedSwap(ctx, id) {
		t.Error("it must not be tried again")
	}
}

func TestPutThresholdsTakesPressure(t *testing.T) {
	f, _ := newFleet(t)
	id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "SHA256:a"})
	if _, _, err := f.PutThresholds(context.Background(), id, []Threshold{{Metric: "memPressure", Above: 20, Window: 5, Severity: "warning", Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	expect(t, f, id, "by hand", 1, 0)
}

func TestForgetForgetsThatPressureReplacedSwap(t *testing.T) {
	f, _ := newFleet(t)
	zero := 0.0
	id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "SHA256:a"})
	report(f, id, &zero)
	left := func() (n int) {
		f.DB.QueryRow(`SELECT count(*) FROM kv WHERE key=?`, pressureKey(id)).Scan(&n)
		return
	}
	if left() != 1 {
		t.Fatal("not noted")
	}
	if err := f.Forget(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if left() != 0 {
		t.Error("another machine with this number would never change its swap threshold")
	}
}

func TestPressureOfTheLastHour(t *testing.T) {
	f, c := newFleet(t)
	id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "SHA256:a"})
	send := func(pct float64, d time.Duration) {
		for end := c.now().Add(d); c.now().Before(end); {
			c.add(30 * time.Second)
			report(f, id, &pct)
		}
	}
	view := func(status string) Machine {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.view(f.ms[id], status, 0, nil)
	}
	send(90, 20*time.Minute) // over an hour ago in the end
	send(0, 30*time.Minute)
	if h := view("up").MemPressureHour; h == nil || h.Minutes < 49 || h.Minutes > 51 || h.Max != 90 {
		t.Errorf("50 minutes: %+v", h)
	}
	send(0, 31*time.Minute)
	send(40, 10*time.Minute)
	send(0.4, 30*time.Second)
	m := view("up")
	if h := m.MemPressureHour; *m.MemPressurePct != 0.4 || h == nil || h.Max != 40 || h.Mean < 6 || h.Mean > 7 || h.Minutes < 59 || h.Minutes > 60 {
		t.Errorf("a burst that ended: %v, %+v", *m.MemPressurePct, h)
	}
	for _, status := range []string{"off", "down"} {
		if m := view(status); m.MemPressurePct != nil || m.MemPressureHour != nil {
			t.Errorf("%s: a pressure that is not of now", status)
		}
	}
	report(f, id, nil)
	if m := view("up"); m.MemPressureHour != nil {
		t.Error("the hour of a machine that no longer measures it")
	}
}

func TestMemoryFacts(t *testing.T) {
	const gib = 1 << 30
	const spare, limit = "not a lack of memory", "a container at its own memory limit"
	for _, c := range []struct {
		name, status, metric string
		free                 uint64 // of 100
		now                  float64
		hour                 PressureHour
		want, not            []string
	}{
		{"a low hour", "up", "swap", 19, 0.4, PressureHour{0.1, 0.8, 60}, []string{"19.0 GiB of 100.0 GiB", "memory pressure 0.4 %", "mean 0.1 % and max 0.8 %", spare}, []string{limit, "only"}},
		{"after a burst", "up", "swap", 19, 0.4, PressureHour{6, 38, 60}, []string{"mean 6.0 % and max 38.0 %", limit}, []string{spare}},
		{"after a small one", "up", "swap", 19, 0.4, PressureHour{0.2, 3, 60}, []string{"max 3.0 %"}, []string{spare, limit}},
		{"half an hour", "up", "swap", 19, 0, PressureHour{0, 0, 30}, []string{"only 30 min measured"}, []string{spare}},
		{"an incident of pressure", "degraded", "memPressure", 19, 0, PressureHour{0, 0, 60}, []string{"memory pressure 0.0 %"}, []string{spare}},
		{"without RAM", "up", "mem", 5, 40, PressureHour{30, 60, 60}, []string{"memory pressure 40.0 %"}, []string{spare, limit}},
	} {
		m := Machine{Status: c.status, Mem: agentproto.Mem{UsedBytes: (100 - c.free) * gib, TotalBytes: 100 * gib},
			Swap: agentproto.Mem{UsedBytes: gib, TotalBytes: 2 * gib}, MemPressurePct: &c.now, MemPressureHour: &c.hour}
		got := m.MemoryFacts(c.metric)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: without %q: %s", c.name, w, got)
			}
		}
		for _, w := range c.not {
			if strings.Contains(got, w) {
				t.Errorf("%s: with %q: %s", c.name, w, got)
			}
		}
	}
	for _, status := range []string{"off", "down"} {
		m := Machine{Status: status, Mem: agentproto.Mem{UsedBytes: gib, TotalBytes: 2 * gib}}
		if got := m.MemoryFacts("swap"); got != "" {
			t.Errorf("%s: what it said before is not of now: %s", status, got)
		}
	}
}
