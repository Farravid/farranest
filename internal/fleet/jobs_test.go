package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/uptime"
)

// dailyRuns: n nightly runs at 05:00 that took `took`, the last one today.
func dailyRuns(now time.Time, n int, took time.Duration) []agentproto.JobRun {
	day := time.Date(now.Year(), now.Month(), now.Day(), 5, 0, 0, 0, now.Location())
	var out []agentproto.JobRun
	for i := n - 1; i >= 0; i-- {
		s := day.AddDate(0, 0, -i)
		out = append(out, agentproto.JobRun{ID: s.Format("0102"), Start: s.UnixMilli(), End: s.Add(took).UnixMilli(), Result: "ok",
			Restic: &agentproto.ResticStats{Snapshots: 2, AddedBytes: 6635}})
	}
	return out
}

func TestJobObservation(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.Local)
	job := func(runs []agentproto.JobRun) agentproto.Job {
		return agentproto.Job{ID: "systemd:restic-atlas.service", Kind: "backup", Title: "restic atlas", Runs: runs}
	}
	failed := dailyRuns(now, 10, 40*time.Minute)
	failed[9].Result, failed[9].Message = "failed", "exit-code: Fatal: unable to open repository"
	short := dailyRuns(now, 10, 40*time.Minute)
	short[9].End = short[9].Start + 3000
	gap := dailyRuns(now.AddDate(0, 0, -2), 10, 40*time.Minute) // nothing since two days ago
	running := dailyRuns(now, 10, 40*time.Minute)
	running[9].Start, running[9].End, running[9].Result = now.Add(-10*time.Minute).UnixMilli(), 0, "running"
	stuck := dailyRuns(now, 10, 40*time.Minute)
	stuck[9].Start, stuck[9].End, stuck[9].Result = now.Add(-3*time.Hour).UnixMilli(), 0, "running"
	afterFail := dailyRuns(now, 10, 40*time.Minute)
	afterFail[8].Result, afterFail[8].Message = "failed", "exit-code"
	afterFail[9].Start, afterFail[9].End, afterFail[9].Result = now.Add(-10*time.Minute).UnixMilli(), 0, "running"
	warn := dailyRuns(now, 10, 40*time.Minute)
	warn[9].Result, warn[9].Message = "warning", "WARNINGS: 1"
	// A nightly copy where two runs by hand made the gaps look like 9 h.
	run := func(ago time.Duration) agentproto.JobRun {
		return agentproto.JobRun{Start: now.Add(-ago).UnixMilli(), End: now.Add(-ago + 3*time.Minute).UnixMilli(), Result: "ok"}
	}
	byHand := []agentproto.JobRun{run(38 * time.Hour), run(38*time.Hour - 14*time.Minute), run(29 * time.Hour), run(14 * time.Hour)}
	hourly := dailyRuns(now, 1, time.Minute)
	for i := range hourly {
		hourly[i].Start, hourly[i].End = now.Add(-5*time.Hour).UnixMilli(), now.Add(-5*time.Hour+time.Minute).UnixMilli()
	}
	hourly = append([]agentproto.JobRun{{Start: hourly[0].Start - 2*3600_000, End: hourly[0].Start - 2*3600_000 + 60_000, Result: "ok"},
		{Start: hourly[0].Start - 3600_000, End: hourly[0].Start - 3600_000 + 60_000, Result: "ok"}}, hourly...)

	cases := []struct {
		name    string
		job     agentproto.Job
		upSince time.Time
		want    uptime.Outcome
		kind    string
		message string
	}{
		{"healthy", job(dailyRuns(now, 10, 40*time.Minute)), time.Time{}, uptime.OutcomeOK, "", "Fine 7 h ago · took 40 min · 6.5 KB added to its repositories"},
		{"failed", job(failed), time.Time{}, uptime.OutcomeFail, "job_failed", "Failed 7 h ago: exit-code: Fatal"},
		// Ended "well" in seconds when it usually takes 40 minutes.
		{"too short", job(short), time.Time{}, uptime.OutcomeDegraded, "job_short", "it may have backed up nothing"},
		// A task that found nothing to do is fine.
		{"short, not a backup", agentproto.Job{Kind: "task", Runs: short}, time.Time{}, uptime.OutcomeOK, "", "Fine"},
		// The failure notifications never show: the copy didn't run at all.
		{"overdue", job(gap), time.Time{}, uptime.OutcomeFail, "job_overdue", "it usually runs every 24 h"},
		{"running", job(running), time.Time{}, uptime.OutcomeOK, "", "Running for"},
		{"stuck", job(stuck), time.Time{}, uptime.OutcomeDegraded, "job_slow", "stuck"},
		// A new run doesn't clear the failure before it ends well.
		{"running after a failure", job(afterFail), time.Time{}, uptime.OutcomeFail, "job_failed", "The previous run failed"},
		{"warning", job(warn), time.Time{}, uptime.OutcomeDegraded, "job_warning", "WARNINGS: 1"},
		{"daily calendar, runs by hand", agentproto.Job{Schedule: "*-*-* 01:25", Runs: byHand}, time.Time{}, uptime.OutcomeOK, "", "Fine"},
		// orion of 2 dec: off for hours; the hourly timer runs a few minutes after it is back.
		{"machine was off", agentproto.Job{Runs: hourly}, now.Add(-5 * time.Minute), uptime.OutcomeOK, "", "Fine"},
		{"machine up long", agentproto.Job{Runs: hourly}, now.Add(-4 * time.Hour), uptime.OutcomeFail, "job_overdue", "every 1 h"},
		{"never ran", agentproto.Job{Next: now.Add(2 * time.Hour).UnixMilli()}, time.Time{}, uptime.OutcomeInconclusive, "", "in 2 h"},
		// Run at boot, by a folder or by hand: never late, and not having run is no news.
		{"boot, days ago", agentproto.Job{Schedule: "boot", Runs: gap}, time.Time{}, uptime.OutcomeOK, "", "Fine"},
		{"folder, weeks between runs", agentproto.Job{Schedule: "path /srv/drop/incoming", Runs: dailyRuns(now.AddDate(0, 0, -30), 3, time.Second)}, time.Time{}, uptime.OutcomeOK, "", "Fine"},
		{"by hand, never ran", agentproto.Job{Schedule: "manual"}, time.Time{}, uptime.OutcomeOK, "", "Has not run yet"},
		{"by hand, failed", agentproto.Job{Schedule: "manual", Runs: failed}, time.Time{}, uptime.OutcomeFail, "job_failed", "Failed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o := JobObservation(c.job, now, c.upSince)
			if o.Outcome != c.want || o.Kind != c.kind || !strings.Contains(o.Message, c.message) {
				t.Fatalf("%s %q: %q", o.Outcome, o.Kind, o.Message)
			}
		})
	}
}

