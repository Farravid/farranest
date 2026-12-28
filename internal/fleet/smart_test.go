package fleet

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/uptime"
)

func ataDisk(crc int64) agentproto.SmartDisk {
	temp, hours := 33.0, int64(9412)
	return agentproto.SmartDisk{ID: "Generic_SATA_SSD_1TB-S1", Device: "/dev/sda", Type: "sat", Model: "Generic SATA SSD 1TB", Health: "ok",
		TempC: &temp, PowerOnHours: &hours, Counters: map[string]int64{"reallocated": 0, "crc": crc}}
}

func nvmeDisk(cw, spare int64, warnings ...string) agentproto.SmartDisk {
	health := "ok"
	if cw&^0x02 != 0 {
		health = "failed"
	}
	return agentproto.SmartDisk{ID: "Generic_NVMe_SSD_2TB-S2", Device: "/dev/nvme0n1", Type: "nvme", Model: "Generic NVMe SSD 2TB", Health: health, Warnings: warnings,
		Counters: map[string]int64{"criticalWarning": cw, "spare": spare, "spareThreshold": 10, "percentUsed": 6, "mediaErrors": 0}}
}

func TestSmartObservation(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name    string
		disk    agentproto.SmartDisk
		window  []map[string]int64
		want    uptime.Outcome
		message string
	}{
		{"healthy", ataDisk(3), []map[string]int64{{"crc": 3}}, uptime.OutcomeOK, "Healthy · 33 °C · 9412 h"},
		// The known bad cable: an old count is not news, only a rise is.
		{"crc rose", ataDisk(4), []map[string]int64{{"crc": 3}, {"crc": 4}}, uptime.OutcomeDegraded, "CRC errors on the connection: from 3 to 4"},
		{"first reading", ataDisk(4), nil, uptime.OutcomeOK, "Healthy"},
		// A known NVMe firmware bug: the temperature bit alone never alerts.
		{"temperature bit", nvmeDisk(0x02, 100, "temperature"), nil, uptime.OutcomeOK, "temperature warning"},
		{"spare bit", nvmeDisk(0x01, 5), []map[string]int64{{"spare": 5}}, uptime.OutcomeFail, "spare below minimum"},
		{"spare dropped", nvmeDisk(0, 90), []map[string]int64{{"spare": 100}, {"spare": 90}}, uptime.OutcomeDegraded, "from 100 % to 90 %"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o := SmartObservation(c.disk, c.window, now)
			if o.Outcome != c.want || !strings.Contains(o.Message, c.message) {
				t.Fatalf("%s: %q", o.Outcome, o.Message)
			}
		})
	}
}

// Past smartFull, the history keeps one reading per smartThin and disk; the
// last week keeps them all.
func TestPruneSmartThinsOldHistory(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	now := c.now()
	for i := 0; i < 24; i++ { // two hours, 10 days ago and now, every 5 min
		for _, at := range []time.Time{now.Add(-10 * 24 * time.Hour), now.Add(-2 * time.Hour)} {
			f.DB.ExecContext(ctx, `INSERT INTO smart_history (machine_id, disk_id, t, temp, counters) VALUES (1, 'a', ?, 30, '{}')`,
				at.Add(time.Duration(i)*5*time.Minute).UnixMilli())
		}
	}
	f.pruneSmart(ctx)
	count := func(from, to time.Time) (n int) {
		f.DB.QueryRow(`SELECT count(*) FROM smart_history WHERE t>=? AND t<?`, from.UnixMilli(), to.UnixMilli()).Scan(&n)
		return
	}
	if old := count(now.Add(-11*24*time.Hour), now.Add(-9*24*time.Hour)); old < 2 || old > 3 {
		t.Fatalf("10 days ago, two hours: want one per hour, got %d", old)
	}
	if recent := count(now.Add(-3*time.Hour), now); recent != 24 {
		t.Fatalf("this week stays whole: got %d", recent)
	}
}

// A disk is forgotten when the machine reads the others for 30 days without
// it, not because the machine was switched off that long.
func TestSilentMachineKeepsItsDisks(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "pve", OS: "linux", Power: "intermittent", Approval: "approved", Fingerprint: "d", LastSeen: c.now()})
	f.AttachPeer(ctx, id, nil)
	read := func(disks ...agentproto.SmartDisk) {
		f.Ingest(ctx, id, metricsAt(c.now(), 10))
		f.IngestSmart(ctx, id, agentproto.SmartReport{At: c.now().UnixMilli(), Disks: disks})
	}
	read(ataDisk(3), nvmeDisk(0, 100))
	c.add(31 * 24 * time.Hour)
	f.pruneSmart(ctx)
	if n := rowCount(t, f, `SELECT count(*) FROM smart_disks`); n != 2 {
		t.Fatalf("switched off: %d disks, want 2", n)
	}
	for range 2 {
		c.add(16 * 24 * time.Hour)
		read(ataDisk(3))
	}
	f.pruneSmart(ctx)
	if n := rowCount(t, f, `SELECT count(*) FROM smart_disks`); n != 1 {
		t.Fatalf("taken out: %d disks, want 1", n)
	}
}

