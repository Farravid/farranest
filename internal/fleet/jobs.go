package fleet

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/uptime"
)

// Backups and automatic updates (ARCHITECTURE.md, "Backups and system
// updates"). The agent reports its scheduled jobs with every run it can
// still read; the hub keeps each run for a year and gives each job a "job"
// monitor that judges the last run and whether the next one is late.
const (
	jobKeep   = 365 * 24 * time.Hour // runs
	jobForget = 30 * 24 * time.Hour  // a job not reported this long was removed
	// jobMemory is what stays in memory for the monitors and the overview; the
	// rest is read from the database when asked.
	jobMemory     = 90 * 24 * time.Hour
	jobMemoryRuns = 400 // per job, as many as an agent sends
	// A run that ends this much faster than usual probably did nothing.
	jobShortRatio = 0.1
	jobShortMin   = 5 * time.Minute // only for jobs that usually take longer
	// A run going on this many times longer than usual is stuck.
	jobLongRatio = 3.0
	jobLongMin   = 30 * time.Minute
	// Jobs that run more often than jobFrequent are down only after
	// jobFrequentFails failures in a row.
	jobFrequent      = 30 * time.Minute
	jobFrequentFails = 3
)

func failedInARow(runs []agentproto.JobRun) int {
	n := 0
	for i := len(runs) - 1; i >= 0; i-- {
		switch runs[i].Result {
		case "failed":
			n++
		case "running":
		default:
			return n
		}
	}
	return n
}

type jobState struct {
	agentproto.Job
	dbID int64
	seen time.Time
	gen  int       // m.jobsGen of the last report that mentioned it
	back time.Time // when it was reported again after being gone
	// pastCut: the last report was cut and doesn't mention it. It may still be
	// there, but what is known of it is old.
	pastCut bool
}

// storedJob is what jobs.data holds.
type storedJob struct {
	agentproto.Job
	Back    int64 `json:"back,omitempty"`    // jobState.back, unix ms
	PastCut bool  `json:"pastCut,omitempty"` // jobState.pastCut
	Gone    bool  `json:"gone,omitempty"`    // jobState.gone
}

// gone: the machine's last report didn't mention the job (its timer was
// removed, or it no longer counts as a backup). It leaves the views and its
// monitor stops judging, so a job that stops being reported never shows up
// as "late"; pruneJobs forgets it after jobForget.
func (j *jobState) gone(m *mstate) bool { return j.gen != m.jobsGen }

// IngestJobs stores the machine's jobs, their runs and its backup stores.
func (f *Fleet) IngestJobs(ctx context.Context, id int64, r agentproto.JobsReport) {
	now := f.clock()
	f.mu.Lock()
	m := f.ms[id]
	if m == nil || m.approval != "approved" {
		f.mu.Unlock()
		return
	}
	var boot time.Time
	if l := m.latest; l != nil && l.UptimeSeconds != nil {
		boot = time.UnixMilli(l.At).Add(-time.Duration(*l.UptimeSeconds) * time.Second)
	}
	known := make(map[string]jobState, len(m.jobs))
	pastCut := map[string]int64{} // ID → dbID
	for _, j := range m.jobs {
		k := *j
		// A job the agent could not read never went away: it is as late as before.
		if j.gone(m) && len(m.jobErrors) == 0 {
			k.back = now
		}
		known[j.ID] = k
		if cut(r.Jobs) && !j.gone(m) {
			pastCut[j.ID] = j.dbID
		}
	}
	f.mu.Unlock()

	tx, err := f.DB.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	states := make([]*jobState, 0, len(r.Jobs))
	for _, j := range r.Jobs {
		if j.ID == "" || (j.Kind != "backup" && j.Kind != "update" && j.Kind != "task") {
			continue
		}
		if _, ok := known[j.ID]; !ok {
			if len(known) >= maxReported {
				continue
			}
			known[j.ID] = jobState{}
		}
		meta := j
		meta.Runs = nil
		old := known[j.ID]
		stored := storedJob{Job: meta}
		if !old.back.IsZero() {
			stored.Back = old.back.UnixMilli()
		}
		b, _ := json.Marshal(stored)
		var dbID int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO jobs(machine_id,job_id,data,seen_at) VALUES(?,?,?,?)
			ON CONFLICT(machine_id,job_id) DO UPDATE SET data=excluded.data, seen_at=excluded.seen_at RETURNING id`,
			id, j.ID, string(b), now.UnixMilli()).Scan(&dbID); err != nil {
			f.Log.Warn("saving job", "job", j.ID, "err", err)
			return
		}
		runs := make([]agentproto.JobRun, 0, len(j.Runs))
		reported := append(cutRuns(old.Runs, j, boot, len(r.Errors) > 0 || len(j.Runs) >= maxRuns), j.Runs...)
		for _, run := range reported {
			if run.ID == "" || run.Start <= 0 {
				continue
			}
			rb, _ := json.Marshal(run)
			tx.ExecContext(ctx, `INSERT INTO job_runs(job,run_id,start,data) VALUES(?,?,?,?)
				ON CONFLICT(job,run_id) DO UPDATE SET start=excluded.start, data=excluded.data`, dbID, run.ID, run.Start, string(rb))
			runs = append(runs, run)
		}
		js := &jobState{Job: meta, dbID: dbID, seen: now, back: old.back}
		js.Runs = recentRuns(mergeRuns(old.Runs, runs), now)
		states = append(states, js)
		delete(pastCut, j.ID)
	}
	// With the seen_at of the others, neither a restart nor pruneJobs takes
	// them for removed.
	for _, dbID := range pastCut {
		if _, err := tx.ExecContext(ctx, `UPDATE jobs SET seen_at=?, data=json_set(data,'$.pastCut',json('true')) WHERE id=?`, now.UnixMilli(), dbID); err != nil {
			f.Log.Warn("saving job past the cut", "job", dbID, "err", err)
			return
		}
	}
	// Said and not left to seen_at: with no job left, nothing newer tells. A
	// report that could not read them all does not say that any is gone.
	if len(r.Errors) == 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE jobs SET data=json_set(data,'$.gone',json('true')) WHERE machine_id=? AND seen_at<? AND json_extract(data,'$.gone') IS NULL`, id, now.UnixMilli()); err != nil {
			f.Log.Warn("saving the jobs that are gone", "machine", id, "err", err)
			return
		}
	}
	names := make([]any, 0, len(r.Stores)+1)
	names = append(names, id)
	for _, s := range r.Stores {
		b, _ := json.Marshal(s)
		tx.ExecContext(ctx, `INSERT INTO backup_stores(machine_id,name,data,updated_at) VALUES(?,?,?,?)
			ON CONFLICT(machine_id,name) DO UPDATE SET data=excluded.data, updated_at=excluded.updated_at`, id, s.Name, string(b), now.UnixMilli())
		names = append(names, s.Name)
	}
	tx.ExecContext(ctx, `DELETE FROM backup_stores WHERE machine_id=? AND name NOT IN (''`+strings.Repeat(",?", len(names)-1)+`)`, names...)
	if tx.Commit() != nil {
		return
	}

	f.mu.Lock()
	if m := f.ms[id]; m != nil {
		m.jobsGen++
		byID := map[string]*jobState{}
		for _, j := range m.jobs {
			if _, ok := pastCut[j.ID]; ok {
				j.gen, j.seen, j.pastCut = m.jobsGen, now, true
			}
			byID[j.ID] = j
		}
		for _, s := range states {
			s.gen = m.jobsGen
			byID[s.ID] = s // a job missing from this report stays, gone, until pruneJobs forgets it
		}
		m.jobs = m.jobs[:0]
		for _, j := range byID {
			m.jobs = append(m.jobs, j)
		}
		sortJobs(m.jobs)
		m.stores, m.jobErrors, m.jobsAt = r.Stores, r.Errors, now
	}
	f.mu.Unlock()
	f.ensureJobMonitors(ctx, id, states)
	f.Hub.Publish("jobs", map[string]any{"machineId": id})
	// Not inline: this runs on the connection's reader, which must stay free
	// to deliver the agent's answer.
	go f.syncTasksIfNeeded(context.WithoutCancel(ctx), id, r)
}