func TestJobPeriod(t *testing.T) {
	now := time.Now()
	if p := JobPeriod(agentproto.Job{Runs: dailyRuns(now, 5, time.Minute)}); p != 24*time.Hour {
		t.Fatalf("daily: %s", p)
	}
	// A night the host was off doesn't change the period: the median does.
	runs := dailyRuns(now, 8, time.Minute)
	runs = append(runs[:3], runs[4:]...)
	if p := JobPeriod(agentproto.Job{Runs: runs}); p != 24*time.Hour {
		t.Fatalf("with a gap: %s", p)
	}
	one := dailyRuns(now, 1, time.Minute)
	if p := JobPeriod(agentproto.Job{Runs: one, Next: one[0].Start + 7*24*3600*1000}); p != 7*24*time.Hour {
		t.Fatalf("one run and the next one: %s", p)
	}
	for sch, want := range map[string]time.Duration{"*-*-* 01:35": 24 * time.Hour, "03:00": 24 * time.Hour, "daily": 24 * time.Hour,
		"Sun *-*-* 05:10": 7 * 24 * time.Hour, "sat 05:40": 7 * 24 * time.Hour, "Sunday 04:30": 7 * 24 * time.Hour,
		"Mon,Thu 04:00": 0, "*:0/5": 5 * time.Minute, "every 6h": 6 * time.Hour, "Sunx 04:00": 0} {
		if p := JobPeriod(agentproto.Job{Schedule: sch, Runs: one}); p != want {
			t.Errorf("%q: %s, want %s", sch, p, want)
		}
	}
	if p := JobPeriod(agentproto.Job{Runs: one}); p != 0 {
		t.Fatalf("unknown: %s", p)
	}
	for _, sch := range []string{"boot", "path /x", "PathChanged /var/lib/app/app.config.json", "PathModified /a; PathExists /b"} {
		if p := JobPeriod(agentproto.Job{Schedule: sch, Runs: dailyRuns(now, 5, time.Minute)}); p != 0 {
			t.Errorf("%q runs on an event, never late: %s", sch, p)
		}
	}
}

