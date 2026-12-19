package fleet

import (
	"context"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

func TestScrape(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "pve", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "m", LastSeen: c.now()})
	f.AttachPeer(ctx, id, nil)
	f.Ingest(ctx, id, metricsAt(c.now(), 10))
	// A disk the agent stopped seeing 7 hours ago, then the current one.
	f.IngestSmart(ctx, id, agentproto.SmartReport{At: c.now().Add(-7 * time.Hour).UnixMilli(), Disks: []agentproto.SmartDisk{nvmeDisk(0, 100)}})
	f.IngestSmart(ctx, id, agentproto.SmartReport{At: c.now().UnixMilli(), Disks: []agentproto.SmartDisk{ataDisk(0)}})
	f.IngestPackages(ctx, id, agentproto.PackagesReport{At: c.now().UnixMilli(), Manager: "apt",
		Pending: []agentproto.PendingPkg{{Name: "openssl", Security: true}, {Name: "curl"}}})
	runs := dailyRuns(c.now(), 3, 30*time.Minute)
	runs[2].Result = "failed"
	runs = append(runs, agentproto.JobRun{ID: "now", Start: c.now().UnixMilli(), Result: "running"})
	f.IngestJobs(ctx, id, agentproto.JobsReport{At: c.now().UnixMilli(), Jobs: []agentproto.Job{
		{ID: "systemd:restic.service", Kind: "backup", Title: "Restic (nas)", Runs: runs},
		{ID: "systemd:apt.service", Kind: "update", Title: "apt"}}})
	off, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "laptop", OS: "linux", Power: "intermittent", Approval: "approved", Fingerprint: "o",
		LastSeen: c.now().Add(-time.Hour), ByeAt: c.now().Add(-time.Hour), Latest: &agentproto.Metrics{CPU: agentproto.CPU{Pct: new(50.0)}}})
	f.PutDemoMachine(ctx, DemoMachine{Name: "stranger", Approval: "pending", Fingerprint: "p"})

	ms := f.Scrape(f.Engine.Views())
	if len(ms) != 2 {
		t.Fatalf("approved machines only: %+v", ms)
	}
	byID := map[int64]ScrapeMachine{ms[0].ID: ms[0], ms[1].ID: ms[1]}
	m := byID[id]
	if m.Status != "up" || !m.Reporting || m.Metrics == nil || *m.Metrics.CPU.Pct != 10 {
		t.Fatalf("running machine: %+v", m)
	}
	if len(m.Smart) != 1 || m.Smart[0].Device != "/dev/sda" {
		t.Fatalf("smart, without the disk not seen for 7 hours: %+v", m.Smart)
	}
	if p := m.Packages; p == nil || p.Pending != 2 || p.Security != 1 {
		t.Fatalf("packages: %+v", p)
	}
	if len(m.Backups) != 1 {
		t.Fatalf("backup jobs only: %+v", m.Backups)
	}
	b := m.Backups[0]
	if b.Plan != "Restic (nas)" || b.Last == nil || b.Last.Result != "failed" || b.LastOK == nil || b.LastOK.ID != runs[1].ID {
		t.Fatalf("last finished run and last good one, the running one ignored: %+v", b)
	}
	o := byID[off]
	if o.Status != "off" || o.Metrics != nil {
		t.Fatalf("a machine that is off publishes no old readings: %+v", o)
	}

	// The agent goes quiet: past 3 intervals the raw state is down while the
	// monitor hasn't confirmed it, so the visible status is degraded. Nothing
	// it reported before is current any more.
	c.add(2 * time.Minute)
	m = scrapeOne(t, f, id)
	if m.Status != "degraded" || m.Reporting || m.Metrics != nil || len(m.Smart) != 0 || len(m.Containers) != 0 {
		t.Fatalf("quiet agent: %+v", m)
	}

	// Reporting again, but its monitor is paused: state only.
	f.Ingest(ctx, id, metricsAt(c.now(), 20))
	if m = scrapeOne(t, f, id); !m.Reporting || m.Metrics == nil || len(m.Smart) != 1 {
		t.Fatalf("back: %+v", m)
	}
	if _, err := f.Engine.SetPaused(ctx, f.ms[id].monitorID, true); err != nil {
		t.Fatal(err)
	}
	if m = scrapeOne(t, f, id); m.Metrics != nil || len(m.Smart) != 0 {
		t.Fatalf("paused machine: %+v", m)
	}
}

func scrapeOne(t *testing.T, f *Fleet, id int64) ScrapeMachine {
	t.Helper()
	for _, m := range f.Scrape(f.Engine.Views()) {
		if m.ID == id {
			return m
		}
	}
	t.Fatalf("machine %d not scraped", id)
	return ScrapeMachine{}
}
