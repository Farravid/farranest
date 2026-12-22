package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/uptime"
)

func helloFrom(f *Fleet, id int64, addrs ...agentproto.Addr) {
	f.onMessage(context.Background(), &conn{f: f, machine: id}, agentproto.Msg("hello", agentproto.Inventory{OS: "linux", Addrs: addrs}))
}

func rowCount(t *testing.T, f *Fleet, query string) (n int) {
	t.Helper()
	if err := f.DB.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// This host's agent, reinstalled, comes back with another key and the same id:
// the person's decision is about the fingerprint they saw.
func TestApprovalIsForTheFingerprintSeen(t *testing.T) {
	f, _ := newFleet(t)
	ctx := context.Background()
	first := handshake(t, f, newKey(), "", true)
	seen, _ := f.Machine(first.Machine)
	again := handshake(t, f, newKey(), "", true)
	now, _ := f.Machine(again.Machine)
	if now.ID != seen.ID || now.Fingerprint == seen.Fingerprint {
		t.Fatalf("machine %d %s, then %d %s: this test checks nothing", seen.ID, seen.Fingerprint, now.ID, now.Fingerprint)
	}
	if err := f.Approve(ctx, now.ID, seen.Fingerprint); !errors.Is(err, ErrMachineChanged) {
		t.Fatalf("approve: %v", err)
	}
	if err := f.Reject(ctx, now.ID, seen.Fingerprint); !errors.Is(err, ErrMachineChanged) {
		t.Fatalf("reject: %v", err)
	}
	if err := f.Reject(ctx, now.ID, now.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if err := f.Approve(ctx, now.ID, now.Fingerprint); err != nil {
		t.Fatal(err)
	}
}

// A pending machine that gives up its place takes its id with it, also the
// first time after an update, when the hub has no last id saved. The approval
// of the one that takes the place carries its own fingerprint.
func TestEvictedMachineIDIsNotReused(t *testing.T) {
	for _, upgraded := range []bool{false, true} {
		t.Run(fmt.Sprintf("upgraded %v", upgraded), func(t *testing.T) {
			f, c := newFleet(t)
			ctx := context.Background()
			inv := agentproto.Inventory{Hostname: "nas", OS: "linux"}
			var last int64
			for range maxPending {
				last, _ = knock(f, newKey(), inv)
			}
			c.add(pendingSilence + time.Minute)
			f.mu.Lock()
			for id, m := range f.ms {
				if id != last {
					m.knocked = c.now()
				}
			}
			f.mu.Unlock()
			if upgraded {
				f.DB.Exec(`DELETE FROM kv WHERE key='machines.last_id'`)
			}
			id, st := knock(f, newKey(), inv)
			if _, ok := f.Machine(last); ok || st.State != "pending" {
				t.Fatalf("machine %d was not evicted: %+v", last, st)
			}
			if id <= last {
				t.Fatalf("id %d after %d", id, last)
			}
			now, _ := f.Machine(id)
			items, _ := f.Review.List(ctx, false)
			_, act, err := f.Review.Get(ctx, items[0].ID)
			if err != nil || !strings.Contains(string(act.Data), now.Fingerprint) {
				t.Fatalf("the approval does not carry the fingerprint: %v %+v", err, act)
			}
		})
	}
}

// The one silent longest leaves first, trying again renews the place, and a
// restart of Farranest does not count as silence.
func TestEvictionOrder(t *testing.T) {
	f, c := newFleet(t)
	inv := agentproto.Inventory{Hostname: "x", OS: "linux"}
	first := newKey()
	ids := []int64{}
	for i := range maxPending {
		k := newKey()
		if i == 0 {
			k = first
		}
		id, _ := knock(f, k, inv)
		ids = append(ids, id)
		c.add(time.Second)
	}
	c.add(pendingSilence)
	knock(f, first, inv)
	if _, st := knock(f, newKey(), inv); st.State != "pending" {
		t.Fatalf("no place freed: %+v", st)
	}
	if _, ok := f.Machine(ids[1]); ok {
		t.Fatal("the machine silent longest is still there")
	}
	for _, id := range []int64{ids[0], ids[2]} {
		if _, ok := f.Machine(id); !ok {
			t.Fatalf("machine %d lost its place", id)
		}
	}

	f2 := &Fleet{DB: f.DB, Hub: f.Hub, now: c.now, ms: map[int64]*mstate{}}
	if err := f2.load(context.Background()); err != nil {
		t.Fatal(err)
	}
	f2.mu.Lock()
	defer f2.mu.Unlock()
	if f2.evictPendingLocked(context.Background()) {
		t.Fatal("a machine lost its place because Farranest restarted")
	}
}

func TestEvictionsDoNotFillReview(t *testing.T) {
	f, c := newFleet(t)
	inv := agentproto.Inventory{Hostname: "x", OS: "linux"}
	for range 3 * maxPending {
		knock(f, newKey(), inv)
		c.add(time.Minute)
	}
	if n := rowCount(t, f, `SELECT count(*) FROM review_items`); n > maxPending+1 {
		t.Fatalf("%d review items for %d places", n, maxPending)
	}
}

func TestInvisibleCharactersDontMakeAnotherName(t *testing.T) {
	for _, r := range "\u034f\ufe0f\u3164\u2800\u115f\uffa0\u200b\u202e\U000e0100" {
		if got := cleanText("n" + string(r) + "as"); got != "nas" {
			t.Errorf("%U kept: %q", r, got)
		}
	}
	if got := cleanText("s\u00e4ule 居間"); got != "s\u00e4ule 居間" {
		t.Errorf("visible text changed: %q", got)
	}
}

func TestInventoryCaps(t *testing.T) {
	f, _ := newFleet(t)
	id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "a"})
	inv := agentproto.Inventory{OS: "linux"}
	for i := range maxAddrs + 50 {
		inv.Addrs = append(inv.Addrs, agentproto.Addr{Iface: strings.Repeat("e", 500), CIDR: fmt.Sprintf("10.0.%d.%d/16", i/250, i%250)})
		inv.Features = append(inv.Features, strings.Repeat("f", 500))
	}
	f.onMessage(context.Background(), &conn{f: f, machine: id}, agentproto.Msg("hello", inv))
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.ms[id]
	if len(m.addrs) != maxAddrs || len(m.features) != maxFeatures || len(m.addrs[0].Iface) != maxInventoryText || len(m.features[0]) != maxInventoryText {
		t.Fatalf("%d addresses, %d features", len(m.addrs), len(m.features))
	}
}