// A Proxmox or PBS job that comes without its schedule: runs started by hand
// must not pass for one.
func TestJobPeriodWithoutSchedule(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 1, 0, 0, 0, time.UTC)
	every := func(from time.Time, gap time.Duration, n int) (rs []agentproto.JobRun) {
		for i := range n {
			s := from.Add(time.Duration(i) * gap)
			rs = append(rs, agentproto.JobRun{Start: s.UnixMilli(), End: s.Add(30 * time.Second).UnixMilli(), Result: "ok"})
		}
		return rs
	}
	day := 24 * time.Hour
	burst := func(from time.Time) []agentproto.JobRun { return every(from, 3*time.Minute, 18) }
	join := slices.Concat[[]agentproto.JobRun]
	var twice []agentproto.JobRun // one job at 01:00 and another at 02:00, reported as one
	for i := range 40 {
		twice = append(twice, every(t0.Add(time.Duration(i)*day), time.Hour, 2)...)
	}
	twoHourly := every(t0, 2*time.Hour, 40)
	for i := range twoHourly { // each starts up to a minute late
		twoHourly[i].Start += int64(i*37%60) * 1000
	}
	for name, c := range map[string]struct {
		runs []agentproto.JobRun
		want time.Duration
	}{
		"a burst":                          {burst(t0), 0},
		"three bursts in a day":            {join(burst(t0), burst(t0.Add(3*time.Hour)), burst(t0.Add(6*time.Hour))), 0},
		"nightly, then a burst":            {join(every(t0, day, 5), burst(t0.Add(4*day+6*time.Hour))), day},
		"weekly, then a burst":             {join(every(t0, 7*day, 5), burst(t0.Add(30*day))), 7 * day},
		"two a night for weeks":            {twice, day},
		"hourly long ago, nightly, burst":  {join(every(t0, time.Hour, 30), every(t0.Add(3*day), day, 20), burst(t0.Add(22*day+6*time.Hour))), day},
		"hourly for less than a day":       {every(t0, time.Hour, 20), 0},
		"hourly":                           {every(t0, time.Hour, 30), time.Hour},
		"hourly, then off for three hours": {join(every(t0, time.Hour, 60), every(t0.Add(62*time.Hour), time.Hour, 5)), time.Hour},
		"every six hours":                  {every(t0, 6*time.Hour, 8), 6 * time.Hour},
	} {
		for _, src := range []string{"pve", "pbs"} {
			if p := JobPeriod(agentproto.Job{Source: src, Runs: c.runs}); p != c.want {
				t.Errorf("%s, %s: %s, want %s", src, name, p, c.want)
			}
		}
	}
	if p := JobPeriod(agentproto.Job{Source: "pve", Runs: twoHourly}); p < 119*time.Minute || p > 121*time.Minute {
		t.Errorf("every two hours, some seconds late: %s", p)
	}
	if p := JobPeriod(agentproto.Job{Source: "pve", Schedule: "*/1:00", Runs: every(t0, time.Hour, 5)}); p != time.Hour {
		t.Errorf("with its schedule every run counts: %s", p)
	}
	j := agentproto.Job{ID: "vzdump:201", Kind: "backup", Source: "pve", Runs: burst(t0)}
	if o := JobObservation(j, t0.Add(4*time.Hour), time.Time{}); o.Kind == "job_overdue" {
		t.Errorf("nobody has to start it again: %s", o.Message)
	}
}

func TestIntervalNext(t *testing.T) {
	now := time.Now()
	last := now.Add(-2 * time.Minute).UnixMilli()
	runs := []agentproto.JobRun{{Start: last - 5*60*1000}, {Start: last}}
	for sch, want := range map[string]int64{
		"every 5m": last + 5*60*1000, "every 1h": last + 3600*1000, "*:0/5": last + 5*60*1000, "*:00/10": last + 10*60*1000,
		"*-*-* *:0/5:00": last + 5*60*1000, "after 5m": 0, "*-*-* 03:00": 0, "every 1m": 0,
	} {
		if got := intervalNext(agentproto.Job{Schedule: sch, Runs: runs}, now); got != want {
			t.Errorf("%q: %d, want %d", sch, got, want)
		}
	}
	if got := intervalNext(agentproto.Job{Schedule: "every 5m"}, now); got != 0 {
		t.Errorf("no runs: %d", got)
	}
}

func TestHumanBytes(t *testing.T) {
	for in, want := range map[int64]string{512: "512 B", 6635: "6.5 KB", 1 << 30: "1 GB", 3*(1<<40) + (1 << 39): "3.5 TB"} {
		if got := HumanBytes(in); got != want {
			t.Fatalf("%d: %q, want %q", in, got, want)
		}
	}
}