func sortRuns(rs []agentproto.JobRun) {
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].Start < rs[j].Start })
}

func sortJobs(js []*jobState) {
	sort.Slice(js, func(i, j int) bool {
		if js[i].Kind != js[j].Kind {
			return js[i].Kind < js[j].Kind
		}
		return js[i].Title < js[j].Title
	})
}

// mergeRuns adds the reported runs to the known ones. A journal kept for a few
// days forgets runs the hub has seen: without them a weekly copy that failed
// would look like one that never ran. A known run still marked as running and
// no longer reported stays until a later one is: the agent may have failed to
// read it for a moment, and afterwards nothing will tell how it ended.
func mergeRuns(known, reported []agentproto.JobRun) []agentproto.JobRun {
	in := make(map[string]bool, len(reported))
	var newest int64
	for _, r := range reported {
		in[r.ID] = true
		newest = max(newest, r.Start)
	}
	out := make([]agentproto.JobRun, 0, len(known)+len(reported))
	for _, r := range known {
		if !in[r.ID] && (r.Result != "running" || r.Start > newest) {
			out = append(out, r)
		}
	}
	out = append(out, reported...)
	sortRuns(out)
	return out
}

// cutRuns returns, as failed, the known runs of a systemd job that were running
// when the machine last booted and that its agent no longer finds: the power
// went out and the journal of that boot is lost. Without a boot since, the
// journal only forgot how the run began, and it may still be running.
func cutRuns(known []agentproto.JobRun, j agentproto.Job, boot time.Time, unread bool) []agentproto.JobRun {
	var out []agentproto.JobRun
	if unread || (j.Source != "systemd" && j.Source != "farranest") {
		return out
	}
	for _, r := range known {
		if r.Result == "running" && r.Start < boot.UnixMilli() && !slices.ContainsFunc(j.Runs, func(x agentproto.JobRun) bool { return x.ID == r.ID }) {
			r.Result, r.Message = "failed", "It did not finish: the machine shut down or rebooted midway"
			out = append(out, r)
		}
	}
	return out
}

func recentRuns(rs []agentproto.JobRun, now time.Time) []agentproto.JobRun {
	from := now.Add(-jobMemory).UnixMilli()
	i := sort.Search(len(rs), func(i int) bool { return rs[i].Start >= from })
	i = max(i, len(rs)-jobMemoryRuns)
	return append([]agentproto.JobRun(nil), rs[i:]...)
}

func jobRef(machine int64, job string) string { return fmt.Sprintf("%d:%s", machine, job) }