// Every kind of monitor counts towards the machine's cap.
func TestMonitorCapCoversEveryKind(t *testing.T) {
	f, _ := newFleet(t)
	ctx := context.Background()
	id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "a"})
	f.SetContainers(ctx, id, containersNamed("a", maxReported))
	f.SetContainers(ctx, id, containersNamed("b", maxReported))
	if n := countMonitors(f, id); n != maxMachineMonitors {
		t.Fatalf("%d monitors before the test", n)
	}
	f.IngestSmart(ctx, id, agentproto.SmartReport{Disks: []agentproto.SmartDisk{{ID: "d1", Device: "/dev/sda"}}})
	if n := countMonitors(f, id); n != maxMachineMonitors {
		t.Fatalf("SMART: %d monitors", n)
	}
	f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: []agentproto.Job{{ID: "j1", Kind: "backup"}}})
	if n := countMonitors(f, id); n != maxMachineMonitors {
		t.Fatalf("jobs: %d monitors", n)
	}
	f.Ingest(ctx, id, agentproto.Metrics{Disks: []agentproto.Disk{{Mount: "/", TotalBytes: 1 << 40}}})
	if n := countMonitors(f, id); n != maxMachineMonitors {
		t.Fatalf("thresholds: %d monitors", n)
	}
}

// What a cut list lacks is not gone or healthy.
func TestCutReportsProveNothing(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "a"})
	target := uptime.Config{Type: "docker", Target: "web", MachineID: id}
	full := containersNamed("a", maxReported)
	f.Ingest(ctx, id, agentproto.Metrics{})
	f.SetContainers(ctx, id, append(full, agentproto.Container{Name: "web", State: "running"}))
	if o := f.probeRemoteContainer(target); o.Outcome != uptime.OutcomeInconclusive {
		t.Fatalf("cut container: %+v", o)
	}
	f.SetContainers(ctx, id, full[:10])
	if o := f.probeRemoteContainer(target); o.Outcome == uptime.OutcomeInconclusive {
		t.Fatalf("container missing from a whole list: %+v", o)
	}

	units := make([]agentproto.Unit, maxReported+1)
	for i := range units {
		units[i] = agentproto.Unit{Name: fmt.Sprintf("u%d.service", i), ActiveState: "active"}
	}
	units[maxReported].ActiveState = "failed"
	f.SetUnits(ctx, id, units)
	if o := f.probeUnits(uptime.Config{MachineID: id}); o.Outcome != uptime.OutcomeInconclusive {
		t.Fatalf("cut units: %+v", o)
	}
	units[0].ActiveState = "failed"
	f.SetUnits(ctx, id, units)
	if o := f.probeUnits(uptime.Config{MachineID: id}); o.Outcome != uptime.OutcomeFail {
		t.Fatalf("a failed unit within the cut: %+v", o)
	}

	job := func(i int) agentproto.Job { return agentproto.Job{ID: fmt.Sprintf("job-%d", i), Kind: "backup"} }
	gone := func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		m := f.ms[id]
		i := slices.IndexFunc(m.jobs, func(j *jobState) bool { return j.ID == "job-0" })
		return m.jobs[i].gone(m)
	}
	f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: []agentproto.Job{job(0)}})
	many := make([]agentproto.Job, maxReported)
	for i := range many {
		many[i] = job(i + 1)
	}
	c.add(time.Minute)
	f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: many})
	if gone() {
		t.Fatal("a job past the cut counts as gone")
	}
	f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: many[:5]})
	if !gone() {
		t.Fatal("a job missing from a whole report is still there")
	}
}