func TestJobsIngestMonitorProbeAndHistory(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "pve", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "j", LastSeen: c.now()})
	f.AttachPeer(ctx, id, nil)
	f.Ingest(ctx, id, metricsAt(c.now(), 10))
	runs := dailyRuns(c.now(), 5, 40*time.Minute)
	report := func(rs []agentproto.JobRun) {
		f.IngestJobs(ctx, id, agentproto.JobsReport{At: c.now().UnixMilli(),
			Jobs: []agentproto.Job{{ID: "systemd:restic-atlas.service", Kind: "backup", Source: "systemd", Tool: "restic", Title: "Restic backup (atlas)", Unit: "restic-atlas.service", Runs: rs},
				{ID: "systemd:apt-daily-upgrade.service", Kind: "update", Source: "systemd", Tool: "apt", Title: "Daily apt upgrade"},
				{ID: "x", Kind: "other"}},
			Stores: []agentproto.BackupStore{{Kind: "pbs", Name: "main-store", Groups: []agentproto.BackupGroup{{Type: "vm", ID: "201", Count: 13}}}}})
	}
	report(runs)
	var mon uptime.View
	n := 0
	for _, v := range f.Engine.Views() {
		if v.Type == "job" && v.MachineID == id {
			n++
			if strings.Contains(v.Name, "atlas") {
				mon = v
			}
		}
	}
	if n != 2 || mon.Name != "pve · Restic backup (atlas)" {
		t.Fatalf("a monitor per backup or update job, none for other kinds: %d %+v", n, mon)
	}
	if p := mon.ParentIDs; len(p) != 1 || p[0] != f.ms[id].monitorID {
		t.Fatalf("the job depends on its machine: %v", p)
	}
	if o := f.probeJob(mon.Config); o.Outcome != uptime.OutcomeOK {
		t.Fatalf("%s %s", o.Outcome, o.Message)
	}
	b := f.Backups()
	if len(b.Jobs) != 1 || b.Jobs[0].Tool != "restic" || len(b.Jobs[0].Runs) != 5 || b.Jobs[0].PeriodSec != 86400 || len(b.Stores) != 1 {
		t.Fatalf("backups view: %+v", b)
	}
	if u := f.Jobs("update"); len(u) != 1 {
		t.Fatalf("update jobs: %+v", u)
	}

	// The agent's journal only goes back so far; the hub keeps what it saw.
	c.add(24 * time.Hour)
	report(dailyRuns(c.now(), 2, 40*time.Minute))
	jv, err := f.Job(ctx, b.Jobs[0].ID, 365*24*time.Hour)
	if err != nil || len(jv.Runs) != 6 {
		t.Fatalf("history kept: %d %v", len(jv.Runs), err)
	}
	// A restart of the hub reloads jobs, runs and stores.
	g := &Fleet{DB: f.DB, Hub: f.Hub, Engine: f.Engine, Log: f.Log, ms: map[int64]*mstate{}, now: f.now}
	if err := g.load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := g.loadJobs(ctx); err != nil {
		t.Fatal(err)
	}
	if js := g.ms[id].jobs; len(js) != 2 || len(g.ms[id].stores) != 1 {
		t.Fatalf("reloaded: %d jobs, %d stores", len(js), len(g.ms[id].stores))
	}

	// A report without a job (its timer was removed): it leaves the views and
	// its monitor stops judging instead of calling it late.
	c.add(5 * time.Minute)
	f.IngestJobs(ctx, id, agentproto.JobsReport{At: c.now().UnixMilli(), Jobs: []agentproto.Job{{ID: "systemd:apt-daily-upgrade.service", Kind: "update", Title: "Daily apt upgrade"}}})
	c.add(3 * 24 * time.Hour)
	f.Ingest(ctx, id, metricsAt(c.now(), 10))
	if o := f.probeJob(mon.Config); o.Outcome != uptime.OutcomeInconclusive {
		t.Fatalf("not reported: %s %s", o.Outcome, o.Message)
	}
	if b := f.Backups(); len(b.Jobs) != 0 {
		t.Fatalf("not reported, still listed: %+v", b.Jobs)
	}
	// Nor after a restart, before the agent reports again: it was judged
	// days late and its monitor went down.
	g = &Fleet{DB: f.DB, Hub: f.Hub, Engine: f.Engine, Log: f.Log, ms: map[int64]*mstate{}, now: f.now}
	if err := g.load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := g.loadJobs(ctx); err != nil {
		t.Fatal(err)
	}
	g.Ingest(ctx, id, metricsAt(c.now(), 10))
	if o := g.probeJob(mon.Config); o.Outcome != uptime.OutcomeInconclusive {
		t.Fatalf("not reported, after a restart: %s %s", o.Outcome, o.Message)
	}
	if u := g.Jobs("update"); len(u) != 1 {
		t.Fatalf("the reported job stays listed after a restart: %+v", u)
	}
	report(dailyRuns(c.now(), 2, 40*time.Minute))
	if b := f.Backups(); len(b.Jobs) != 1 {
		t.Fatalf("back in the report: %d", len(b.Jobs))
	}

	// The machine off: nothing to say about its jobs.
	f.Bye(ctx, id)
	if o := f.probeJob(mon.Config); o.Outcome != uptime.OutcomeInconclusive {
		t.Fatalf("off: %s", o.Outcome)
	}

	// Left out of the reports for 30 days: forgotten with its runs and monitor.
	c.add(31 * 24 * time.Hour)
	f.IngestJobs(ctx, id, agentproto.JobsReport{At: c.now().UnixMilli()})
	f.pruneJobs(ctx)
	var left int
	f.DB.QueryRow(`SELECT count(*) FROM jobs`).Scan(&left)
	if left != 0 || len(f.jobMonitors(id)) != 0 {
		t.Fatalf("forgotten: %d jobs, %d monitors", left, len(f.jobMonitors(id)))
	}
}

