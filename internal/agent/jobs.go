package agent

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// JobsInterval is how often backups and update jobs are read. Their state
// changes a few times a day; reading the journal incrementally is cheap.
const JobsInterval = 5 * time.Minute

// jobsKeep is how far back runs are reported. The hub keeps its own history
// beyond this, so a journal that rotates loses nothing already sent.
const jobsKeep = 90 * 24 * time.Hour

// JobsMaxRuns caps the runs sent per job: a timer that fires every minute
// would otherwise send 130 000 runs. 400 is more than a year of a daily copy.
const JobsMaxRuns = 400

// Jobs reads what the machine's backups and automatic updates did without
// touching them: systemd timers and their journal, the Proxmox VE and Proxmox
// Backup Server task logs, and the PBS datastores (ARCHITECTURE.md,
// "Backups and packages").
type Jobs struct {
	Cfg *Config
	// Timers lists the systemd timers with their service (D-Bus on Linux).
	Timers func(ctx context.Context) ([]timerInfo, error)
	// Journal runs journalctl with fixed arguments and gives its JSON to read.
	Journal func(ctx context.Context, read func(io.Reader), args ...string) error
	// StartUnit starts a service now (jobs.run).
	StartUnit func(ctx context.Context, unit string) error
	// UnitState fills in the state of t.Service: a Farranest task with its timer
	// off is still reported, and may be running.
	UnitState func(ctx context.Context, t *timerInfo)
	// Tasks maps each Farranest task's service to its definition (nil: none).
	Tasks func() map[string]agentproto.TaskDef
	// Statfs returns the size and use of the filesystem holding path.
	Statfs func(path string) (total, used uint64, err error)
	// Alive says whether a task's process still exists (a task in PVE's
	// active list without an end is running only if it does).
	Alive func(pid int) bool
	Root  string // "" in production; tests put the files under it
	Now   func() time.Time

	collect sync.Mutex // one Collect at a time: the journal state is not shared
	mu      sync.Mutex
	units   map[string]*unitJournal // service → what its journal said so far
	last    *agentproto.JobsReport
	ver     int
	hash    [32]byte
}

// timerInfo is one systemd timer and the service it starts.
type timerInfo struct {
	Timer, Service, Description string
	Schedule                    string
	Fragment                    string // the timer's unit file
	Next                        int64  // unix ms; 0 when not scheduled
	ActiveState                 string // of the service
	Invocation                  string // of the service, 32 hex
	Oneshot                     bool   // the service is Type=oneshot
}

// NewJobs returns nil where there is nothing to read (not Linux).
func NewJobs(cfg *Config) *Jobs {
	if runtime.GOOS != "linux" {
		return nil
	}
	j := &Jobs{Cfg: cfg, Journal: runJournalctl, Alive: pidAlive, Now: time.Now}
	jobsPlatform(j)
	if t := NewTasks(cfg); t != nil {
		j.Tasks = t.ByService
	}
	return j
}

func runJournalctl(ctx context.Context, read func(io.Reader), args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "journalctl", args...)
	cmd.Env = []string{"LANG=C.UTF-8", "SYSTEMD_COLORS=0", "PATH=/usr/bin:/bin"}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	read(out)
	if err := cmd.Wait(); err != nil {
		return cmp.Or(ctx.Err(), err)
	}
	return nil
}

func pidAlive(pid int) bool {
	_, err := os.Stat("/proc/" + strconv.Itoa(pid))
	return err == nil
}

// Run reads the jobs now and then every JobsInterval.
func (j *Jobs) Run(ctx context.Context) {
	for {
		j.Refresh(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(JobsInterval):
		}
	}
}

// Refresh reads now (after tasks.apply, so the hub sees the change at once).
func (j *Jobs) Refresh(ctx context.Context) {
	j.publish(j.Collect(ctx))
}

// followFor is how long a run asked for by hand is watched; after that the
// usual reading every JobsInterval reports its end.
const followFor = time.Hour

// Follow reads after jobs.run until neither the job nor a Farranest task (a
// plan starts its copies) is running, so the hub does not wait JobsInterval to
// show how it went. The longer it runs, the further apart: a reading asks the
// journal about every timer.
func (j *Jobs) Follow(ctx context.Context, id string, every time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, followFor)
	defer cancel()
	for start := time.Now(); ; every = max(every, min(time.Since(start)/4, time.Minute)) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
		r := j.Collect(ctx)
		j.publish(r)
		if !slices.ContainsFunc(r.Jobs, func(jb agentproto.Job) bool {
			n := len(jb.Runs)
			return (jb.ID == id || jb.Task != "") && n > 0 && jb.Runs[n-1].Result == "running"
		}) {
			return
		}
	}
}

