package fleet

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/uptime"
)

// The other repositories of a backup plan (3-2-1). Each one is a task of its
// own on the machine, started by the plan's script once its backup is made
// and checked: it takes the snapshots there with restic copy. Being a
// separate unit, its failure can't touch the plan's backup, and it has its
// own runs, log, monitor and alert.

// copyTimeout ends a slow or hung copy before a daily plan starts it again.
// The next copy goes on from what was uploaded.
const copyTimeout = "20h"

// copyLate is how long a good backup may stay without reaching another
// repository: the copy starts as it ends, so this is only for the wait.
const copyLate = 2 * time.Hour

var copyName = regexp.MustCompile(`^copy-[0-9]+-[0-9a-f]{8}$`)

// CopyTaskName is the task that copies plan's snapshots to repo. It has to
// fit in a task name whatever the plan is called.
func CopyTaskName(plan string, repo int64) string {
	return fmt.Sprintf("copy-%d-%x", repo, sha256.Sum256([]byte(plan)))[:len("copy--")+len(strconv.FormatInt(repo, 10))+8]
}

// copyOptions are restic's -o for a copy, which apply to both repositories.
func copyOptions(src, dst agentproto.ResticRepo) ([]string, error) {
	const ssh, conns = "sftp.command=", "rclone.connections="
	opt := func(r agentproto.ResticRepo, prefix string) string {
		// "sftp.command" on a local folder does nothing there, but in a copy it
		// would reach the other repository.
		backend, _, _ := strings.Cut(prefix, ".")
		for _, o := range r.Options {
			if strings.HasPrefix(o, prefix) && strings.HasPrefix(r.URL, backend+":") {
				return o
			}
		}
		return ""
	}
	var out []string
	a, b := opt(src, ssh), opt(dst, ssh)
	if a != b && strings.HasPrefix(src.URL, "sftp:") && strings.HasPrefix(dst.URL, "sftp:") {
		return nil, ErrTaskInvalid{"restic cannot copy between two sftp repositories when one has its own sftp.command: that option would apply to both. Set the key and the host in root's ssh config and add the repository without the option"}
	}
	if o := max(a, b); o != "" {
		out = append(out, o)
	}
	// The lowest of the two: more connections than one remote takes break it.
	if a, b := opt(src, conns), opt(dst, conns); a != "" && b != "" {
		out = append(out, min(a, b))
	} else if o := max(a, b); o != "" {
		out = append(out, o)
	}
	return out, nil
}