// An agent reports only when something changes: a monthly job, or a machine
// switched off, says nothing for more than 30 days and keeps its jobs.
func TestSilentMachineKeepsItsJobs(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "pve", OS: "linux", Power: "intermittent", Approval: "approved", Fingerprint: "q", LastSeen: c.now()})
	f.AttachPeer(ctx, id, nil)
	job := agentproto.Job{ID: "systemd:restic-atlas.service", Kind: "backup", Source: "systemd", Title: "Restic backup (atlas)", Runs: dailyRuns(c.now(), 3, time.Hour)}
	f.IngestJobs(ctx, id, agentproto.JobsReport{At: c.now().UnixMilli(), Jobs: []agentproto.Job{job}})
	c.add(31 * 24 * time.Hour)
	f.pruneJobs(ctx)
	if n := rowCount(t, f, `SELECT count(*) FROM jobs`); n != 1 || len(f.jobMonitors(id)) != 1 || rowCount(t, f, `SELECT count(*) FROM job_runs`) == 0 {
		t.Fatalf("forgot a job that was never removed: %d jobs, %d monitors", n, len(f.jobMonitors(id)))
	}
}

// The only job of a machine, gone: a restart of Farranest does not judge it late.
func TestOnlyJobGoneAcrossARestart(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "pve", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "o", LastSeen: c.now()})
	f.AttachPeer(ctx, id, nil)
	job := agentproto.Job{ID: "systemd:restic-atlas.service", Kind: "backup", Source: "systemd", Title: "Restic backup (atlas)", Runs: dailyRuns(c.now(), 5, time.Hour)}
	f.IngestJobs(ctx, id, agentproto.JobsReport{At: c.now().UnixMilli(), Jobs: []agentproto.Job{job}})
	var mon uptime.View
	for _, v := range f.jobMonitors(id) {
		mon = v
	}
	c.add(5 * time.Minute)
	f.IngestJobs(ctx, id, agentproto.JobsReport{At: c.now().UnixMilli()})
	c.add(3 * 24 * time.Hour)
	g := &Fleet{DB: f.DB, Hub: f.Hub, Engine: f.Engine, Log: f.Log, ms: map[int64]*mstate{}, now: f.now}
	if err := errors.Join(g.load(ctx), g.loadJobs(ctx)); err != nil {
		t.Fatal(err)
	}
	probe := func(want uptime.Outcome) {
		t.Helper()
		g.Ingest(ctx, id, metricsAt(c.now(), 10))
		if o := g.probeJob(mon.Config); o.Outcome != want {
			t.Fatalf("%s %s, want %s", o.Outcome, o.Message, want)
		}
	}
	probe(uptime.OutcomeInconclusive)
	// Back after a restart it is not late for the days it was away, and later it is.
	job.Runs = nil
	g.IngestJobs(ctx, id, agentproto.JobsReport{At: c.now().UnixMilli(), Jobs: []agentproto.Job{job}})
	if g.Ingest(ctx, id, metricsAt(c.now(), 10)); g.probeJob(mon.Config).Kind == "job_overdue" {
		t.Fatal("late as soon as it is back")
	}
	c.add(3 * 24 * time.Hour)
	probe(uptime.OutcomeFail)
}