// publish keeps r and bumps the version only if something but the time of
// reading changed, so the agent sends it only then.
func (j *Jobs) publish(r agentproto.JobsReport) {
	c := r
	c.At = 0
	b, _ := json.Marshal(c)
	h := sha256.Sum256(b)
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.last != nil && h == j.hash {
		return
	}
	j.last, j.hash = &r, h
	j.ver++
}

// Latest is the last report and a version that changes with its content.
func (j *Jobs) Latest() (*agentproto.JobsReport, int) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.last, j.ver
}

// Watches says whether unit belongs to a reported job (its journal may be
// asked for with units.logs).
func (j *Jobs) Watches(unit string) bool {
	r, _ := j.Latest()
	if r == nil {
		return false
	}
	for _, jb := range r.Jobs {
		if jb.Unit == unit {
			return true
		}
	}
	return false
}

// Find returns the job with this id in the last report.
func (j *Jobs) Find(id string) (agentproto.Job, bool) {
	r, _ := j.Latest()
	if r != nil {
		for _, jb := range r.Jobs {
			if jb.ID == id {
				return jb, true
			}
		}
	}
	return agentproto.Job{}, false
}

// Collect reads every source once.
func (j *Jobs) Collect(ctx context.Context) agentproto.JobsReport {
	j.collect.Lock()
	defer j.collect.Unlock()
	now := j.Now()
	r := agentproto.JobsReport{At: now.UnixMilli(), Jobs: []agentproto.Job{}, Stores: []agentproto.BackupStore{}}
	if j.Timers != nil {
		jobs, errs := j.systemdJobs(ctx, now)
		r.Jobs = append(r.Jobs, jobs...)
		r.Errors = append(r.Errors, errs...)
	}
	r.Jobs = append(r.Jobs, j.pveJobs(now)...)
	pbs, stores, errs := j.pbs(now)
	r.Jobs = append(r.Jobs, pbs...)
	r.Stores = append(r.Stores, stores...)
	r.Errors = append(r.Errors, errs...)
	sort.Slice(r.Jobs, func(a, b int) bool { return r.Jobs[a].ID < r.Jobs[b].ID })
	for i := range r.Jobs {
		if n := len(r.Jobs[i].Runs); n > JobsMaxRuns {
			r.Jobs[i].Runs = r.Jobs[i].Runs[n-JobsMaxRuns:]
		}
	}
	return r
}

// --- which timers are backups or updates ---

var (
	jobUpdateWords = regexp.MustCompile(`actualiz|upgrade`) // spanish:ok matches units named in Spanish
	// Units named in Spanish match too. A bare word for "copy" is not enough
	// (it also names media transcodes), only the full "backup" phrase is.
	jobBackupWords = regexp.MustCompile(`restic|borg|backup|snapshot|vzdump|kopia|rsnapshot|duplicati|rclone|copias?[-_ ]?(de[-_ ])?seguridad`) // spanish:ok matches units named in Spanish
	// Timers of the system that match the words but are not backups or
	// updates: dpkg's own database copy, apt's list refresh, PVE and PBS's
	// daily subscription and list checks, snapper's local snapshots and their
	// cleanup, housekeeping.
	jobSkip = []string{"apt-daily.service", "dpkg-db-backup.service", "pve-daily-update.service", "proxmox-backup-daily-update.service",
		"man-db.service", "logrotate.service", "fstrim.service", "e2scrub*", "xfs_scrub*", "systemd-tmpfiles-*", "snapper-*"}
	aptWords = regexp.MustCompile(`\bapt\b|unattended`)
)

func globAny(pats []string, s string) bool {
	for _, p := range pats {
		if ok, _ := path.Match(p, s); ok {
			return true
		}
	}
	return false
}

// classifyJob says whether the service is a backup, an update or neither.
// The name decides before the description: «upgrade-vm» says «snapshot»
// in its description but is an update.
func classifyJob(cfg *Config, service, desc string) string {
	switch {
	case globAny(cfg.Jobs.Ignore, service):
		return ""
	case globAny(cfg.Jobs.Update, service):
		return "update"
	case globAny(cfg.Jobs.Backup, service):
		return "backup"
	case globAny(jobSkip, service):
		return ""
	}
	name, d := strings.ToLower(strings.TrimSuffix(service, ".service")), strings.ToLower(desc)
	switch {
	case jobUpdateWords.MatchString(name):
		return "update"
	case jobBackupWords.MatchString(name):
		return "backup"
	case jobUpdateWords.MatchString(d):
		return "update"
	case jobBackupWords.MatchString(d):
		return "backup"
	}
	return ""
}