// The claimer was there before the real owner of the address, which is then the
// one marked as contested: neither answers for it, and once the claimer has been
// off for long, the owner does.
func TestFirstToClaimIsNotTheOwner(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	claimer := approved(t, f, DemoMachine{Name: "claimer", Fingerprint: "a", Power: "intermittent"})
	helloFrom(f, claimer, nasAddr)
	nas := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "b"})
	helloFrom(f, nas, nasAddr)
	if !contestedOf(f, nas)[0] {
		t.Fatal("the test needs the owner to be the contested one")
	}
	neither := func(when string) {
		t.Helper()
		if got, disputed := f.MachineMonitorAt(ctx, "192.0.2.10"); got != 0 || !disputed {
			t.Fatalf("%s: monitor %d, disputed %v", when, got, disputed)
		}
	}
	neither("both on")
	f.Bye(ctx, claimer)
	neither("the claimer said goodbye")
	c.add(addrHold)
	f.Ingest(ctx, nas, metricsAt(c.now(), 10))
	neither("the claimer is off and the owner has not reported its addresses since")
	helloFrom(f, nas, nasAddr)
	if got, _ := f.MachineMonitorAt(ctx, "192.0.2.10"); got != f.ensureMonitor(ctx, nas) {
		t.Fatalf("monitor %d, want the one of the machine that is on", got)
	}
}

// A job past the cut has no one to judge it, so the failure of its unit counts
// among the units.
func TestUnitOfJobPastTheCut(t *testing.T) {
	f, _ := newFleet(t)
	ctx := context.Background()
	id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "a"})
	f.Ingest(ctx, id, agentproto.Metrics{})
	f.SetUnits(ctx, id, []agentproto.Unit{{Name: "copy.service", ActiveState: "failed"}})
	copyJob := agentproto.Job{ID: "copy", Kind: "backup", Unit: "copy.service"}
	f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: []agentproto.Job{copyJob}})
	if o := f.probeUnits(uptime.Config{MachineID: id}); o.Outcome != uptime.OutcomeOK {
		t.Fatalf("its own monitor judges the job: %+v", o)
	}
	f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: jobsNamed("job", maxReported)})
	if o := f.probeUnits(uptime.Config{MachineID: id}); o.Outcome != uptime.OutcomeFail {
		t.Fatalf("no one tells that the unit failed: %+v", o)
	}
}

func jobsNamed(prefix string, n int) []agentproto.Job {
	out := make([]agentproto.Job, n)
	for i := range out {
		out[i] = agentproto.Job{ID: fmt.Sprintf("%s-%d", prefix, i), Kind: "update"}
	}
	return out
}