func TestPackagesIngest(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "pve", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "p", LastSeen: c.now()})
	r := agentproto.PackagesReport{At: c.now().UnixMilli(), Manager: "apt", RebootRequired: true,
		Pending: []agentproto.PendingPkg{{Name: "libc6", From: "2.41-12+deb13u4", To: "2.41-12+deb13u5", Origin: "Debian:13.8/stable"},
			{Name: "openssl", From: "3.5.1-1", To: "3.5.1-1+deb13u1", Origin: "Debian-Security:13/stable-security", Security: true}},
		History: []agentproto.AptRun{{Start: c.now().Add(-48 * time.Hour).UnixMilli(), Command: "/usr/bin/unattended-upgrade", Upgraded: 3},
			{Start: c.now().Add(-time.Hour).UnixMilli(), Command: "apt-get -y dist-upgrade", Upgraded: 66}}}
	r.Kernel.Running, r.Kernel.Newest = "7.0.14-20-pve", "7.0.14-29-pve"
	f.IngestPackages(ctx, id, r)
	l := f.Packages()
	if len(l) != 1 || !l[0].Reported || l[0].Pending != 2 || l[0].Security != 1 || !l[0].RebootRequired || l[0].LastRun == nil || l[0].LastRun.Upgraded != 66 {
		t.Fatalf("list: %+v", l)
	}
	d, err := f.MachinePackages(ctx, id)
	if err != nil || len(d.History) != 2 || d.History[0].Upgraded != 66 || len(d.PendingPkgs) != 2 {
		t.Fatalf("detail: %+v %v", d, err)
	}
	// The next report has no history the hub didn't have: nothing is lost.
	r.History = nil
	f.IngestPackages(ctx, id, r)
	if d, _ = f.MachinePackages(ctx, id); len(d.History) != 2 {
		t.Fatalf("history kept: %d", len(d.History))
	}
	if _, err := f.MachinePackages(ctx, 999); err == nil {
		t.Fatal("unknown machine")
	}
}

// A timer with uneven gaps is not late while systemd holds its next run; a
// regular one is, even so.
func TestJobNotOverdueBeforeItsNextRun(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.Local) // a Sunday
	at := func(d time.Duration) agentproto.JobRun {
		s := now.Add(-d)
		return agentproto.JobRun{ID: s.String(), Start: s.UnixMilli(), End: s.Add(time.Minute).UnixMilli(), Result: "ok"}
	}
	day := 24 * time.Hour
	weekdays := []agentproto.JobRun{at(5*day + 9*time.Hour), at(4*day + 9*time.Hour), at(3*day + 9*time.Hour), at(2*day + 9*time.Hour)}
	byHand := []agentproto.JobRun{at(10*day + 30*time.Minute), at(10*day + 15*time.Minute), at(10 * day)}
	stale := []agentproto.JobRun{at(10*day + 6*time.Hour), at(10 * day)}
	firstRun := []agentproto.JobRun{{ID: "1", Start: now.Add(-4 * time.Hour).UnixMilli(), Result: "running"}}
	tomorrow := now.Add(15 * time.Hour).UnixMilli()
	for name, c := range map[string]struct {
		source, schedule string
		next             int64
		runs             []agentproto.JobRun
		overdue          bool
	}{
		"weekdays, on Sunday":           {"systemd", "Mon..Fri *-*-* 03:00:00", tomorrow, weekdays, false},
		"weekdays, just fired":          {"systemd", "Mon..Fri *-*-* 03:00:00", now.Add(-4 * time.Minute).UnixMilli(), weekdays, false},
		"weekdays, not reported since":  {"systemd", "Mon..Fri *-*-* 03:00:00", now.Add(-3 * time.Hour).UnixMilli(), weekdays, true},
		"every 1 h, long first run":     {"farranest", "every 1h", 0, firstRun, false},
		"monthly, tried by hand":        {"farranest", "*-*-01 03:00:00", now.Add(2 * day).UnixMilli(), byHand, false},
		"weekdays, its timer is off":    {"systemd", "Mon..Fri *-*-* 03:00:00", 0, weekdays, true},
		"daily, fires and never starts": {"systemd", "*-*-* 03:00:00", tomorrow, weekdays, true},
		"every 6 h, only two runs":      {"farranest", "every 6h", 0, stale, true},
		"not systemd's":                 {"pbs", "mon..fri 03:00", tomorrow, weekdays, true},
	} {
		o := JobObservation(agentproto.Job{Kind: "backup", Source: c.source, Schedule: c.schedule, Next: c.next, Runs: c.runs}, now, time.Time{})
		if (o.Kind == "job_overdue") != c.overdue {
			t.Errorf("%s: %s %q", name, o.Kind, o.Message)
		}
	}
}

