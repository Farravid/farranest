package agent

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// Proxmox VE and Proxmox Backup Server keep one line per finished task in
// their task index, and the ones still running (or just finished) in
// «active». Both are read as files: no API token, no root.
const (
	pveTaskIndex   = "/var/log/pve/tasks/index"
	pveTaskActive  = "/var/log/pve/tasks/active"
	pveJobsCfg     = "/etc/pve/jobs.cfg"
	pbsTaskArchive = "/var/log/proxmox-backup/tasks/archive"
	pbsTaskActive  = "/var/log/proxmox-backup/tasks/active"
	pbsCfgDir      = "/etc/proxmox-backup"
)

// task is one line of a task index.
type task struct {
	upid    string
	pid     int
	start   time.Time
	typ, id string
	end     time.Time
	status  string
	running bool
}

var hex8 = regexp.MustCompile(`^[0-9A-Fa-f]{8}$`)

// parseUPID reads «UPID:node:pid:pstart:start:type:id:user:» (PVE) or
// «UPID:node:pid:pstart:taskid:start:type:id:user:» (PBS, one field more).
func parseUPID(s string) (task, bool) {
	if !strings.HasPrefix(s, "UPID:") {
		return task{}, false
	}
	f := strings.Split(strings.TrimPrefix(s, "UPID:"), ":")
	var pid, start, typ, id string
	switch len(f) {
	case 8: // PVE, with the trailing empty field
		pid, start, typ, id = f[1], f[3], f[4], f[5]
	case 9: // PBS
		pid, start, typ, id = f[1], f[4], f[5], f[6]
	default:
		return task{}, false
	}
	// A PID fits in 32 bits; a longer field is not a UPID.
	p, err1 := strconv.ParseInt(pid, 16, 32)
	st, err2 := strconv.ParseInt(start, 16, 64)
	if err1 != nil || err2 != nil {
		return task{}, false
	}
	return task{upid: s, pid: int(p), start: time.Unix(st, 0), typ: typ, id: unescapeTaskID(id)}, true
}

var taskEscape = regexp.MustCompile(`\\x([0-9a-fA-F]{2})`)

// unescapeTaskID undoes systemd-style escaping: «main\x2dstore».
func unescapeTaskID(s string) string {
	return taskEscape.ReplaceAllStringFunc(s, func(m string) string {
		b, _ := strconv.ParseUint(m[2:], 16, 8)
		return string(rune(b))
	})
}

// parseTaskLine reads «UPID ENDHEX STATUS…»; in «active» there may be a
// saved flag before the end, and no end while the task runs.
func parseTaskLine(line string) (task, bool) {
	f := strings.Fields(line)
	if len(f) == 0 {
		return task{}, false
	}
	t, ok := parseUPID(f[0])
	if !ok {
		return task{}, false
	}
	for i := 1; i < len(f); i++ {
		if hex8.MatchString(f[i]) {
			e, _ := strconv.ParseInt(f[i], 16, 64)
			t.end = time.Unix(e, 0)
			t.status = strings.Join(f[i+1:], " ")
			return t, true
		}
	}
	t.running = true
	return t, true
}

// readTasks merges the index and the active list; a task in both keeps the
// line that has an end.
func (j *Jobs) readTasks(files ...string) []task {
	by := map[string]task{}
	for _, f := range files {
		fh, err := os.Open(filepath.Join(j.Root, f))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(fh)
		for sc.Scan() {
			t, ok := parseTaskLine(sc.Text())
			if !ok {
				continue
			}
			if old, ok := by[t.upid]; ok && !old.running {
				continue
			}
			by[t.upid] = t
		}
		fh.Close()
	}
	out := make([]task, 0, len(by))
	for _, t := range by {
		out = append(out, t)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].start.Before(out[b].start) })
	return out
}

func (j *Jobs) taskRun(t task) agentproto.JobRun {
	r := agentproto.JobRun{ID: t.upid, Start: t.start.UnixMilli()}
	switch {
	case t.running && j.Alive != nil && j.Alive(t.pid):
		r.Result = "running"
		return r
	case t.running:
		r.Result, r.Message = "failed", "It did not finish: the process no longer exists"
		return r
	}
	r.End = t.end.UnixMilli()
	switch {
	case t.status == "OK":
		r.Result = "ok"
	case strings.HasPrefix(t.status, "WARNINGS"):
		r.Result, r.Message = "warning", clip(t.status, 300)
	default:
		r.Result, r.Message = "failed", clip(t.status, 300)
	}
	return r
}