// ensureJobMonitors gives each job a monitor under the machine's. One a
// person removed is remembered and not created again.
func (f *Fleet) ensureJobMonitors(ctx context.Context, id int64, jobs []*jobState) {
	f.mu.Lock()
	m := f.ms[id]
	if m == nil {
		f.mu.Unlock()
		return
	}
	name := m.name
	f.mu.Unlock()
	have := map[string]bool{}
	views := f.Engine.Views()
	create := f.monitorCreator(ctx, id, views)
	for _, v := range views {
		if v.Type == "job" && v.MachineID == id {
			have[v.Target] = true
		}
	}
	var parent int64
	for _, j := range jobs {
		target := strconv.FormatInt(j.dbID, 10)
		if have[target] || review.Ignored(ctx, f.DB, "job", jobRef(id, j.ID)) {
			continue
		}
		if parent == 0 {
			if parent = f.ensureMonitor(ctx, id); parent == 0 {
				return
			}
		}
		_, err := create(uptime.Config{
			Name: name + " · " + jobLabel(j.Job), Type: "job", Target: target, MachineID: id,
			// Runs are hours apart: a check every 5 min is plenty, and one
			// confirmation is enough, the job's own result is the witness.
			Interval: 300, Retries: 1, RetryInterval: 60, Notify: true, System: true, ParentIDs: []int64{parent},
		})
		if errors.Is(err, errMonitorCap) {
			return
		}
		if err != nil {
			f.Log.Warn("job monitor", "job", j.ID, "err", err)
		}
	}
}

func jobLabel(j agentproto.Job) string {
	t := j.Title
	if t == "" {
		t = j.ID
	}
	if r := []rune(t); len(r) > 80 {
		t = string(r[:79]) + "…"
	}
	return t
}

func (f *Fleet) jobMonitors(id int64) map[string]uptime.View {
	out := map[string]uptime.View{}
	for _, v := range f.Engine.Views() {
		if v.Type == "job" && (id == 0 || v.MachineID == id) {
			out[v.Target] = v
		}
	}
	return out
}

func (f *Fleet) probeJob(cfg uptime.Config) uptime.Observation {
	now := f.clock()
	f.mu.Lock()
	m := f.ms[cfg.MachineID]
	raw := ""
	var job *agentproto.Job
	var others []*jobState
	var dbID int64
	var upSince time.Time
	if m != nil {
		raw, upSince = f.rawLocked(m, now), m.statusSince
		others = append(others, m.jobs...)
		for _, j := range m.jobs {
			if strconv.FormatInt(j.dbID, 10) == cfg.Target && !j.gone(m) && !j.pastCut {
				c := j.Job
				c.Runs = append([]agentproto.JobRun(nil), j.Runs...)
				job, dbID, upSince = &c, j.dbID, later(upSince, j.back)
			}
		}
	}
	f.mu.Unlock()
	switch {
	case raw != "up":
		return uptime.Observation{At: now, Outcome: uptime.OutcomeInconclusive, Message: "The machine is not reporting right now"}
	case job == nil:
		return uptime.Observation{At: now, Outcome: uptime.OutcomeInconclusive, Message: "The agent is not reporting this job right now"}
	}
	if job.Task != "" {
		upSince = later(upSince, f.taskSince(cfg.MachineID, job.Task, now))
	}
	o := JobObservation(*job, now, upSince)
	if copyName.MatchString(job.Task) {
		if ref := f.plansWithCopies(context.Background())[planKey(cfg.MachineID, job.Task)]; ref != nil {
			var plan []agentproto.JobRun
			for _, j := range others {
				if j.Task == ref.name {
					plan = j.Runs
				}
			}
			o = copyObservation(*job, plan, ref.savedAt, now, upSince)
		}
	}
	if job.Kind == "update" {
		var last *agentproto.JobRun
		if n := len(job.Runs); n > 0 {
			last = &job.Runs[n-1]
		}
		o = f.reviewObservation(o, dbID, last, job.Next)
	}
	return o
}

// taskSince is when a task's runs start to be due: from its last change, which
// may have switched it on or changed its schedule, and never while it is off.
func (f *Fleet) taskSince(machine int64, name string, now time.Time) time.Time {
	rows, err := f.taskRows(context.Background(), "WHERE machine_id=? AND name=?", machine, name)
	switch {
	case err != nil || len(rows) == 0:
		return time.Time{}
	case !rows[0].def.Enabled:
		return now
	}
	return time.UnixMilli(rows[0].at)
}

// eventJob: EventSchedule, plus a .path written by hand with other
// conditions (the agent sends them as they are, e.g. "PathChanged /x").
func eventJob(s string) bool {
	s = strings.TrimSpace(s)
	return EventSchedule(s) || strings.HasPrefix(s, "Path") || strings.HasPrefix(s, "DirectoryNotEmpty ")
}