func guessTool(kind, service, desc string) string {
	s := strings.ToLower(service + " " + desc)
	if kind == "update" {
		if aptWords.MatchString(s) {
			return "apt"
		}
		return "script"
	}
	for _, t := range [][2]string{{"restic", "restic"}, {"borg", "borg"}, {"kopia", "kopia"}, {"rsnapshot", "rsync"}, {"rclone", "rclone"},
		{"rsync", "rsync"}, {"duplicati", "duplicati"}, {"vzdump", "vzdump"}, {"snapshot", "snapshot"}} {
		if strings.Contains(s, t[0]) {
			return t[1]
		}
	}
	return "script"
}

// --- systemd: runs from the journal ---

// Message ids systemd (PID 1) logs for a unit; checked on the host.
const (
	msgStarting    = "7d4958e842da4a758f6c1cdc7b36dcc5" // Starting …
	msgStarted     = "39f53479d3a045ac8e11786248231fbf" // Started …; for a oneshot, Finished …
	msgDeactivated = "7ad2d189f7e94e70a38c781354912448" // …: Deactivated successfully.
	msgUnitFailed  = "d9b373ed55a64feb8242e02dbe79a49c" // …: Failed with result 'exit-code'. (UNIT_RESULT)
	msgJobFailed   = "be02cf6855d2428ba40df7e9d022f03d" // Failed to start … (JOB_RESULT)
)

// unitJournal is what one service's journal said, read incrementally.
type unitJournal struct {
	cursor string
	inv    map[string]*invocation
	cut    bool // the last reading did not reach the end
}

// invocation accumulates one run of a service.
type invocation struct {
	start, end time.Time
	started    time.Time // for a oneshot, when its commands ended well
	ok, failed bool
	result     string // UNIT_RESULT or JOB_RESULT
	lastLine   string
	errLine    string // the last line that reads as an error
	sinceErr   int    // lines logged after errLine
	restic     agentproto.ResticStats
	copied     int64
	resticSeen bool
}

var journalCursor = regexp.MustCompile(`^[A-Za-z0-9=;_\-]{1,400}$`)

func (j *Jobs) systemdJobs(ctx context.Context, now time.Time) ([]agentproto.Job, []string) {
	timers, err := j.Timers(ctx)
	if err != nil {
		return nil, []string{"systemd: " + err.Error()}
	}
	var out []agentproto.Job
	var errs []string
	seen := map[string]bool{}
	j.mu.Lock()
	if j.units == nil {
		j.units = map[string]*unitJournal{}
	}
	j.mu.Unlock()
	tasks := map[string]agentproto.TaskDef{}
	if j.Tasks != nil {
		tasks = j.Tasks()
	}
	for _, t := range timers {
		if !ValidUnit(t.Service) || seen[t.Service] {
			continue
		}
		def, isTask := tasks[t.Service]
		kind := classifyJob(j.Cfg, t.Service, t.Description)
		switch {
		case isTask:
			kind = def.Kind
		case kind == "" && strings.HasPrefix(t.Fragment, "/etc/systemd/system/") && !globAny(j.Cfg.Jobs.Ignore, t.Service):
			// Scheduled by hand (a unit file someone wrote): shown so nothing
			// runs out of sight, even when it is no backup or update.
			kind = "task"
		}
		if kind == "" {
			continue
		}
		seen[t.Service] = true
		job, err := j.unitJob(ctx, now, t, kind)
		if err != "" {
			errs = append(errs, err)
		}
		if isTask {
			taskJob(&job, def)
		}
		out = append(out, job)
	}
	// A Farranest task whose timer is off is still Farranest's: reported without a
	// next run, with its runs (it may be started by hand).
	for svc, def := range tasks {
		if seen[svc] {
			continue
		}
		seen[svc] = true
		t := timerInfo{Service: svc, Description: def.Title}
		if j.UnitState != nil {
			j.UnitState(ctx, &t)
		}
		job, err := j.unitJob(ctx, now, t, def.Kind)
		if err != "" {
			errs = append(errs, err)
		}
		taskJob(&job, def)
		out = append(out, job)
	}
	// A service that stopped being a job is forgotten with its runs.
	j.mu.Lock()
	for s := range j.units {
		if !seen[s] {
			delete(j.units, s)
		}
	}
	j.mu.Unlock()
	return out, errs
}