// section is one block of a Proxmox section config («type: name» and
// indented «key value» lines).
type section struct {
	typ, name string
	kv        map[string]string
}

func (j *Jobs) readSections(p string) []section {
	b, err := os.ReadFile(filepath.Join(j.Root, p))
	if err != nil {
		return nil
	}
	var out []section
	for _, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if line[0] != ' ' && line[0] != '\t' {
			typ, name, ok := strings.Cut(line, ":")
			if ok {
				out = append(out, section{typ: strings.TrimSpace(typ), name: strings.TrimSpace(name), kv: map[string]string{}})
			}
			continue
		}
		if len(out) == 0 {
			continue
		}
		k, v, _ := strings.Cut(strings.TrimSpace(line), " ")
		out[len(out)-1].kv[k] = strings.TrimSpace(v)
	}
	return out
}

// pveJobs: one job per guest backed up with vzdump.
func (j *Jobs) pveJobs(now time.Time) []agentproto.Job {
	tasks := j.readTasks(pveTaskIndex, pveTaskActive)
	from := now.Add(-jobsKeep)
	by := map[string]*agentproto.Job{}
	var order []string
	cfg := j.readSections(pveJobsCfg)
	for _, t := range tasks {
		if t.typ != "vzdump" {
			continue
		}
		key := t.id
		if key == "" {
			key = "all"
		}
		jb := by[key]
		if jb == nil {
			title := "Backup of several VMs (vzdump)"
			if t.id != "" {
				title = fmt.Sprintf("Backup of VM %s (vzdump)", t.id)
			}
			jb = &agentproto.Job{ID: "vzdump:" + key, Kind: "backup", Source: "pve", Tool: "vzdump", Title: title, Runs: []agentproto.JobRun{}}
			if s, ok := vzdumpSection(cfg, t.id); ok {
				jb.Schedule = s.kv["schedule"]
				if st := s.kv["storage"]; st != "" && t.id != "" {
					jb.Title = fmt.Sprintf("Backup of VM %s to %s (vzdump)", t.id, st)
				}
			}
			by[key] = jb
			order = append(order, key)
		}
		if t.start.Before(from) {
			continue
		}
		jb.Runs = append(jb.Runs, j.taskRun(t))
	}
	out := make([]agentproto.Job, 0, len(order))
	for _, k := range order {
		out = append(out, *by[k])
	}
	return out
}

// vzdumpSection finds the scheduled backup job of /etc/pve/jobs.cfg that
// covers the guest (vmid list, or «all 1»).
func vzdumpSection(cfg []section, id string) (section, bool) {
	for _, s := range cfg {
		if s.typ != "vzdump" || s.kv["enabled"] == "0" {
			continue
		}
		if s.kv["all"] == "1" {
			return s, true
		}
		for _, v := range strings.Split(s.kv["vmid"], ",") {
			if strings.TrimSpace(v) == id && id != "" {
				return s, true
			}
		}
	}
	return section{}, false
}

var pbsJobTitles = map[string]string{
	"garbage_collection": "Garbage collection of %s",
	"prunejob":           "Prune of %s",
	"verificationjob":    "Verification of %s",
}