// Being past the cut survives a restart of the hub, and however long it lasts
// the job keeps its history and its monitor. One that was already gone is not
// brought back by a cut report.
func TestJobPastTheCutIsKept(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "a", Power: "always"})
	f.AttachPeer(ctx, id, nil)
	job := func(name string) agentproto.Job {
		return agentproto.Job{ID: name, Kind: "backup", Schedule: "*-*-* 04:00:00", Runs: []agentproto.JobRun{{ID: name + "-1", Start: c.now().UnixMilli(), End: c.now().UnixMilli() + 1, Result: "ok"}}}
	}
	find := func(f *Fleet, name string) *jobState {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, j := range f.ms[id].jobs {
			if j.ID == name {
				k := *j
				if k.gone(f.ms[id]) {
					k.gen = -1
				}
				return &k
			}
		}
		return nil
	}
	restart := func() *Fleet {
		t.Helper()
		g := &Fleet{DB: f.DB, Hub: f.Hub, Engine: f.Engine, Log: f.Log, ms: map[int64]*mstate{}, now: f.now}
		if err := g.load(ctx); err != nil {
			t.Fatal(err)
		}
		if err := g.loadJobs(ctx); err != nil {
			t.Fatal(err)
		}
		return g
	}

	copyJob := job("copy")
	f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: []agentproto.Job{copyJob, job("removed")}})
	c.add(time.Minute)
	f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: []agentproto.Job{copyJob}})
	many := jobsNamed("job", maxReported)
	c.add(time.Minute)
	f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: many})
	c.add(20 * 24 * time.Hour)
	f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: many})

	f = restart()
	f.Ingest(ctx, id, metricsAt(c.now(), 10))
	j := find(f, "copy")
	if j.gen == -1 || !j.pastCut || len(j.Runs) != 1 {
		t.Fatalf("after a restart: %+v", j)
	}
	if o := f.probeJob(uptime.Config{MachineID: id, Target: fmt.Sprint(j.dbID)}); o.Outcome != uptime.OutcomeInconclusive {
		t.Fatalf("judged by what it said weeks ago: %+v", o)
	}
	if find(f, "removed").gen != -1 {
		t.Fatal("a cut report brought back a job that was gone")
	}

	if find(f, "job-0").pastCut {
		t.Fatal("a job within the cut counts as past it after a restart")
	}

	for range 2 {
		c.add(20 * 24 * time.Hour)
		f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: many})
	}
	f.pruneJobs(ctx)
	if find(f, "copy") == nil || rowCount(t, f, `SELECT count(*) FROM job_runs WHERE run_id='copy-1'`) != 1 {
		t.Fatal("a job past the cut was forgotten with its history")
	}
	if find(f, "removed") != nil {
		t.Fatal("a job gone for a month is still there")
	}

	f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: []agentproto.Job{copyJob}})
	if j := find(restart(), "copy"); j.pastCut || !j.back.IsZero() {
		t.Fatalf("reported again: %+v", j)
	}
}

// Neither the runs nor the jobs that a cut report leaves out are judged by
// their absence.
func TestCutReportsFailNoRunAndLoseNoJob(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "a", Power: "always"})
	f.AttachPeer(ctx, id, nil)
	booted := c.now().Add(-48 * time.Hour)
	copyJob := agentproto.Job{ID: "copy", Kind: "backup", Source: "systemd", Title: "Copy", Schedule: "*-*-* 04:00:00"}
	send := func(js ...agentproto.Job) {
		t.Helper()
		mt := metricsAt(c.now(), 10)
		up := int64(c.now().Sub(booted).Seconds())
		mt.UptimeSeconds = &up
		f.Ingest(ctx, id, mt)
		b, _ := json.Marshal(agentproto.JobsReport{Jobs: js})
		var r agentproto.JobsReport
		if err := decodeReport(b, &r); err != nil {
			t.Fatal(err)
		}
		f.IngestJobs(ctx, id, r)
	}
	stored := func() jobState {
		f.mu.Lock()
		defer f.mu.Unlock()
		i := slices.IndexFunc(f.ms[id].jobs, func(j *jobState) bool { return j.ID == copyJob.ID })
		return *f.ms[id].jobs[i]
	}
	probe := func() uptime.Observation {
		return f.probeJob(uptime.Config{MachineID: id, Target: fmt.Sprint(stored().dbID)})
	}
	result := func() string {
		var data string
		f.DB.QueryRow(`SELECT data FROM job_runs WHERE run_id='long'`).Scan(&data)
		var r agentproto.JobRun
		json.Unmarshal([]byte(data), &r)
		return r.Result
	}

	copyJob.Runs = []agentproto.JobRun{{ID: "long", Start: c.now().Add(-time.Hour).UnixMilli(), Result: "running"}}
	send(copyJob)
	booted = c.now().Add(-50 * time.Minute)
	runs := make([]agentproto.JobRun, maxRuns)
	for i := range runs {
		s := c.now().Add(time.Duration(i-maxRuns) * time.Second)
		runs[i] = agentproto.JobRun{ID: fmt.Sprintf("r%d", i), Start: s.UnixMilli(), End: s.UnixMilli() + 1, Result: "ok"}
	}
	copyJob.Runs = append(copyJob.Runs, runs...)
	send(copyJob)
	if r := result(); r != "running" {
		t.Fatalf("a run past the cut is given as %q", r)
	}
	if rs := stored().Runs; rs[len(rs)-1].ID != runs[maxRuns-1].ID {
		t.Fatalf("the cut lost the last run: %+v", rs[len(rs)-1])
	}

	many := make([]agentproto.Job, maxReported, maxReported+1)
	for i := range many {
		many[i] = agentproto.Job{ID: fmt.Sprintf("job-%d", i), Kind: "update"}
	}
	c.add(4 * 24 * time.Hour)
	send(append(many, copyJob)...)
	if o := probe(); o.Outcome != uptime.OutcomeInconclusive {
		t.Fatalf("judged by what it said days ago: %+v", o)
	}
	send(copyJob)
	if j := stored(); !j.back.IsZero() || j.pastCut {
		t.Fatalf("a job that was past the cut came back from being gone: %+v", j.back)
	}
	if o := probe(); o.Kind != "job_overdue" {
		t.Fatalf("reported again and late: %+v", o)
	}
}