// copyScript takes the plan's snapshots from src to dst. It never creates
// dst, and it deletes there (retention) only after it has seen the newest
// snapshot arrive and the repository pass its check.
func copyScript(p *agentproto.BackupPlan, src, dst agentproto.ResticRepo, dstID int64) (string, error) {
	opts, err := copyOptions(src, dst)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("#!/usr/bin/env bash")
	w("# Written by Farranest from the backup plan \"%s\": change the plan, not this script.", p.Tag)
	w("# Takes the snapshots of the plan's repository to another one.")
	w("set -euo pipefail")
	w("export HOME=/root # restic cache, rclone.conf and root's ssh keys")
	w("export RESTIC_REPOSITORY=%s", q(dst.URL))
	w("export RESTIC_PASSWORD_FILE=%s", q(dst.PasswordFile))
	w("export RESTIC_FROM_REPOSITORY=%s", q(src.URL))
	w("export RESTIC_FROM_PASSWORD_FILE=%s", q(src.PasswordFile))
	b.WriteString("R=(restic")
	for _, o := range opts {
		b.WriteString(" -o " + q(o))
	}
	w(")")
	w(`from() { RESTIC_REPOSITORY="$RESTIC_FROM_REPOSITORY" RESTIC_PASSWORD_FILE="$RESTIC_FROM_PASSWORD_FILE" "${R[@]}" --no-lock "$@"; }`)
	w("TAG=%s", q(p.Tag))
	w("HOST=$(uname -n)")
	w(`log() { echo "[$(date +%%H:%%M:%%S)] $*"; }`)
	w("renice -n 10 $$ >/dev/null; ionice -c 3 -p $$ # stay out of the way of what runs on the machine")
	w("")
	w(`for f in "$RESTIC_FROM_PASSWORD_FILE" "$RESTIC_PASSWORD_FILE"; do`)
	w(`  [ -s "$f" ] || { log "repository password file missing: $f"; exit 1; }`)
	w(`done`)
	// Shared with other copies and with the plans that back up here, which can
	// write at the same time. The maintenance below needs it alone.
	lock := copyLock(dstID)
	w("exec 7>%s", q(lock))
	w(`flock -s -w 21600 7 || { log "the maintenance of $RESTIC_REPOSITORY has taken over 6 h"; exit 1; }`)
	busy := `{ log "the backup is in $RESTIC_REPOSITORY, but that was in use for 6 h and could not be checked"; exit 1; }`
	if dst.Lock == "" || dst.Lock == lock {
		w(`maintenance() { flock -w 21600 7 || %s; }`, busy)
	} else {
		w("exec 8>%s", q(dst.Lock))
		w(`# Both locks or none: a plan that has one of them may be waiting for the other.`)
		w(`maintenance() {`)
		w(`  local end=$((SECONDS + 21600))`)
		w(`  while [ "$SECONDS" -lt "$end" ]; do`)
		w(`    if flock -w 60 7; then`)
		w(`      flock -n 8 && return 0`)
		w(`      flock -u 7`)
		w(`    fi`)
		w(`    sleep 5`)
		w(`  done`)
		w(`  %s`, busy)
		w(`}`)
	}

	V := ""
	if strings.HasPrefix(src.URL, "rclone:") || strings.HasPrefix(dst.URL, "rclone:") {
		V = "watched "
		w("")
		writeWatched(w)
	}

	w("")
	w(`# This repository is never created here: a disk that is not mounted or a remote`)
	w(`# that does not answer must not become an empty repository that looks like a copy.`)
	w(`repo_id() { grep -oE '"id": *"[0-9a-f]{64}"' | grep -oE '[0-9a-f]{64}'; }`)
	w(`FROM_ID=$(from cat config | repo_id) || { log "cannot open the plan's repository $RESTIC_FROM_REPOSITORY"; exit 1; }`)
	w(`TO_ID=$("${R[@]}" --no-lock cat config | repo_id) || { log "cannot open $RESTIC_REPOSITORY: check that it is mounted or reachable. Nothing was created there"; exit 1; }`)
	w(`[ "$FROM_ID" != "$TO_ID" ] || { log "both are the same repository: this is not another copy"; exit 1; }`)
	w("")
	w(`# The snapshot that has to be there at the end. restic copy ends well when it finds nothing to copy.`)
	w(`SNAP=$(from ls latest --json --tag "$TAG" --host "$HOST" / | sed -n 1p) || SNAP=`)
	w(`ID=$(grep -oE '"original":"[0-9a-f]{64}"' <<<"$SNAP" || grep -oE '"id":"[0-9a-f]{64}"' <<<"$SNAP") || { log "no snapshot tagged $TAG of $HOST in $RESTIC_FROM_REPOSITORY"; exit 1; }`)
	w(`ID=${ID%%\"}; ID=${ID##*\"}`)
	w(`DAY=$(date -d "$(grep -oE '"time":"[0-9]{4}-[0-9]{2}-[0-9]{2}' <<<"$SNAP" | cut -c9-)" +%%u) # of the backup: the copy can end after midnight`)
	w("")
	w(unlockStale)
	w(`log "copy"`)
	w(`# --no-lock is about the plan's repository: a lock there would stop its next backup.`)
	w(`%s"${R[@]}" copy --no-lock --tag "$TAG" --host "$HOST"`, V)
	w(`"${R[@]}" snapshots --json --tag "$TAG" --host "$HOST" | grep -E "\"(original|id)\":\"$ID\"" >/dev/null || { log "snapshot ${ID:0:8} is NOT in $RESTIC_REPOSITORY"; exit 1; }`)
	w(`echo "%s$(grep -oE '"time":"[^"]+"' <<<"$SNAP" | cut -d'"' -f4)" # Farranest reads this line`, agentproto.CopiedLine)
	w("")
	w(`maintenance`)
	w(unlockStale + " # again: something else may have been killed during the copy")
	w(`# Before the retention: with damaged data here, the older snapshots stay.`)
	w(`log "check"`)
	if p.ReadDataOn > 0 {
		readData := "--read-data"
		if p.ReadDataPct > 0 {
			readData = fmt.Sprintf("--read-data-subset=%d%%", p.ReadDataPct)
		}
		w(`if [ "$DAY" = %d ]; then`, p.ReadDataOn)
		w(`  %s"${R[@]}" check %s`, V, readData)
		w(`else`)
		w(`  %s"${R[@]}" check`, V)
		w(`fi`)
	} else {
		w(`%s"${R[@]}" check`, V)
	}
	if keep := keepFlags(p.Keep); keep != "" {
		w("")
		w(`log "retention"`)
		w(`"${R[@]}" forget --tag "$TAG" --host "$HOST" --group-by host,tags%s`, keep)
		if p.PruneOn > 0 {
			w(`if [ "$DAY" = %d ]; then`, p.PruneOn)
			w(`  log "cleanup"`)
			w(`  %s"${R[@]}" prune`, V)
			w(`fi`)
		} else {
			w(`log "cleanup"`)
			w(`%s"${R[@]}" prune`, V)
		}
	}
	w(`log "done"`)
	return b.String(), nil
}