// pbs reads the datastores and the jobs that keep them: garbage collection,
// prune and verify. The backups themselves are reported by whoever makes
// them (vzdump, a script), not again here.
func (j *Jobs) pbs(now time.Time) ([]agentproto.Job, []agentproto.BackupStore, []string) {
	stores := j.readSections(filepath.Join(pbsCfgDir, "datastore.cfg"))
	if len(stores) == 0 {
		return nil, nil, nil
	}
	schedules := map[string]string{} // "type:store" → schedule
	for _, s := range stores {
		if s.typ == "datastore" && s.kv["gc-schedule"] != "" {
			schedules["garbage_collection:"+s.name] = s.kv["gc-schedule"]
		}
	}
	for _, f := range [][2]string{{"prune.cfg", "prunejob"}, {"verification.cfg", "verificationjob"}} {
		for _, s := range j.readSections(filepath.Join(pbsCfgDir, f[0])) {
			if st := s.kv["store"]; st != "" && s.kv["schedule"] != "" {
				schedules[f[1]+":"+st] = s.kv["schedule"]
			}
		}
	}
	from := now.Add(-jobsKeep)
	by := map[string]*agentproto.Job{}
	var order []string
	var lastGC time.Time
	for _, t := range j.readTasks(pbsTaskArchive, pbsTaskActive) {
		title, ok := pbsJobTitles[t.typ]
		if !ok {
			continue
		}
		store, _, _ := strings.Cut(t.id, ":")
		key := t.typ + ":" + store
		jb := by[key]
		if jb == nil {
			jb = &agentproto.Job{ID: "pbs:" + key, Kind: "backup", Source: "pbs", Tool: "pbs", Title: fmt.Sprintf(title, store), Schedule: schedules[key], Runs: []agentproto.JobRun{}}
			by[key] = jb
			order = append(order, key)
		}
		if t.typ == "garbage_collection" && t.start.After(lastGC) {
			lastGC = t.start
		}
		if t.start.Before(from) {
			continue
		}
		jb.Runs = append(jb.Runs, j.taskRun(t))
	}
	jobs := make([]agentproto.Job, 0, len(order))
	for _, k := range order {
		jobs = append(jobs, *by[k])
	}
	var out []agentproto.BackupStore
	var errs []string
	for _, s := range stores {
		if s.typ != "datastore" || s.kv["path"] == "" {
			continue
		}
		st := agentproto.BackupStore{Kind: "pbs", Name: s.name, Path: s.kv["path"], Groups: []agentproto.BackupGroup{}}
		dir := filepath.Join(j.Root, st.Path)
		if j.Statfs != nil {
			if t, u, err := j.Statfs(dir); err == nil {
				st.TotalBytes, st.UsedBytes = t, u
			} else {
				errs = append(errs, "datastore "+s.name+": "+err.Error())
			}
		}
		st.GC = readGCStatus(filepath.Join(dir, ".gc-status"))
		st.Groups = backupGroups(dir)
		out = append(out, st)
	}
	return jobs, out, errs
}

func readGCStatus(p string) *agentproto.PBSGC {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var g struct {
		UPID     string `json:"upid"`
		Index    int64  `json:"index-data-bytes"`
		Disk     int64  `json:"disk-bytes"`
		Removed  int64  `json:"removed-bytes"`
		Pending  int64  `json:"pending-bytes"`
		StillBad int64  `json:"still-bad"`
	}
	if json.Unmarshal(b, &g) != nil {
		return nil
	}
	out := &agentproto.PBSGC{IndexBytes: g.Index, DiskBytes: g.Disk, RemovedBytes: g.Removed, PendingBytes: g.Pending, StillBad: g.StillBad}
	if t, ok := parseUPID(g.UPID); ok {
		out.At = t.start.UnixMilli()
	}
	return out
}

// backupGroups lists <store>/{vm,ct,host}/<id>/<RFC3339 snapshot> at the
// root and one namespace level down (<store>/ns/<ns>/…).
func backupGroups(dir string) []agentproto.BackupGroup {
	out := []agentproto.BackupGroup{}
	scan := func(base, ns string) {
		for _, typ := range []string{"vm", "ct", "host"} {
			ids, _ := os.ReadDir(filepath.Join(base, typ))
			for _, id := range ids {
				if !id.IsDir() {
					continue
				}
				snaps, _ := os.ReadDir(filepath.Join(base, typ, id.Name()))
				g := agentproto.BackupGroup{NS: ns, Type: typ, ID: id.Name()}
				for _, s := range snaps {
					t, err := time.Parse(time.RFC3339, s.Name())
					if !s.IsDir() || err != nil {
						continue
					}
					ms := t.UnixMilli()
					if g.Count == 0 || ms < g.First {
						g.First = ms
					}
					if ms > g.Last {
						g.Last = ms
					}
					g.Count++
				}
				if g.Count > 0 {
					out = append(out, g)
				}
			}
		}
	}
	scan(dir, "")
	nss, _ := os.ReadDir(filepath.Join(dir, "ns"))
	for _, ns := range nss {
		if ns.IsDir() {
			scan(filepath.Join(dir, "ns", ns.Name()), ns.Name())
		}
	}
	return out
}