// JobPeriod is how often the job usually runs: what its calendar says when
// it fires once a day or once a week (runs started by hand don't shorten
// it), else the median gap between its last starts or, with fewer than three
// runs, its interval or the gap to the next one. Zero when it can't be told,
// and for a job that runs at boot, when a folder has something or by hand.
//
// A Proxmox or PBS job may come without its schedule, and then several runs
// started by hand (a backup being tested) look like a job that runs every few
// minutes: runs in a row count as one, and the period needs a day of history.
func JobPeriod(j agentproto.Job) time.Duration {
	if eventJob(j.Schedule) {
		return 0
	}
	if p := calendarPeriod(j.Schedule); p > 0 {
		return p
	}
	var starts []int64
	for _, r := range j.Runs {
		starts = append(starts, r.Start)
	}
	if j.Schedule == "" && (j.Source == "pve" || j.Source == "pbs") {
		starts = withoutBursts(starts)
		if n := len(starts); n == 0 || starts[n-1]-starts[0] < dayMs {
			return 0
		}
	}
	if n := len(starts); n > 16 {
		starts = starts[n-16:]
	}
	var gaps []int64
	for i := 1; i < len(starts); i++ {
		if g := starts[i] - starts[i-1]; g > int64(10*time.Second/time.Millisecond) { // two starts this close are one run seen twice
			gaps = append(gaps, g)
		}
	}
	if len(gaps) >= 2 {
		sort.Slice(gaps, func(a, b int) bool { return gaps[a] < gaps[b] })
		return time.Duration(gaps[len(gaps)/2]) * time.Millisecond
	}
	// A long first run is running, not late.
	if p := intervalPeriod(j.Schedule); p > 0 && len(starts) > 0 && j.Runs[len(j.Runs)-1].Result != "running" {
		return p
	}
	if n := len(starts); n > 0 && j.Next > starts[n-1] {
		return time.Duration(j.Next-starts[n-1]) * time.Millisecond
	}
	return 0
}

const dayMs = int64(24 * time.Hour / time.Millisecond)

// withoutBursts keeps the first start of each group of runs about two hours or
// less apart. When one of the last two groups lasted a day the job does run
// that often, and every start stays: the group before the last counts because a
// reboot or an update splits them, and that is when a backup tends to break.
func withoutBursts(starts []int64) []int64 {
	near := (jobGrace(0) + 5*time.Minute).Milliseconds() // a two-hourly run may start late
	var firsts []int64
	var before, last int64 // how long the last two groups went on
	for i, s := range starts {
		if i == 0 || s-starts[i-1] > near {
			firsts = append(firsts, s)
			before, last = last, 0
			continue
		}
		last = s - firsts[len(firsts)-1]
	}
	if max(before, last) >= dayMs {
		return starts
	}
	return firsts
}

// waitingItsTurn: systemd holds a next run ahead for a schedule with uneven
// gaps ("Mon..Fri 03:00", once a month). The timer is alive and has skipped
// nothing, whatever the usual gap says. A regular schedule is still judged by
// its period: its timer can fire without the service starting. The grace
// covers the minutes between a run and the agent's next report, when the
// hub still has the old next run.
func waitingItsTurn(j agentproto.Job, now time.Time) bool {
	return (j.Source == "systemd" || j.Source == "farranest") && j.Next > now.Add(-jobGrace(0)).UnixMilli() &&
		calendarPeriod(j.Schedule) == 0 && intervalPeriod(j.Schedule) == 0
}

var (
	clockRe  = regexp.MustCompile(`^\d{1,2}:\d{2}(:\d{2})?$`)
	weekdays = map[string]bool{"mon": true, "tue": true, "wed": true, "thu": true, "fri": true, "sat": true, "sun": true}
)

// calendarPeriod: 24 h for "*-*-* 01:35", "03:00" or "daily"; 7 days for
// "Sun *-*-* 05:10", "sat 05:40" or "weekly"; 0 for anything else.
func calendarPeriod(s string) time.Duration {
	f := strings.Fields(strings.ToLower(s))
	switch {
	case len(f) == 1 && f[0] == "daily":
		return 24 * time.Hour
	case len(f) == 1 && f[0] == "weekly":
		return 7 * 24 * time.Hour
	}
	week := len(f) > 0 && len(f[0]) >= 3 && weekdays[f[0][:3]] && strings.HasPrefix(fullDay(f[0][:3]), f[0])
	if week {
		f = f[1:]
	}
	if len(f) == 2 && f[0] == "*-*-*" {
		f = f[1:]
	}
	if len(f) != 1 || !clockRe.MatchString(f[0]) {
		return 0
	}
	if week {
		return 7 * 24 * time.Hour
	}
	return 24 * time.Hour
}