// taskJob marks a job as one of Farranest's tasks.
func taskJob(job *agentproto.Job, d agentproto.TaskDef) {
	job.ID, job.Source, job.Task, job.Title, job.Schedule, job.Runnable = "task:"+d.Name, "farranest", d.Name, d.Title, d.Schedule, true
}

// unitJob reads one service's runs from its journal.
func (j *Jobs) unitJob(ctx context.Context, now time.Time, t timerInfo, kind string) (agentproto.Job, string) {
	var errMsg string
	j.mu.Lock()
	uj := j.units[t.Service]
	if uj == nil {
		uj = &unitJournal{inv: map[string]*invocation{}}
		j.units[t.Service] = uj
	}
	j.mu.Unlock()
	args := []string{"--no-pager", "--all", "-o", "json", "-u", t.Service}
	if uj.cursor != "" && journalCursor.MatchString(uj.cursor) {
		args = append(args, "--after-cursor="+uj.cursor)
	} else {
		args = append(args, "--since=@"+strconv.FormatInt(now.Add(-jobsKeep).Unix(), 10))
	}
	from := uj.cursor
	err := j.Journal(ctx, uj.read, args...)
	uj.cut = err != nil
	if err != nil {
		errMsg = "journalctl " + t.Service + ": " + err.Error()
		if uj.cursor == from && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
			// The cursor may point to a journal file already vacuumed:
			// read the whole window again next time.
			uj.cursor, uj.inv = "", map[string]*invocation{}
		}
	}
	uj.prune(now.Add(-jobsKeep))
	job := agentproto.Job{ID: "systemd:" + t.Service, Kind: kind, Source: "systemd", Tool: guessTool(kind, t.Service, t.Description),
		Title: t.Description, Unit: t.Service, Schedule: t.Schedule, Next: t.Next, Runnable: j.Cfg.CanRun(t.Service), Runs: uj.runs(t)}
	if job.Title == "" {
		job.Title = t.Service
	}
	for _, r := range job.Runs {
		if r.Restic != nil && kind == "backup" {
			job.Tool = "restic"
		}
	}
	return job, errMsg
}

// read folds journalctl -o json output into the runs.
func (u *unitJournal) read(r io.Reader) {
	br := bufio.NewReaderSize(r, 64<<10)
	for more := true; more; {
		line, _, err := readLine(br, 4<<20)
		more = err == nil
		var e map[string]any
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		if c, ok := e["__CURSOR"].(string); ok {
			u.cursor = c
		}
		str := func(k string) string { s, _ := e[k].(string); return s }
		id := str("INVOCATION_ID")
		if id == "" {
			id = str("_SYSTEMD_INVOCATION_ID")
		}
		if id == "" {
			continue
		}
		in := u.inv[id]
		if in == nil {
			if len(u.inv) >= 2*JobsMaxRuns {
				u.prune(time.Time{})
			}
			in = &invocation{}
			u.inv[id] = in
		}
		t := time.UnixMilli(journalTime(e["__REALTIME_TIMESTAMP"]))
		switch str("MESSAGE_ID") {
		case msgStarting:
			if in.start.IsZero() || t.Before(in.start) {
				in.start = t
			}
			continue
		case msgStarted:
			in.started = t
			continue
		case msgDeactivated:
			in.ok, in.end = true, t
			continue
		case msgUnitFailed:
			in.failed, in.end = true, t
			if r := str("UNIT_RESULT"); r != "" {
				in.result = r
			}
			continue
		case msgJobFailed:
			in.failed = true
			if in.end.IsZero() {
				in.end = t
			}
			if in.start.IsZero() {
				in.start = t // the job failed before it started (a dependency)
			}
			if r := str("JOB_RESULT"); r != "" && in.result == "" {
				in.result = r
			}
			continue
		}
		if str("_PID") == "1" || str("MESSAGE_ID") != "" {
			continue // other messages of systemd itself
		}
		msg := strings.TrimSpace(journalMessage(e["MESSAGE"]))
		if msg == "" {
			continue
		}
		in.lastLine = msg
		in.sinceErr++
		if errorLine.MatchString(msg) && !strings.HasPrefix(msg, "WARNING") {
			in.errLine, in.sinceErr = msg, 0
		}
		in.parseRestic(msg)
		if s, ok := strings.CutPrefix(msg, agentproto.CopiedLine); ok {
			if t, err := time.Parse(time.RFC3339, s); err == nil {
				in.copied = t.UnixMilli()
			}
		}
	}
}