// writeCopies fills in the script of each copy of the plan.
func (f *Fleet) writeCopies(ctx context.Context, machine int64, p *agentproto.BackupPlan, src agentproto.ResticRepo) error {
	seen := map[int64]bool{p.Repo: true}
	for i, c := range p.CopyTo {
		if seen[c.Repo] {
			return ErrTaskInvalid{"Each repository of a backup can be there only once"}
		}
		seen[c.Repo] = true
		dst, err := f.machineRepo(ctx, machine, c.Repo)
		if err != nil {
			return err
		}
		if p.CopyTo[i].Script, err = copyScript(p, src, dst, c.Repo); err != nil {
			return err
		}
	}
	return nil
}

// checkSharedTag refuses a plan that would mix its snapshots with another
// plan's in a repository that one of them only gets copies of: each would
// apply its retention to the other's.
func (f *Fleet) checkSharedTag(ctx context.Context, machine int64, d *agentproto.TaskDef) error {
	rows, err := f.taskRows(ctx, "WHERE machine_id=?", machine)
	if err != nil {
		return err
	}
	for _, r := range rows {
		o := r.def.Plan
		if o == nil || r.def.Name == d.Name || o.Tag != d.Plan.Tag {
			continue
		}
		clash := copiesTo(o, d.Plan.Repo)
		for _, c := range d.Plan.CopyTo {
			clash = clash || o.Repo == c.Repo || copiesTo(o, c.Repo)
		}
		if clash {
			return ErrTaskInvalid{fmt.Sprintf("The backup “%s” has the same tag in one of these repositories: give this one another tag", r.def.Title)}
		}
	}
	return nil
}

func copiesTo(p *agentproto.BackupPlan, repo int64) bool {
	return slices.ContainsFunc(p.CopyTo, func(c agentproto.PlanCopy) bool { return c.Repo == repo })
}

func hasCopies(d agentproto.TaskDef) bool { return d.Plan != nil && len(d.Plan.CopyTo) > 0 }

// copyTasks are the tasks that take a plan's snapshots to its other
// repositories.
func copyTasks(d agentproto.TaskDef, repoNames map[int64]string) []agentproto.TaskDef {
	if !hasCopies(d) {
		return nil
	}
	var out []agentproto.TaskDef
	for _, c := range d.Plan.CopyTo {
		title := d.Title + " → " + repoNames[c.Repo]
		if len(title) > 200 { // the agent's limit
			title = strings.ToValidUTF8(title[:196], "") + "…"
		}
		out = append(out, agentproto.TaskDef{Name: CopyTaskName(d.Name, c.Repo), Title: title, Kind: "backup", Schedule: "manual",
			Enabled: d.Enabled, Timeout: copyTimeout, Requires: d.Requires, RequiresMounts: d.RequiresMounts, Script: c.Script})
	}
	return out
}

func (f *Fleet) repoNames(ctx context.Context) map[int64]string {
	out := map[int64]string{}
	rows, err := f.DB.QueryContext(ctx, `SELECT id,name FROM backup_repos`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var n string
		if rows.Scan(&id, &n) == nil {
			out[id] = n
		}
	}
	return out
}

// unlockStale removes the locks of restic processes that were killed, which
// check, forget and prune stop at. It keeps those of living ones.
const unlockStale = `"${R[@]}" unlock || log "could not remove old locks"`

func copyLock(repo int64) string { return fmt.Sprintf("/run/lock/farranest-repo-%d.lock", repo) }

// copyLocks is what a plan has to know of the copies made on its machine.
type copyLocks struct {
	repo int64    // the plan's repository, when it also gets copies
	slow []string // locks that a copy's maintenance can hold for hours
}