// The journal of the machine only keeps a few days: what the hub saw before
// still counts, with the hub running or after a restart.
func TestJobRunsOutliveTheJournal(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "atlas", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "j", LastSeen: c.now()})
	f.AttachPeer(ctx, id, nil)
	booted := c.now().Add(-40 * 24 * time.Hour)
	var unread []string
	report := func(rs ...agentproto.JobRun) {
		mt := metricsAt(c.now(), 10)
		up := int64(c.now().Sub(booted).Seconds())
		mt.UptimeSeconds = &up
		f.Ingest(ctx, id, mt)
		f.IngestJobs(ctx, id, agentproto.JobsReport{At: c.now().UnixMilli(), Errors: unread, Jobs: []agentproto.Job{
			{ID: "systemd:restic.service", Kind: "backup", Source: "systemd", Title: "Weekly copy", Schedule: "Sun 05:10", Runs: rs}}})
	}
	at := func(ago time.Duration, id, result string) agentproto.JobRun {
		s := c.now().Add(-ago)
		r := agentproto.JobRun{ID: id, Start: s.UnixMilli(), Result: result}
		if result != "running" {
			r.End = s.Add(time.Minute).UnixMilli()
		}
		return r
	}
	probe := func(f *Fleet) uptime.Observation {
		for _, v := range f.jobMonitors(id) {
			return f.probeJob(v.Config)
		}
		t.Fatal("no monitor")
		return uptime.Observation{}
	}
	report(at(8*24*time.Hour, "a", "ok"), at(24*time.Hour, "b", "failed"))
	c.add(4 * 24 * time.Hour)
	report()
	if o := probe(f); o.Kind != "job_failed" {
		t.Fatalf("the failure left the journal: %s %q", o.Kind, o.Message)
	}
	// The same run reported again is updated, not repeated.
	report(at(time.Hour, "c", "running"))
	report(at(time.Hour, "c", "ok"))
	if rs := f.ms[id].jobs[0].Runs; len(rs) != 3 || rs[2].Result != "ok" {
		t.Fatalf("runs: %+v", rs)
	}
	// The journal forgot how a long copy began: it may still be running.
	report(at(time.Hour/2, "d", "running"))
	report()
	if o := probe(f); o.Outcome != uptime.OutcomeOK || !strings.Contains(o.Message, "Running") {
		t.Fatalf("still running: %s %q", o.Kind, o.Message)
	}
	// The power went out and that journal was lost: it failed, though not
	// before the agent can read everything.
	booted = c.now().Add(-10 * time.Minute)
	unread = []string{"a store it cannot read"}
	report()
	if o := probe(f); !strings.Contains(o.Message, "Running") {
		t.Fatalf("not everything read: %s %q", o.Kind, o.Message)
	}
	unread = nil
	report()
	if o := probe(f); o.Kind != "job_failed" || !strings.Contains(o.Message, "did not finish") {
		t.Fatalf("after a run nobody finished: %s %q", o.Kind, o.Message)
	}
	// Reported again after all.
	report(at(time.Hour/2, "d", "ok"))
	if o := probe(f); o.Outcome != uptime.OutcomeOK || len(f.ms[id].jobs[0].Runs) != 4 {
		t.Fatalf("reported again: %s %q", o.Kind, o.Message)
	}

	many := make([]agentproto.JobRun, jobMemoryRuns)
	for i := range many {
		many[i] = at(time.Duration(len(many)-i)*time.Minute, "m"+strconv.Itoa(i), "ok")
	}
	report(many...)
	g := &Fleet{DB: f.DB, Hub: f.Hub, Engine: f.Engine, Log: f.Log, ms: map[int64]*mstate{}, now: f.now}
	if err := g.load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := g.loadJobs(ctx); err != nil {
		t.Fatal(err)
	}
	for name, h := range map[string]*Fleet{"running": f, "restarted": g} {
		if rs := h.ms[id].jobs[0].Runs; len(rs) != jobMemoryRuns || rs[len(rs)-1].ID != many[len(many)-1].ID {
			t.Errorf("%s: %d runs in memory", name, len(rs))
		}
	}
}