// prune keeps the last JobsMaxRuns runs since before. One without a start is
// never reported.
func (u *unitJournal) prune(before time.Time) {
	for id, in := range u.inv {
		if in.start.IsZero() || in.start.Before(before) {
			delete(u.inv, id)
		}
	}
	if n := len(u.inv) - JobsMaxRuns; n > 0 {
		ids := slices.SortedFunc(maps.Keys(u.inv), func(a, b string) int { return u.inv[a].start.Compare(u.inv[b].start) })
		for _, id := range ids[:n] {
			delete(u.inv, id)
		}
	}
}

// runs turns the invocations into runs, oldest first. One without an end is
// running if it is the service's current invocation and the service is
// active; otherwise it never finished (the machine went down mid-run). A oneshot
// with RemainAfterExit=yes stays active once finished, and is deactivated when
// someone stops it: its run ended when it was started.
func (u *unitJournal) runs(t timerInfo) []agentproto.JobRun {
	out := []agentproto.JobRun{}
	for id, in := range u.inv {
		if in.start.IsZero() {
			continue // only its last lines are inside the window read
		}
		r := agentproto.JobRun{ID: id, Start: in.start.UnixMilli(), Copied: in.copied}
		if !in.end.IsZero() {
			r.End = in.end.UnixMilli()
		}
		switch {
		case !in.failed && t.Oneshot && !in.started.IsZero():
			r.Result, r.End = "ok", in.started.UnixMilli()
		case in.failed:
			r.Result = "failed"
			r.Message = joinMsg(in.result, in.reason())
		case in.ok:
			r.Result = "ok"
		case id == t.Invocation && activeState(t.ActiveState):
			r.Result = "running"
		case u.cut:
			continue // its end may be in what is still to be read
		default:
			r.Result = "failed"
			r.Message = "It did not finish: the machine shut down or rebooted midway"
		}
		if in.resticSeen {
			s := in.restic
			r.Restic = &s
		}
		out = append(out, r)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Start < out[b].Start })
	return out
}

// errorLine: a line that says what went wrong, in English or Spanish.
var errorLine = regexp.MustCompile(`(?i)error|fatal|fail|fall[aeoi]|no lleg|inesperad|abort|timeout|timed out|denied|refused|cannot|can't|unable|no such`)

// reason picks the line that explains a failure: the last one that reads as
// an error, if it came near the end (a script that fails and then cleans up
// logs the cleanup last, and «end task … OK» says nothing); otherwise the
// last line.
func (in *invocation) reason() string {
	if in.errLine != "" && in.sinceErr <= 60 {
		return in.errLine
	}
	return in.lastLine
}

func activeState(s string) bool {
	return s == "active" || s == "activating" || s == "deactivating" || s == "reloading"
}

func joinMsg(parts ...string) string {
	var keep []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			keep = append(keep, p)
		}
	}
	return clip(strings.Join(keep, ": "), 300)
}