// fullDay turns "sun" into "sunday", so "sun" and "sunday" count and "sunx" doesn't.
func fullDay(d string) string {
	return map[string]string{"mon": "monday", "tue": "tuesday", "wed": "wednesday", "thu": "thursday", "fri": "friday", "sat": "saturday", "sun": "sunday"}[d]
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// jobGrace is how late a run may be before it counts as missed: half a
// period, and never less than two hours (timers add random delays).
func jobGrace(period time.Duration) time.Duration { return max(period/2, 2*time.Hour) }

// usualDuration is the median duration of the job's last successful runs.
func usualDuration(runs []agentproto.JobRun) time.Duration {
	var ds []int64
	for i := len(runs) - 1; i >= 0 && len(ds) < 10; i-- {
		if r := runs[i]; r.Result == "ok" && r.End > r.Start {
			ds = append(ds, r.End-r.Start)
		}
	}
	if len(ds) < 3 {
		return 0
	}
	sort.Slice(ds, func(a, b int) bool { return ds[a] < ds[b] })
	return time.Duration(ds[len(ds)/2]) * time.Millisecond
}

// JobObservation judges a job from its runs (pure, for tests):
//   - the last finished run failed → down;
//   - no run started within its usual period plus a grace → down (a copy that
//     doesn't run is the failure notifications never show); the hours the
//     machine was off or not reporting, or the job switched off, up to
//     upSince, don't count;
//   - it ended with warnings, has been running far longer than usual or, for a
//     backup, ended far faster than usual (it probably copied nothing; any
//     other job may just have had nothing to do) → degraded.
func JobObservation(j agentproto.Job, now, upSince time.Time) uptime.Observation {
	o := uptime.Observation{At: now, Outcome: uptime.OutcomeOK}
	runs := j.Runs
	if len(runs) == 0 && eventJob(j.Schedule) {
		// Nothing has asked for it yet: that is no news.
		o.Message = "Has not run yet"
		return o
	}
	if len(runs) == 0 {
		o.Outcome, o.Message = uptime.OutcomeInconclusive, "No run recorded yet"
		if j.Next > 0 {
			if next := time.UnixMilli(j.Next); next.Before(now) {
				o.Message = fmt.Sprintf("No run recorded yet; the first was due %s ago", uptime.HumanDuration(now.Sub(next)))
			} else {
				o.Message = fmt.Sprintf("No run recorded yet; the first is in %s", uptime.HumanDuration(next.Sub(now)))
			}
		}
		return o
	}
	last := runs[len(runs)-1]
	var done *agentproto.JobRun // the last finished run
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].Result != "running" {
			done = &runs[i]
			break
		}
	}
	usual := usualDuration(runs)
	period := JobPeriod(j)
	ago := func(ms int64) string { return uptime.HumanDuration(now.Sub(time.UnixMilli(ms))) }

	if period > 0 && !waitingItsTurn(j, now) && now.Sub(later(time.UnixMilli(last.Start), upSince)) > period+jobGrace(period) {
		o.Outcome, o.Kind = uptime.OutcomeFail, "job_overdue"
		o.Message = fmt.Sprintf("Has not run for %s; it usually runs every %s", ago(last.Start), uptime.HumanDuration(period))
		if done != nil && done.Result == "failed" {
			o.Message = fmt.Sprintf("Has not run for %s; it usually runs every %s. The last run failed", ago(last.Start), uptime.HumanDuration(period))
		}
		return o
	}
	if last.Result == "running" {
		running := now.Sub(time.UnixMilli(last.Start))
		o.Message = fmt.Sprintf("Running for %s", uptime.HumanDuration(running))
		if usual >= jobLongMin && float64(running) > jobLongRatio*float64(usual) {
			o.Outcome, o.Kind = uptime.OutcomeDegraded, "job_slow"
			o.Message = fmt.Sprintf("Running for %s; it usually takes %s. It may be stuck", uptime.HumanDuration(running), uptime.HumanDuration(usual))
			return o
		}
		// While it runs, the verdict of the run before stands: a failed copy
		// stays failed until one ends well.
		if done != nil && done.Result == "failed" {
			o.Outcome, o.Kind = uptime.OutcomeFail, "job_failed"
			o.Message = fmt.Sprintf("Running for %s. The previous run failed: %s", uptime.HumanDuration(running), runMessage(*done))
		}
		return o
	}
	took := time.Duration(last.End-last.Start) * time.Millisecond
	// A job that runs every few minutes (every minute) fails now
	// and then when what it talks to blinks: only a run of failures is news.
	if last.Result == "failed" && period > 0 && period < jobFrequent && failedInARow(runs) < jobFrequentFails {
		o.Message = fmt.Sprintf("The last run failed (%s ago), but not %d in a row: %s", ago(last.Start), jobFrequentFails, runMessage(last))
		return o
	}
	switch last.Result {
	case "failed":
		o.Outcome, o.Kind = uptime.OutcomeFail, "job_failed"
		o.Message = fmt.Sprintf("Failed %s ago: %s", ago(last.Start), runMessage(last))
	case "warning":
		o.Outcome, o.Kind = uptime.OutcomeDegraded, "job_warning"
		o.Message = fmt.Sprintf("Finished with warnings %s ago: %s", ago(last.Start), runMessage(last))
	default:
		if j.Kind == "backup" && usual >= jobShortMin && last.End > last.Start && float64(took) < jobShortRatio*float64(usual) {
			o.Outcome, o.Kind = uptime.OutcomeDegraded, "job_short"
			o.Message = fmt.Sprintf("Finished well %s ago, but in %s when it usually takes %s: it may have backed up nothing", ago(last.Start), uptime.HumanDuration(took), uptime.HumanDuration(usual))
			return o
		}
		o.Message = fmt.Sprintf("Fine %s ago", ago(last.Start))
		hasTime := last.End > last.Start
		r := last.Restic
		hasData := r != nil && r.Snapshots > 0
		switch {
		case hasTime && hasData:
			o.Message = fmt.Sprintf("Fine %s ago · took %s · %s added to its repositories", ago(last.Start), uptime.HumanDuration(took), HumanBytes(r.AddedBytes))
		case hasTime:
			o.Message = fmt.Sprintf("Fine %s ago · took %s", ago(last.Start), uptime.HumanDuration(took))
		case hasData:
			o.Message = fmt.Sprintf("Fine %s ago · %s added to its repositories", ago(last.Start), HumanBytes(r.AddedBytes))
		}
	}
	return o
}

func runMessage(r agentproto.JobRun) string {
	if r.Message == "" {
		return "no detail"
	}
	return r.Message
}

// HumanBytes: "6.5 KB", "1.2 GB" (powers of 1024).
func HumanBytes(b int64) string {
	if b < 1024 {
		return fmt.Sprintf("%d B", b)
	}
	units := []string{"KB", "MB", "GB", "TB", "PB"}
	v, i := float64(b)/1024, 0
	for v >= 1024 && i < len(units)-1 {
		v, i = v/1024, i+1
	}
	s := strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64)
	return s + " " + units[i]
}

// --- API views ---