// A task switched off is not late, nor is it the moment it is switched on
// again. What its last run said doesn't change.
func TestTaskSwitchedOffIsNotLate(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "atlas", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "j", LastSeen: c.now()})
	f.AttachPeer(ctx, id, nil)
	day := 24 * time.Hour
	often := dailyRuns(c.now(), 3, time.Minute)
	for i := range often {
		often[i].Start = c.now().Add(time.Duration(i-3) * 5 * time.Minute).UnixMilli()
		often[i].End = often[i].Start + 1000
	}
	often[2].Result = "failed"
	jobs := []agentproto.Job{
		{ID: "task:tidy", Kind: "task", Source: "farranest", Task: "tidy", Title: "Tidy", Schedule: "*-*-* 04:00:00", Runs: dailyRuns(c.now(), 5, time.Minute)},
		{ID: "task:often", Kind: "task", Source: "farranest", Task: "often", Title: "Often", Schedule: "every 5m", Runs: often}}
	set := func(on bool, ago time.Duration) {
		t.Helper()
		if _, err := f.DB.Exec(`DELETE FROM tasks`); err != nil {
			t.Fatal(err)
		}
		for _, j := range jobs {
			def, _ := json.Marshal(agentproto.TaskDef{Name: j.Task, Title: j.Title, Kind: "task", Schedule: j.Schedule, Enabled: on})
			if _, err := f.DB.Exec(`INSERT INTO tasks(machine_id,name,def,version,updated_by,updated_at) VALUES(?,?,?,1,'t',?)`, id, j.Task, string(def), c.now().Add(-ago).UnixMilli()); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.IngestJobs(ctx, id, agentproto.JobsReport{At: c.now().UnixMilli(), Jobs: jobs})
	c.add(20 * day)
	f.Ingest(ctx, id, metricsAt(c.now(), 10))
	for _, s := range []struct {
		name string
		on   bool
		ago  time.Duration
		kind string
	}{
		{"on for a month", true, 30 * day, "job_overdue"},
		{"switched off", false, 20 * day, ""},
		{"just switched on", true, time.Minute, ""},
		{"switched on two days ago", true, 2 * day, "job_overdue"},
	} {
		set(s.on, s.ago)
		for _, v := range f.jobMonitors(id) {
			if o := f.probeJob(v.Config); o.Kind != s.kind {
				t.Errorf("%s, %s: %q %q", v.Name, s.name, o.Kind, o.Message)
			}
		}
	}
}

// A timer stopped for days and started again is not late either, also after
// the hub restarts.
func TestTimerBackIsNotLate(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "atlas", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "j", LastSeen: c.now()})
	f.AttachPeer(ctx, id, nil)
	copyJob := agentproto.Job{ID: "systemd:copy.service", Kind: "backup", Source: "systemd", Title: "Copy", Schedule: "*-*-* 04:00:00", Runs: dailyRuns(c.now(), 5, time.Minute)}
	other := agentproto.Job{ID: "systemd:apt.service", Kind: "update", Source: "systemd", Title: "Apt"}
	report := func(js ...agentproto.Job) {
		f.Ingest(ctx, id, metricsAt(c.now(), 10))
		f.IngestJobs(ctx, id, agentproto.JobsReport{At: c.now().UnixMilli(), Jobs: js})
	}
	report(copyJob, other)
	report(other)
	c.add(15 * 24 * time.Hour)
	copyJob.Runs = nil
	report(copyJob, other)
	report(copyJob, other)
	g := &Fleet{DB: f.DB, Hub: f.Hub, Engine: f.Engine, Log: f.Log, ms: map[int64]*mstate{}, now: f.now}
	if err := g.load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := g.loadJobs(ctx); err != nil {
		t.Fatal(err)
	}
	judge := func(want string) {
		t.Helper()
		for name, h := range map[string]*Fleet{"running": f, "restarted": g} {
			h.Ingest(ctx, id, metricsAt(c.now(), 10))
			for _, v := range h.jobMonitors(id) {
				if strings.Contains(v.Name, "Copy") {
					if o := h.probeJob(v.Config); o.Kind != want {
						t.Errorf("%s: %q %q, want %q", name, o.Kind, o.Message, want)
					}
				}
			}
		}
	}
	judge("")
	c.add(2 * 24 * time.Hour)
	judge("job_overdue")
	// One reading of the timers that fails doesn't make it any less late.
	f.IngestJobs(ctx, id, agentproto.JobsReport{At: c.now().UnixMilli(), Errors: []string{"D-Bus"}})
	report(copyJob, other)
	g = f
	judge("job_overdue")
}