func TestReportTextsAndNestedLists(t *testing.T) {
	big := strings.Repeat("x", 1<<20)
	in := agentproto.JobsReport{
		Stores: make([]agentproto.BackupStore, maxReported+1),
		Jobs:   []agentproto.Job{{ID: big, Title: "web\u202e\n\x1bup", Runs: make([]agentproto.JobRun, 600)}},
		Errors: []string{big, "one\ntwo"},
	}
	in.Jobs[0].Runs[599].Message = strings.Repeat("\u00df", 1<<19)
	b, _ := json.Marshal(in)
	var out agentproto.JobsReport
	if err := decodeReport(b, &out); err != nil {
		t.Fatal(err)
	}
	j := out.Jobs[0]
	if len(out.Stores) != maxReported || len(j.Runs) != maxRuns || len(j.ID) != maxReportName || j.Title != "webup" ||
		j.Runs[maxRuns-1].Message != strings.Repeat("\u00df", maxReportText/2) || len(out.Errors[0]) != maxReportText || out.Errors[1] != "one\ntwo" {
		t.Fatalf("stores %d, runs %d, id %d, title %q, message %d, errors %d", len(out.Stores), len(j.Runs), len(j.ID), j.Title, len(j.Runs[maxRuns-1].Message), len(out.Errors[0]))
	}

	labels := map[string]string{}
	for i := range maxReportMap + 10 {
		labels[fmt.Sprintf("l%d", i)] = "v"
	}
	b, _ = json.Marshal([]agentproto.Container{{Name: "web\n", Labels: labels, ComposeProject: &big}})
	var cts []agentproto.Container
	if err := decodeReport(b, &cts); err != nil {
		t.Fatal(err)
	}
	if ct := cts[0]; ct.Name != "web" || len(ct.Labels) != maxReportMap || len(*ct.ComposeProject) != maxReportName {
		t.Fatalf("container %q with %d labels", ct.Name, len(ct.Labels))
	}

	var pk agentproto.PackagesReport
	b, _ = json.Marshal(agentproto.PackagesReport{Pending: make([]agentproto.PendingPkg, 10_001), History: make([]agentproto.AptRun, maxReported+1)})
	if err := decodeReport(b, &pk); err != nil || len(pk.Pending) != 10_000 || len(pk.History) != maxReported {
		t.Fatalf("%v: %d pending, %d in the history", err, len(pk.Pending), len(pk.History))
	}

	bomb := []byte("[" + strings.Repeat("null,", maxReportCommas+1) + "null]")
	if err := decodeReport(bomb, &cts); err == nil {
		t.Fatal("8 MiB of nulls were decoded")
	}
}

func TestSmartHistoryKeepsSpacedReadings(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "a"})
	at := c.now().UnixMilli()
	read := func(offset time.Duration) {
		f.IngestSmart(ctx, id, agentproto.SmartReport{At: at + offset.Milliseconds(), Disks: []agentproto.SmartDisk{{ID: "d1", Device: "/dev/sda"}}})
	}
	for i := range 50 {
		read(time.Duration(i) * time.Millisecond)
		read(-time.Duration(i) * time.Hour)
	}
	if n := rowCount(t, f, `SELECT count(*) FROM smart_history`); n != 1 {
		t.Fatalf("%d rows for readings at the same time", n)
	}
	c.add(10 * time.Minute)
	read(5 * time.Minute)
	if n := rowCount(t, f, `SELECT count(*) FROM smart_history`); n != 2 {
		t.Fatalf("%d rows, want the reading 5 minutes later too", n)
	}
}

func TestSamplesInMemoryAreCapped(t *testing.T) {
	f, _ := newFleet(t)
	id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "a"})
	v := map[string]float64{}
	for i := range 1000 {
		v[fmt.Sprint(i)] = 1
	}
	f.mu.Lock()
	for range maxSampleValues/1000 + 50 {
		f.ms[id].samples = append(f.ms[id].samples, sample{f.clock(), v})
	}
	f.mu.Unlock()
	f.Ingest(context.Background(), id, agentproto.Metrics{})
	f.mu.Lock()
	defer f.mu.Unlock()
	if n := len(f.ms[id].samples); n > maxSampleValues/1000+1 || n < maxSampleValues/1000-1 {
		t.Fatalf("%d samples kept", n)
	}
}

// --- addresses ---

var (
	nasAddr   = agentproto.Addr{Iface: "eth0", CIDR: "192.0.2.10/24", MAC: "00:00:5e:00:53:10"}
	otherAddr = agentproto.Addr{Iface: "eth0", CIDR: "192.0.2.20/24", MAC: "00:00:5e:00:53:20"}
)