// JobView is a job as the API shows it.
type JobView struct {
	ID          int64  `json:"id"`
	MachineID   int64  `json:"machineId"`
	MachineName string `json:"machineName"`
	// MachineStatus: up, off, down… A job on a machine that is off is not late.
	MachineStatus string `json:"machineStatus"`
	JobID         string `json:"jobId"`
	Kind          string `json:"kind"`
	Source        string `json:"source"`
	Tool          string `json:"tool"`
	Title         string `json:"title"`
	Unit          string `json:"unit,omitempty"`
	Schedule      string `json:"schedule,omitempty"`
	Next          int64  `json:"next,omitempty"`
	Runnable      bool   `json:"runnable"`
	// Task and TaskID: the Farranest task this job runs (editable in Farranest).
	Task   string `json:"task,omitempty"`
	TaskID int64  `json:"taskId,omitempty"`
	// Places: a plan that saves to several repositories, and what each has.
	// The plan's job and those of its copies carry the same list.
	Places    []BackupPlace      `json:"places,omitempty"`
	PeriodSec int64              `json:"periodSec"`
	UsualSec  int64              `json:"usualSec"`
	SeenAt    time.Time          `json:"seenAt"`
	MonitorID int64              `json:"monitorId,omitempty"`
	Status    uptime.Status      `json:"status"`
	Message   string             `json:"message"`
	Last      *agentproto.JobRun `json:"last"`
	LastOK    *agentproto.JobRun `json:"lastOk"`
	// Runs: the overview carries the last 35 days; the detail, its range.
	Runs []agentproto.JobRun `json:"runs"`
	// Reviews: the update reviewer's newest "before" and "after" (detail only).
	Reviews []UpdateReview `json:"reviews,omitempty"`
}