func (f *Fleet) copyLocks(ctx context.Context, machine int64, d *agentproto.TaskDef) (copyLocks, error) {
	var l copyLocks
	rows, err := f.taskRows(ctx, "WHERE machine_id=?", machine)
	if err != nil {
		return l, err
	}
	plans := []*agentproto.BackupPlan{d.Plan}
	for _, r := range rows {
		if r.def.Plan != nil && r.def.Name != d.Name {
			plans = append(plans, r.def.Plan)
		}
	}
	for _, p := range plans {
		for _, c := range p.CopyTo {
			dst, err := f.machineRepo(ctx, machine, c.Repo)
			if err != nil {
				return l, err
			}
			if c.Repo == d.Plan.Repo {
				l.repo = c.Repo
			}
			if dst.Lock != "" {
				l.slow = append(l.slow, dst.Lock)
			}
		}
	}
	return l, nil
}

// syncCopyLocks writes again the other plans of a machine that share a
// repository or a lock with a copy: their saved scripts are from before it.
// One that no longer shares them keeps the locks, which do no harm. It goes on
// if the person closes the page: nothing else would write the rest.
func (f *Fleet) syncCopyLocks(ctx context.Context, machine int64) {
	ctx = context.WithoutCancel(ctx)
	rows, err := f.taskRows(ctx, "WHERE machine_id=?", machine)
	if err != nil {
		f.Log.Error("could not look for plans that share a repository with a copy", "machine", machine, "err", err)
		return
	}
	for _, r := range rows {
		if r.def.Plan == nil {
			continue
		}
		l, err := f.copyLocks(ctx, machine, &r.def)
		if err == nil && (l.repo != 0 || len(l.slow) > 0) {
			_, err = f.UpdateTask(ctx, r.id, r.version, r.def, false, "system")
		}
		if err != nil {
			f.Log.Error("could not write a plan again after adding a copy", "task", r.def.Name, "machine", machine, "err", err)
		}
	}
}

// --- what was copied and when ---

// BackupPlace is one repository of a plan that saves to several.
type BackupPlace struct {
	RepoID   int64  `json:"repoId"`
	RepoName string `json:"repoName"`
	// Primary: the backup goes here; the others get copies of it.
	Primary bool `json:"primary"`
	// JobID is the job that writes here (0 until the agent reports it).
	JobID  int64         `json:"jobId,omitempty"`
	Status uptime.Status `json:"status"`
	// GoodAt is when the newest good backup that is in this repository was
	// made (Unix ms), not when it was copied; 0 when there is none.
	GoodAt int64 `json:"goodAt,omitempty"`
}

// planRef is a plan with several repositories, as its jobs need it.
type planRef struct {
	taskID  int64
	name    string
	plan    *agentproto.BackupPlan
	savedAt time.Time
}

func planKey(machine int64, task string) string { return strconv.FormatInt(machine, 10) + "/" + task }

// plansWithCopies: by machine and task name, under the plan's own name and
// those of its copies.
func (f *Fleet) plansWithCopies(ctx context.Context) map[string]*planRef {
	out := map[string]*planRef{}
	rows, err := f.DB.QueryContext(ctx, `SELECT id,machine_id,name,def,updated_at FROM tasks WHERE json_extract(def,'$.plan.copyTo[0]') IS NOT NULL`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var machine, at int64
		var def string
		var d agentproto.TaskDef
		r := &planRef{}
		if rows.Scan(&r.taskID, &machine, &r.name, &def, &at) != nil || json.Unmarshal([]byte(def), &d) != nil || !hasCopies(d) {
			continue
		}
		r.plan, r.savedAt = d.Plan, time.UnixMilli(at)
		out[planKey(machine, r.name)] = r
		for _, c := range d.Plan.CopyTo {
			out[planKey(machine, CopyTaskName(r.name, c.Repo))] = r
		}
	}
	return out
}

func goodRun(r agentproto.JobRun) bool { return r.Result == "ok" || r.Result == "warning" }

// lastGood is the newest run that ended well.
func lastGood(runs []agentproto.JobRun) *agentproto.JobRun {
	for i := len(runs) - 1; i >= 0; i-- {
		if goodRun(runs[i]) {
			return &runs[i]
		}
	}
	return nil
}

// copiedAt is when the newest good backup that the copy job has taken to its
// repository was made, by the date of the snapshot that the newest good copy
// saw there. The copy's own time says nothing: it can start before a backup
// ends and take the one before.
func copiedAt(plan, copies []agentproto.JobRun) int64 {
	c := lastGood(copies)
	if c == nil {
		return 0
	}
	for i := len(plan) - 1; i >= 0; i-- {
		if r := plan[i]; goodRun(r) && r.Start <= c.Copied {
			return r.Start
		}
	}
	return 0
}