// Thinning reads the whole history, so it runs once a day.
func TestPruneSmartThinsOnceADay(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	at := c.now().Add(-10 * 24 * time.Hour).Truncate(time.Hour)
	add := func(from int) {
		for i := range 3 {
			f.DB.ExecContext(ctx, `INSERT INTO smart_history (machine_id, disk_id, t, temp, counters) VALUES (1, 'a', ?, 30, '{}')`,
				at.Add(time.Duration(from+i)*time.Minute).UnixMilli())
		}
	}
	add(0)
	f.pruneSmart(ctx)
	add(10)
	c.add(5 * time.Minute)
	f.pruneSmart(ctx)
	if n := rowCount(t, f, `SELECT count(*) FROM smart_history`); n != 4 {
		t.Fatalf("5 minutes later: %d readings, want 4", n)
	}
	c.add(24 * time.Hour)
	f.pruneSmart(ctx)
	if n := rowCount(t, f, `SELECT count(*) FROM smart_history`); n != 1 {
		t.Fatalf("a day later: %d readings, want 1", n)
	}
}

func TestSmartIngestMonitorAndProbe(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "pve", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "s", LastSeen: c.now()})
	f.AttachPeer(ctx, id, nil)
	read := func(crc int64) {
		f.Ingest(ctx, id, metricsAt(c.now(), 10))
		f.IngestSmart(ctx, id, agentproto.SmartReport{At: c.now().UnixMilli(), Disks: []agentproto.SmartDisk{ataDisk(crc)}})
	}
	read(3)
	var mon uptime.View
	for _, v := range f.Engine.Views() {
		if v.Type == "smart" && v.MachineID == id {
			mon = v
		}
	}
	if mon.ID == 0 || mon.Target != "Generic_SATA_SSD_1TB-S1" || mon.Name != "pve · disk Generic SATA SSD 1TB (sda)" {
		t.Fatalf("monitor %+v", mon)
	}
	if p := mon.ParentIDs; len(p) != 1 || p[0] != f.ms[id].monitorID {
		t.Fatalf("the disk depends on its machine: %v", p)
	}
	judge := func() uptime.Observation { return f.probeSmart(ctx, mon.Config) }
	if o := judge(); o.Outcome != uptime.OutcomeOK {
		t.Fatalf("first: %s %s", o.Outcome, o.Message)
	}
	c.add(30 * time.Minute)
	read(4)
	if o := judge(); o.Outcome != uptime.OutcomeDegraded || o.Kind != "smart_warning" {
		t.Fatalf("rise: %s %s", o.Outcome, o.Message)
	}
	// A day without rising again: the warning ends, so the next rise alerts.
	for i := 0; i < 50; i++ {
		c.add(30 * time.Minute)
		read(4)
	}
	if o := judge(); o.Outcome != uptime.OutcomeOK {
		t.Fatalf("a day later: %s %s", o.Outcome, o.Message)
	}
	// An old reading sent again after a reconnect changes nothing.
	f.IngestSmart(ctx, id, agentproto.SmartReport{At: c.now().Add(-2 * time.Hour).UnixMilli(), Disks: []agentproto.SmartDisk{ataDisk(9)}})
	if o := judge(); o.Outcome != uptime.OutcomeOK {
		t.Fatalf("old reading: %s %s", o.Outcome, o.Message)
	}
	m, _ := f.Machine(id)
	if len(m.Smart) != 1 || m.Smart[0].Device != "/dev/sda" {
		t.Fatalf("machine view: %+v", m.Smart)
	}
	v, err := f.Smart(ctx, id, 7*24*time.Hour)
	if err != nil || len(v.Disks) != 1 || len(v.Disks[0].History) < 40 || v.Disks[0].MonitorID != mon.ID {
		t.Fatalf("smart view: %v %+v", err, v)
	}
	// Asleep or no longer seen: no reading for hours tells nothing.
	c.add(7 * time.Hour)
	f.Ingest(ctx, id, metricsAt(c.now(), 10))
	if o := judge(); o.Outcome != uptime.OutcomeInconclusive {
		t.Fatalf("stale: %s %s", o.Outcome, o.Message)
	}
	// Loaded again from the database after a restart of Farranest.
	f.ms[id].smart = nil
	if err := f.loadSmart(ctx); err != nil || len(f.ms[id].smart) != 1 || f.ms[id].smart[0].Counters["crc"] != 4 {
		t.Fatalf("reload: %v %+v", err, f.ms[id].smart)
	}
}