// StoreView is a backup store with its machine.
type StoreView struct {
	agentproto.BackupStore
	MachineID   int64     `json:"machineId"`
	MachineName string    `json:"machineName"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// BackupsView is the Backups page: backup jobs of every machine and the
// stores they write to.
type BackupsView struct {
	Jobs   []JobView           `json:"jobs"`
	Stores []StoreView         `json:"stores"`
	Errors map[string][]string `json:"errors"` // by machine name: what its agent could not read
}

const overviewRuns = 35 * 24 * time.Hour

func (f *Fleet) jobView(m *mstate, j *jobState, mons map[string]uptime.View, now time.Time, from int64) JobView {
	v := JobView{ID: j.dbID, MachineID: m.id, MachineName: m.name, MachineStatus: f.rawLocked(m, now), JobID: j.ID, Kind: j.Kind, Source: j.Source,
		Tool: j.Tool, Title: j.Title, Unit: j.Unit, Schedule: j.Schedule, Next: j.Next, Runnable: j.Runnable, Task: j.Task, SeenAt: j.seen,
		PeriodSec: int64(JobPeriod(j.Job) / time.Second), UsualSec: int64(usualDuration(j.Runs) / time.Second), Status: uptime.StatusUnknown, Runs: []agentproto.JobRun{}}
	if mv, ok := mons[strconv.FormatInt(j.dbID, 10)]; ok {
		v.MonitorID, v.Status, v.Message = mv.ID, mv.Status, mv.LastMessage
	}
	for i := len(j.Runs) - 1; i >= 0; i-- {
		r := j.Runs[i]
		if v.Last == nil {
			v.Last = &r
		}
		if r.Result == "ok" || r.Result == "warning" {
			v.LastOK = &r
			break
		}
	}
	for _, r := range j.Runs {
		if r.Start >= from {
			v.Runs = append(v.Runs, r)
		}
	}
	if v.Next == 0 {
		v.Next = intervalNext(j.Job, now)
	}
	return v
}

var (
	everyRe    = regexp.MustCompile(`^every ([0-9]+)(ms|s|min|m|h|d)$`)
	minuteStep = regexp.MustCompile(`^(?:\*-\*-\* )?\*:0{0,2}/([0-9]+)(?::00)?$`)
)

// intervalPeriod is the gap of a schedule that repeats from its last start:
// "every 5m" (a Farranest task) or "*:0/5" (a systemd calendar every 5
// minutes). Zero for any other schedule.
func intervalPeriod(s string) time.Duration {
	s = strings.TrimSpace(s)
	if m := everyRe.FindStringSubmatch(s); m != nil {
		n, _ := strconv.Atoi(m[1])
		unit := map[string]time.Duration{"ms": time.Millisecond, "s": time.Second, "min": time.Minute, "m": time.Minute, "h": time.Hour, "d": 24 * time.Hour}[m[2]]
		return time.Duration(n) * unit
	}
	if m := minuteStep.FindStringSubmatch(s); m != nil {
		n, _ := strconv.Atoi(m[1])
		return time.Duration(n) * time.Minute
	}
	return 0
}

// intervalNext is when a job on a fixed interval runs next, for the
// schedulers that don't say (systemd leaves the realtime next elapse empty
// for monotonic timers): its last start plus the interval. Zero when that
// time has passed or can't be told.
func intervalNext(j agentproto.Job, now time.Time) int64 {
	p := intervalPeriod(j.Schedule)
	if p <= 0 || len(j.Runs) == 0 {
		return 0
	}
	next := j.Runs[len(j.Runs)-1].Start + p.Milliseconds()
	if next <= now.UnixMilli() {
		return 0
	}
	return next
}

// taskIDs maps machine and task name to the task's id.
func (f *Fleet) taskIDs() map[string]int64 {
	out := map[string]int64{}
	rows, err := f.DB.Query(`SELECT id,machine_id,name FROM tasks`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id, m int64
		var n string
		if rows.Scan(&id, &m, &n) == nil {
			out[fmt.Sprintf("%d/%s", m, n)] = id
		}
	}
	return out
}

func (f *Fleet) withTaskIDs(vs []JobView, mons map[string]uptime.View) []JobView {
	ids := f.taskIDs()
	for i := range vs {
		if vs[i].Task != "" {
			vs[i].TaskID = ids[fmt.Sprintf("%d/%s", vs[i].MachineID, vs[i].Task)]
		}
	}
	if refs := f.plansWithCopies(context.Background()); len(refs) > 0 {
		f.withPlaces(vs, refs, f.repoNames(context.Background()), mons)
	}
	return vs
}

// Jobs lists the jobs of one kind ("" for all) of every machine.
func (f *Fleet) Jobs(kind string) []JobView {
	mons := f.jobMonitors(0)
	now := f.clock()
	from := now.Add(-overviewRuns).UnixMilli()
	f.mu.Lock()
	out := []JobView{}
	for _, m := range f.sortedLocked() {
		for _, j := range m.jobs {
			if (kind == "" || j.Kind == kind) && !j.gone(m) {
				out = append(out, f.jobView(m, j, mons, now, from))
			}
		}
	}
	f.mu.Unlock()
	return f.withTaskIDs(out, mons)
}

// sortedLocked: machines by name.
func (f *Fleet) sortedLocked() []*mstate {
	ms := make([]*mstate, 0, len(f.ms))
	for _, m := range f.ms {
		if m.approval == "approved" {
			ms = append(ms, m)
		}
	}
	sort.Slice(ms, func(i, j int) bool { return ms[i].name < ms[j].name })
	return ms
}

func (f *Fleet) Backups() BackupsView {
	out := BackupsView{Jobs: f.Jobs("backup"), Stores: []StoreView{}, Errors: map[string][]string{}}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.sortedLocked() {
		for _, s := range m.stores {
			if s.Groups == nil {
				s.Groups = []agentproto.BackupGroup{}
			}
			out.Stores = append(out.Stores, StoreView{BackupStore: s, MachineID: m.id, MachineName: m.name, UpdatedAt: m.jobsAt})
		}
		if len(m.jobErrors) > 0 {
			out.Errors[m.name] = append([]string{}, m.jobErrors...)
		}
	}
	return out
}

// Job is one job with its runs since from, read from the database (the
// memory only holds 90 days).
func (f *Fleet) Job(ctx context.Context, id int64, rng time.Duration) (JobView, error) {
	mons := f.jobMonitors(0)
	now := f.clock()
	from := now.Add(-rng).UnixMilli()
	f.mu.Lock()
	var v JobView
	found := false
	for _, m := range f.ms {
		for _, j := range m.jobs {
			if j.dbID == id {
				v, found = f.jobView(m, j, mons, now, from), true
			}
		}
	}
	f.mu.Unlock()
	if !found {
		return v, sql.ErrNoRows
	}
	v = f.withTaskIDs([]JobView{v}, mons)[0]
	if v.Kind == "update" {
		v.Reviews = f.lastReviews(ctx, id)
	}
	if rng <= jobMemory {
		return v, nil
	}
	rows, err := f.DB.QueryContext(ctx, `SELECT data FROM job_runs WHERE job=? AND start>=? ORDER BY start`, id, from)
	if err != nil {
		return v, err
	}
	defer rows.Close()
	v.Runs = []agentproto.JobRun{}
	for rows.Next() {
		var s string
		var r agentproto.JobRun
		if rows.Scan(&s) == nil && json.Unmarshal([]byte(s), &r) == nil {
			v.Runs = append(v.Runs, r)
		}
	}
	return v, rows.Err()
}

// jobOf finds a job's machine and unit.
func (f *Fleet) jobOf(id int64) (machine int64, j agentproto.Job, p Peer, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for mid, m := range f.ms {
		for _, s := range m.jobs {
			if s.dbID == id {
				if m.peer == nil {
					return mid, s.Job, nil, ErrNotConnected
				}
				return mid, s.Job, m.peer, nil
			}
		}
	}
	return 0, j, nil, sql.ErrNoRows
}

// ErrNotRunnable: the job's unit is not in jobs.runnable of the agent.
var ErrNotRunnable = errNotRunnable{}

type errNotRunnable struct{}

func (errNotRunnable) Error() string { return "not_runnable" }

// JobLogs is the journal of a systemd job's unit.
func (f *Fleet) JobLogs(ctx context.Context, id int64, n int) ([]agentproto.LogLine, error) {
	_, j, p, err := f.jobOf(id)
	if err != nil {
		return nil, err
	}
	if j.Unit == "" {
		return []agentproto.LogLine{}, nil
	}
	raw, err := p.Call(ctx, "units.logs", agentproto.UnitArgs{Unit: j.Unit, Lines: n})
	if err != nil {
		return nil, err
	}
	var out []agentproto.LogLine
	return out, json.Unmarshal(raw, &out)
}

// RunJob asks the agent to start a job now. The hub refuses jobs the agent
// did not report as runnable; the agent checks its own list again.
func (f *Fleet) RunJob(ctx context.Context, id int64, actor string) error {
	mid, j, p, err := f.jobOf(id)
	if err != nil {
		return err
	}
	if !j.Runnable {
		return ErrNotRunnable
	}
	target := fmt.Sprintf("job:%d:%s", mid, j.ID)
	if _, err := p.Call(ctx, "jobs.run", agentproto.JobArgs{ID: j.ID}); err != nil {
		f.Audit.Record(ctx, actor, "job.run", target, fmt.Sprintf("Failed to launch “%s”: %v", jobLabel(j), err), nil)
		return err
	}
	f.Audit.Record(ctx, actor, "job.run", target, fmt.Sprintf("Launched “%s”", jobLabel(j)), nil)
	return nil
}

// --- persistence ---

func (f *Fleet) loadJobs(ctx context.Context) error {
	rows, err := f.DB.QueryContext(ctx, `SELECT id,machine_id,data,seen_at FROM jobs`)
	if err != nil {
		return err
	}
	byID := map[int64]*jobState{}
	f.mu.Lock()
	for rows.Next() {
		var id, mid, seen int64
		var data string
		var j storedJob
		if rows.Scan(&id, &mid, &data, &seen) != nil || json.Unmarshal([]byte(data), &j) != nil {
			continue
		}
		if m := f.ms[mid]; m != nil {
			s := &jobState{Job: j.Job, dbID: id, seen: time.UnixMilli(seen), pastCut: j.PastCut}
			if j.Back > 0 {
				s.back = time.UnixMilli(j.Back)
			}
			if j.Gone {
				s.gen = -1
			}
			m.jobs = append(m.jobs, s)
			byID[id] = s
		}
	}
	f.mu.Unlock()
	if err := rows.Close(); err != nil {
		return err
	}
	rows, err = f.DB.QueryContext(ctx, `SELECT job,data FROM job_runs WHERE start>=? ORDER BY start`, f.clock().Add(-jobMemory).UnixMilli())
	if err != nil {
		return err
	}
	defer rows.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	for rows.Next() {
		var id int64
		var data string
		var r agentproto.JobRun
		if rows.Scan(&id, &data) != nil || json.Unmarshal([]byte(data), &r) != nil {
			continue
		}
		if s := byID[id]; s != nil {
			s.Runs = append(s.Runs, r)
		}
	}
	for _, s := range byID {
		s.Runs = recentRuns(s.Runs, f.clock())
	}
	for _, m := range f.ms {
		sortJobs(m.jobs)
		// A report stamps every job in it with the same seen_at: one seen
		// earlier was missing from the last report, and stays gone.
		var last time.Time
		for _, j := range m.jobs {
			if j.seen.After(last) {
				last = j.seen
			}
		}
		for _, j := range m.jobs {
			if j.seen.Before(last) {
				j.gen = -1
			}
		}
	}
	srows, err := f.DB.QueryContext(ctx, `SELECT machine_id,data,updated_at FROM backup_stores ORDER BY name`)
	if err != nil {
		return err
	}
	defer srows.Close()
	for srows.Next() {
		var mid, at int64
		var data string
		var s agentproto.BackupStore
		if srows.Scan(&mid, &data, &at) != nil || json.Unmarshal([]byte(data), &s) != nil {
			continue
		}
		if m := f.ms[mid]; m != nil {
			m.stores = append(m.stores, s)
			if t := time.UnixMilli(at); t.After(m.jobsAt) {
				m.jobsAt = t
			}
		}
	}
	return rows.Err()
}

// pruneJobs drops runs older than a year, and forgets a job (and its
// monitor) not reported for 30 days: it was removed from the machine.
func (f *Fleet) pruneJobs(ctx context.Context) {
	now := f.clock()
	f.DB.ExecContext(ctx, `DELETE FROM job_runs WHERE start<?`, now.Add(-jobKeep).UnixMilli())
	f.DB.ExecContext(ctx, `DELETE FROM apt_runs WHERE start<?`, now.Add(-jobKeep).UnixMilli())
	f.DB.ExecContext(ctx, `DELETE FROM job_reviews WHERE at<?`, now.Add(-jobKeep).UnixMilli())
	cut := now.Add(-jobForget)
	type gone struct {
		machine, id int64
	}
	var old []gone
	f.mu.Lock()
	for mid, m := range f.ms {
		keep := m.jobs[:0]
		for _, j := range m.jobs {
			if j.seen.Before(cut) {
				old = append(old, gone{mid, j.dbID})
				continue
			}
			j.Runs = recentRuns(j.Runs, now)
			keep = append(keep, j)
		}
		m.jobs = keep
	}
	f.mu.Unlock()
	for _, g := range old {
		f.DB.ExecContext(ctx, `DELETE FROM job_runs WHERE job=?`, g.id)
		f.DB.ExecContext(ctx, `DELETE FROM job_reviews WHERE job=?`, g.id)
		f.DB.ExecContext(ctx, `DELETE FROM jobs WHERE id=?`, g.id)
		if v, ok := f.jobMonitors(g.machine)[strconv.FormatInt(g.id, 10)]; ok {
			f.Engine.Delete(ctx, v.ID)
		}
	}
}

func (f *Fleet) forgetJobs(ctx context.Context, id int64) {
	f.DB.ExecContext(ctx, `DELETE FROM job_runs WHERE job IN (SELECT id FROM jobs WHERE machine_id=?)`, id)
	f.DB.ExecContext(ctx, `DELETE FROM job_reviews WHERE job IN (SELECT id FROM jobs WHERE machine_id=?)`, id)
	for _, t := range []string{"jobs", "backup_stores", "packages", "apt_runs"} {
		f.DB.ExecContext(ctx, `DELETE FROM `+t+` WHERE machine_id=?`, id)
	}
}