func contestedOf(f *Fleet, id int64) (out []bool) {
	m, _ := f.Machine(id)
	for _, a := range m.Addrs {
		out = append(out, a.Contested)
	}
	return out
}

// Saying goodbye does not give the address away, and a connection that is
// half closed does not keep it.
func TestAddressIsHeldAfterGoodbye(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	claimer := approved(t, f, DemoMachine{Name: "claimer", Fingerprint: "a"})
	nas := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "b"})
	helloFrom(f, nas, nasAddr)
	f.Bye(ctx, nas)
	c.add(time.Minute)
	helloFrom(f, claimer, nasAddr)
	if !contestedOf(f, claimer)[0] {
		t.Fatal("the address changed hands a minute after the goodbye")
	}
	if got, disputed := f.MachineMonitorAt(ctx, "192.0.2.10"); got != 0 || !disputed {
		t.Fatalf("monitor %d answers for a disputed address, disputed %v", got, disputed)
	}
	for _, n := range f.Named() {
		if n.ID == claimer && len(n.MACs) > 0 {
			t.Fatalf("the claimer identifies its guest with %v", n.MACs)
		}
	}

	f.mu.Lock()
	f.ms[nas].peer, f.ms[nas].byeAt = &conn{}, time.Time{}
	f.mu.Unlock()
	c.add(addrHold)
	helloFrom(f, claimer, nasAddr)
	if contestedOf(f, claimer)[0] {
		t.Fatal("a machine silent for longer than addrHold still holds its address")
	}

	// Back on, the machine keeps what it had. Two now report it: neither
	// answers for what is behind it.
	helloFrom(f, nas, nasAddr)
	if contestedOf(f, nas)[0] {
		t.Fatal("the machine lost its address while it was off")
	}
	if got, disputed := f.MachineMonitorAt(ctx, "192.0.2.10"); got != 0 || !disputed {
		t.Fatalf("monitor %d, disputed %v", got, disputed)
	}
	// One of them off for good: the one that is on.
	c.add(addrHold)
	helloFrom(f, nas, nasAddr)
	if got, _ := f.MachineMonitorAt(ctx, "192.0.2.10"); got != f.ensureMonitor(ctx, nas) {
		t.Fatalf("monitor %d, want the one of the machine that is on", got)
	}
	// The only one with an address answers for it, however long it is off.
	helloFrom(f, claimer, otherAddr)
	c.add(24 * time.Hour)
	if got, _ := f.MachineMonitorAt(ctx, "192.0.2.20"); got != f.ensureMonitor(ctx, claimer) {
		t.Fatalf("monitor %d, want the one of the machine that is off", got)
	}
}