// copyObservation judges the copy of a plan to another repository. Its own
// result comes first; then, that the newest good backup has got there, which
// a copy that never starts would not tell. A plan just saved waits for its
// next backup.
func copyObservation(j agentproto.Job, plan []agentproto.JobRun, savedAt, now, upSince time.Time) uptime.Observation {
	o := JobObservation(j, now, upSince)
	at := copiedAt(plan, j.Runs)
	age := ""
	if at > 0 {
		age = uptime.HumanDuration(now.Sub(time.UnixMilli(at)))
	}
	if o.Outcome == uptime.OutcomeFail {
		if at > 0 {
			o.Message = fmt.Sprintf("The copy to this repository is failing. Its newest good backup is from %s ago. %s", age, o.Message)
		} else {
			o.Message = fmt.Sprintf("The copy to this repository is failing and it has no good backup yet. %s", o.Message)
		}
		return o
	}
	if c := lastGood(j.Runs); c != nil && c.Copied == 0 {
		// Not inconclusive: that would keep a monitor that was up as it was.
		o.Outcome, o.Kind = uptime.OutcomeDegraded, "job_overdue"
		o.Message = "The agent does not say which backup it copied, so this copy cannot be trusted: update the agent with install.sh"
		return o
	}
	if n := len(j.Runs); n > 0 && j.Runs[n-1].Result == "running" {
		return o
	}
	if b := lastGood(plan); b != nil && b.Start > savedAt.UnixMilli() && at < b.Start && now.Sub(later(time.UnixMilli(b.End), upSince)) > copyLate {
		o.Outcome, o.Kind = uptime.OutcomeFail, "job_overdue"
		if at > 0 {
			o.Message = fmt.Sprintf("The last backup has not been copied to this repository: its newest good one is from %s ago", age)
		} else {
			o.Message = "The last backup has not been copied to this repository, which has no good one yet"
		}
		return o
	}
	if len(j.Runs) == 0 {
		o.Message = "The first copy starts when the next backup ends"
		return o
	}
	if o.Kind == "job_short" {
		// Most copies are short after the first ones, and the script has
		// checked that the backup got there.
		last := j.Runs[len(j.Runs)-1]
		o.Outcome, o.Kind = uptime.OutcomeOK, ""
		o.Message = fmt.Sprintf("Fine %s ago", uptime.HumanDuration(now.Sub(time.UnixMilli(last.Start))))
	}
	return o
}

// withPlaces adds, to the jobs of plans with several repositories, what
// each repository has. all are the machine's jobs in memory.
func (f *Fleet) withPlaces(vs []JobView, refs map[string]*planRef, repos map[int64]string, mons map[string]uptime.View) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range vs {
		ref, m := refs[planKey(vs[i].MachineID, vs[i].Task)], f.ms[vs[i].MachineID]
		if vs[i].Task == "" || ref == nil || m == nil {
			continue
		}
		byTask := map[string]*jobState{}
		for _, j := range m.jobs {
			if j.Task != "" && !j.gone(m) {
				byTask[j.Task] = j
			}
		}
		status := func(j *jobState) uptime.Status {
			if v, ok := mons[strconv.FormatInt(j.dbID, 10)]; ok {
				return v.Status
			}
			return uptime.StatusUnknown
		}
		main := BackupPlace{RepoID: ref.plan.Repo, RepoName: repos[ref.plan.Repo], Primary: true, Status: uptime.StatusUnknown}
		var runs []agentproto.JobRun
		if j := byTask[ref.name]; j != nil {
			runs, main.JobID, main.Status = j.Runs, j.dbID, status(j)
			if r := lastGood(runs); r != nil {
				main.GoodAt = r.Start
			}
		}
		vs[i].TaskID = ref.taskID
		vs[i].Places = []BackupPlace{main}
		for _, c := range ref.plan.CopyTo {
			p := BackupPlace{RepoID: c.Repo, RepoName: repos[c.Repo], Status: uptime.StatusUnknown}
			if j := byTask[CopyTaskName(ref.name, c.Repo)]; j != nil {
				p.JobID, p.Status, p.GoodAt = j.dbID, status(j), copiedAt(runs, j.Runs)
			}
			vs[i].Places = append(vs[i].Places, p)
		}
	}
}