func clip(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\t' {
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// --- restic's summary lines ---

var (
	resticSaved     = regexp.MustCompile(`^snapshot ([0-9a-f]{8,64}) saved$`)
	resticAdded     = regexp.MustCompile(`^Added to the repository: ([0-9.]+ [KMGTPE]?i?B)(?: \(([0-9.]+ [KMGTPE]?i?B) stored\))?`)
	resticProcessed = regexp.MustCompile(`^processed (\d+) files, ([0-9.]+ [KMGTPE]?i?B) in`)
)

// parseRestic adds one line of restic output to the run. A script may back
// up the same data to several repositories in one run: snapshots and added
// bytes add up (each repository receives them), files and processed bytes
// are the largest seen (it is the same data each time).
func (in *invocation) parseRestic(line string) {
	if strings.HasPrefix(line, `{"message_type":"summary"`) {
		var s struct {
			DataAdded       int64  `json:"data_added"`
			DataAddedPacked int64  `json:"data_added_packed"`
			Files           int64  `json:"total_files_processed"`
			Bytes           int64  `json:"total_bytes_processed"`
			Snapshot        string `json:"snapshot_id"`
		}
		if json.Unmarshal([]byte(line), &s) == nil {
			in.resticSeen = true
			if s.Snapshot != "" {
				in.restic.Snapshots++
			}
			in.restic.AddedBytes += s.DataAdded
			in.restic.StoredBytes += s.DataAddedPacked
			in.restic.Files = max(in.restic.Files, s.Files)
			in.restic.ProcessedBytes = max(in.restic.ProcessedBytes, s.Bytes)
		}
		return
	}
	if resticSaved.MatchString(line) {
		in.resticSeen = true
		in.restic.Snapshots++
	} else if m := resticAdded.FindStringSubmatch(line); m != nil {
		in.resticSeen = true
		in.restic.AddedBytes += parseSize(m[1])
		if m[2] != "" {
			in.restic.StoredBytes += parseSize(m[2])
		}
	} else if m := resticProcessed.FindStringSubmatch(line); m != nil {
		in.resticSeen = true
		n, _ := strconv.ParseInt(m[1], 10, 64)
		in.restic.Files = max(in.restic.Files, n)
		in.restic.ProcessedBytes = max(in.restic.ProcessedBytes, parseSize(m[2]))
	}
}

// parseSize reads restic's sizes: «155.893 MiB», «5.127 KiB», «512 B».
func parseSize(s string) int64 {
	f := strings.Fields(s)
	if len(f) != 2 {
		return 0
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0
	}
	mul := map[string]float64{"B": 1, "KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30, "TiB": 1 << 40, "PiB": 1 << 50, "EiB": 1 << 60,
		"KB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12, "PB": 1e15}[f[1]]
	return int64(v * mul)
}

// --- jobs.run ---

// ErrNotRunnable: the job's unit is not in jobs.runnable of agent.yml.
var ErrNotRunnable = fmt.Errorf("this task is not in jobs.runnable in agent.yml")

// Start runs the job now, only if agent.yml allows it.
func (j *Jobs) Start(ctx context.Context, id string) error {
	jb, ok := j.Find(id)
	if !ok {
		return fmt.Errorf("the agent does not know the task '%s'", id)
	}
	// Farranest's own tasks need no jobs.runnable: Farranest wrote them.
	farranest := jb.Task != "" && taskName.MatchString(jb.Task) && jb.Unit == TaskUnit(jb.Task)+".service"
	if jb.Unit == "" || !ValidUnit(jb.Unit) || !(farranest || j.Cfg.CanRun(jb.Unit)) || j.StartUnit == nil {
		return ErrNotRunnable
	}
	return j.StartUnit(ctx, jb.Unit)
}

// journalTime and journalMessage read journalctl -o json fields (also
// used by units.logs).
func journalTime(v any) int64 {
	if s, ok := v.(string); ok {
		if us, err := strconv.ParseInt(s, 10, 64); err == nil {
			return us / 1000
		}
	}
	return time.Now().UnixMilli()
}

// journalMessage: MESSAGE is a string, or an array of bytes when it is not UTF-8.
func journalMessage(v any) string {
	switch m := v.(type) {
	case string:
		return m
	case []any:
		b := make([]byte, 0, len(m))
		for _, x := range m {
			if f, ok := x.(float64); ok {
				b = append(b, byte(f))
			}
		}
		return strings.ToValidUTF8(string(b), "�")
	}
	return ""
}

// intervalSchedule writes a timer's monotonic triggers (TimersMonotonic,
// a(stt): base, µs, next) the way Farranest's tasks write them: «every 5min»
// from each start, «after 30min» from each end. The boot delay is left out,
// unless it is all there is: that timer runs once, at boot.
func intervalSchedule(rows [][]any) string {
	var out []string
	boot := false
	for _, r := range rows {
		if len(r) < 2 {
			continue
		}
		base, _ := r[0].(string)
		us, _ := r[1].(uint64)
		boot = boot || base == "OnBootUSec" || base == "OnStartupUSec"
		word := map[string]string{"OnUnitActiveUSec": "every", "OnUnitInactiveUSec": "after"}[base]
		if word == "" || us == 0 {
			continue
		}
		out = append(out, word+" "+spanText(time.Duration(us)*time.Microsecond))
	}
	if len(out) == 0 && boot {
		return schedBoot
	}
	return strings.Join(out, "; ")
}

// spanText: 90s → «90s», 5m → «5min», 2h → «2h», 3d → «3d».
func spanText(d time.Duration) string {
	switch {
	case d%(24*time.Hour) == 0:
		return strconv.Itoa(int(d/(24*time.Hour))) + "d"
	case d%time.Hour == 0:
		return strconv.Itoa(int(d/time.Hour)) + "h"
	case d%time.Minute == 0:
		return strconv.Itoa(int(d/time.Minute)) + "min"
	}
	return strconv.Itoa(int(d/time.Second)) + "s"
}