// A cloned VM has the MAC address of the original and an IP of its own, and two
// systems with the same IP have a card each. What only one of them reports is
// its own; what both do, neither's.
func TestIPAndMACAreDisputedApart(t *testing.T) {
	ctx := context.Background()
	parent := func(t *testing.T, f *Fleet, ip string, want int64, wantDisputed bool) {
		t.Helper()
		if want != 0 {
			want = f.ensureMonitor(ctx, want)
		}
		if got, disputed := f.MachineMonitorAt(ctx, ip); got != want || disputed != wantDisputed {
			t.Fatalf("%s: monitor %d, disputed %v; want %d, %v", ip, got, disputed, want, wantDisputed)
		}
	}
	macs := func(f *Fleet, id int64) string {
		for _, n := range f.Named() {
			if n.ID == id {
				return fmt.Sprint(n.MACs, n.ContestedMACs)
			}
		}
		return ""
	}
	two := func(t *testing.T, second agentproto.Addr) (f *Fleet, c *clock, nas, other int64) {
		f, c = newFleet(t)
		nas = approved(t, f, DemoMachine{Name: "nas", Fingerprint: "a"})
		helloFrom(f, nas, nasAddr)
		other = approved(t, f, DemoMachine{Name: "other", Fingerprint: "b"})
		for range 2 { // the mark stays in the next report
			helloFrom(f, other, second)
		}
		return f, c, nas, other
	}
	t.Run("same MAC", func(t *testing.T) {
		clone := agentproto.Addr{Iface: "eth0", CIDR: otherAddr.CIDR, MAC: nasAddr.MAC}
		f, c, nas, other := two(t, clone)
		parent(t, f, "192.0.2.20", other, false)
		parent(t, f, "192.0.2.10", nas, false)
		if got := macs(f, other); got != fmt.Sprint([]string(nil), []string{nasAddr.MAC}) {
			t.Fatalf("the clone identifies its guest with %s", got)
		}
		var text string
		f.DB.QueryRow(`SELECT summary FROM audit WHERE action='machine.addr_dispute'`).Scan(&text)
		if !strings.Contains(text, nasAddr.MAC+" (nas)") {
			t.Fatalf("the audit log blames another address: %q", text)
		}
		c.add(addrHold)
		parent(t, f, "192.0.2.20", other, false) // off: its services are off, not down
	})
	// The links with Proxmox guests accept a MAC address in any form.
	for _, mac := range []string{"00-00-5E-00-53-10", "0000.5e00.5310", " 00:00:5e:00:53:10 "} {
		t.Run("same MAC as "+mac, func(t *testing.T) {
			f, _, _, other := two(t, agentproto.Addr{Iface: "eth0", CIDR: otherAddr.CIDR, MAC: mac})
			if got := macs(f, other); got != fmt.Sprint([]string(nil), []string{strings.TrimSpace(mac)}) {
				t.Fatalf("the claimer identifies its guest with %s", got)
			}
			if n := rowCount(t, f, `SELECT count(*) FROM audit WHERE action='machine.addr_dispute'`); n != 1 {
				t.Fatalf("%d disputes in the audit log, want 1", n)
			}
		})
	}
	t.Run("same IP", func(t *testing.T) {
		f, c, nas, other := two(t, agentproto.Addr{Iface: "eth0", CIDR: nasAddr.CIDR, MAC: otherAddr.MAC})
		if got := macs(f, other); got != fmt.Sprint([]string{otherAddr.MAC}, []string(nil)) {
			t.Fatalf("MACs %s", got)
		}
		parent(t, f, "192.0.2.10", 0, true)
		c.add(addrHold)
		parent(t, f, "192.0.2.10", nas, false) // both off: the claimer silences nothing
		// The card is held by the one that reported it first, though its IP is not.
		third := approved(t, f, DemoMachine{Name: "third", Fingerprint: "c"})
		helloFrom(f, nas, nasAddr)
		helloFrom(f, other, agentproto.Addr{Iface: "eth0", CIDR: nasAddr.CIDR, MAC: otherAddr.MAC})
		helloFrom(f, third, agentproto.Addr{Iface: "eth0", CIDR: "192.0.2.30/24", MAC: otherAddr.MAC})
		if got := macs(f, third); got != fmt.Sprint([]string(nil), []string{otherAddr.MAC}) {
			t.Fatalf("the third machine took the card: %s", got)
		}
	})
	t.Run("both", func(t *testing.T) {
		f, _, nas, other := two(t, nasAddr)
		parent(t, f, "192.0.2.10", 0, true)
		if got := macs(f, other); got != fmt.Sprint([]string(nil), []string{nasAddr.MAC}) {
			t.Fatalf("MACs %s", got)
		}
		// Stored before the two were told apart, and what an agent says of itself.
		f.mu.Lock()
		f.ms[other].addrs[0].ContestedPart = ""
		f.mu.Unlock()
		said := nasAddr
		said.ContestedPart = "ip"
		helloFrom(f, nas, nasAddr)
		helloFrom(f, other, said)
		parent(t, f, "192.0.2.10", 0, true)
		if got := macs(f, other); got != fmt.Sprint([]string(nil), []string{nasAddr.MAC}) {
			t.Fatalf("MACs %s", got)
		}
		// The holder changes its card, or its IP: the claimer has no right to
		// what stays the same.
		helloFrom(f, nas, agentproto.Addr{Iface: "eth0", CIDR: nasAddr.CIDR, MAC: otherAddr.MAC}, agentproto.Addr{Iface: "eth0", CIDR: otherAddr.CIDR, MAC: nasAddr.MAC})
		if got := contestedOf(f, nas); got[0] || got[1] {
			t.Fatalf("contested %v: the claimer took the holder's address", got)
		}
	})
}

func TestAddressDisputesAreAuditedOnce(t *testing.T) {
	f, _ := newFleet(t)
	claimer := approved(t, f, DemoMachine{Name: "claimer", Fingerprint: "a"})
	nas := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "b"})
	helloFrom(f, nas, nasAddr)
	if n := rowCount(t, f, `SELECT count(*) FROM audit WHERE action='machine.addr_dispute'`); n != 0 {
		t.Fatalf("%d disputes without any", n)
	}
	for range 5 {
		helloFrom(f, claimer, nasAddr, otherAddr)
		helloFrom(f, claimer, otherAddr)
	}
	var text string
	f.DB.QueryRow(`SELECT summary FROM audit WHERE action='machine.addr_dispute'`).Scan(&text)
	if n := rowCount(t, f, `SELECT count(*) FROM audit WHERE action='machine.addr_dispute'`); n != 1 || !strings.Contains(text, "192.0.2.10 (nas)") {
		t.Fatalf("%d entries: %q", n, text)
	}
}

// --- connections ---

// countingRW counts the bytes the hub has read.
type countingRW struct {
	net.Conn
	n atomic.Int64
}

func (c *countingRW) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.n.Add(int64(n))
	return n, err
}

// serveKnown connects with a key the hub already accepts.
func serveKnown(t *testing.T, f *Fleet, token string, dial func(agentproto.Transport, string) (*agentproto.Session, error)) (*agentproto.Session, *countingRW, error) {
	t.Helper()
	a, b := net.Pipe()
	hub := &countingRW{Conn: b}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.serveTransport(ctx, &agentproto.StreamTransport{RW: hub}, false)
		close(done)
	}()
	t.Cleanup(func() { cancel(); a.Close(); <-done })
	s, err := dial(&agentproto.StreamTransport{RW: a}, token)
	if err == nil {
		_, err = s.RecvMsg()
	}
	return s, hub, err
}

func TestOneConnectionPerMachine(t *testing.T) {
	f, _ := newFleet(t)
	e, err := f.Enroll(context.Background(), "sam", "")
	if err != nil {
		t.Fatal(err)
	}
	key := newKey()
	dial := func(tr agentproto.Transport, token string) (*agentproto.Session, error) {
		return agentproto.Dial(tr, key, f.PublicKey(), token, agentproto.Inventory{Hostname: "pc", OS: "linux"})
	}
	old, _, err := serveKnown(t, f, e.Token, dial)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	var id int64
	for id = range f.ms {
	}
	f.mu.Unlock()
	waitFor(t, "first connection", func() bool { _, err := f.peer(id); return err == nil })
	first, _ := f.peer(id)
	// The agent comes back while the hub still has the old connection open.
	cur, hub, err := serveKnown(t, f, "", dial)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "second connection", func() bool { p, err := f.peer(id); return err == nil && p != first })
	closed := make(chan error, 1)
	go func() { _, err := old.RecvMsg(); closed <- err }()
	select {
	case err := <-closed:
		if err == nil {
			t.Fatal("the old connection got a message")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the old connection stays open")
	}
	if err := cur.SendMsg(agentproto.Msg("containers", containersNamed("a", 1))); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a report on the new connection", func() bool { return len(f.Containers(id)) == 1 })
	if p, err := f.peer(id); err != nil || p == first {
		t.Fatalf("closing the old connection took the new one with it: %v", err)
	}

	// Over the limit, the next message waits unread.
	until := time.Now().Add(time.Hour)
	f.mu.Lock()
	f.ms[id].nextMessage = until
	f.mu.Unlock()
	go func() {
		cur.SendMsg(agentproto.Msg("padding", nil)) // read, and the hub waits after it
		cur.SendMsg(agentproto.Msg("padding", strings.Repeat("x", 1<<20)))
	}()
	waitFor(t, "the wait", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.ms[id].nextMessage.After(until)
	})
	before := hub.n.Load()
	time.Sleep(100 * time.Millisecond)
	if n := hub.n.Load(); n != before {
		t.Fatalf("the hub read %d bytes while the machine waits", n-before)
	}
	// Connecting again does not skip the wait.
	same, _ := f.peer(id)
	if _, _, err := serveKnown(t, f, "", dial); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if p, _ := f.peer(id); p != same {
		t.Fatal("a new connection skipped the wait")
	}
}

// The agent was reinstalled and the old record is still approved: switched off,
// the machine still answers for its address.
func TestTwoOffWithTheSameAddress(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	is := func(when string, id int64) {
		t.Helper()
		for range 20 { // the machines are in a map
			if got, disputed := f.MachineMonitorAt(ctx, "192.0.2.10"); got != f.ensureMonitor(ctx, id) || disputed {
				t.Fatalf("%s: monitor %d, disputed %v, want %d", when, got, disputed, f.ensureMonitor(ctx, id))
			}
		}
	}
	old := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "a"})
	helloFrom(f, old, nasAddr)
	c.add(time.Hour)
	again := approved(t, f, DemoMachine{Name: "nas-2", Fingerprint: "b"})
	helloFrom(f, again, nasAddr)
	is("on", again)
	c.add(addrHold + time.Minute)
	is("off", again)
	helloFrom(f, again, nasAddr)
	is("on again", again)

	// The old record is the one that comes back.
	c.add(time.Hour)
	helloFrom(f, old, nasAddr)
	c.add(addrHold + time.Minute)
	is("both off, the other one seen last", old)

	// Never seen, or at the same time: always the same one.
	f.mu.Lock()
	f.ms[old].lastSeen, f.ms[again].lastSeen = time.Time{}, time.Time{}
	f.mu.Unlock()
	is("neither seen", old)
}
