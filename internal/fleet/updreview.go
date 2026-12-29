package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/uptime"
)

// The update reviewer (docs/architecture/jobs-and-tasks.md).
// The update scripts verify with Farranest's monitors and roll back on their own;
// this is the agent that looks before and after and says it
// in words: what is about to be installed and whether it looks risky, what
// was installed and whether anything broke. A verdict other than "ok"
// degrades the job's monitor, so it reaches the person like any alert.
const (
	reviewBefore = 3 * time.Hour  // the "before" review, this long before the next run
	reviewAfter  = 48 * time.Hour // finished runs older than this are not reviewed
	reviewEvery  = 5 * time.Minute
	// The "after" review waits this long, to count what falls after the run.
	reviewSettle = 30 * time.Minute
	// A job that runs more often than this gets no "before" review.
	reviewBeforePeriod = 6 * time.Hour
)

// UpdateReview is one review of an update job.
type UpdateReview struct {
	RunID   string    `json:"runId"`
	Phase   string    `json:"phase"`   // antes | despues
	Verdict string    `json:"verdict"` // ok | revisar | problema
	Text    string    `json:"text"`
	By      string    `json:"by"` // ia | reglas
	At      time.Time `json:"at"`
}

func (f *Fleet) reviewLoop(ctx context.Context) {
	t := time.NewTicker(reviewEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		f.reviewUpdates(ctx)
	}
}

type reviewWork struct {
	machine     int64
	machineName string
	job         agentproto.Job
	dbID        int64
	phase, run  string
	runRef      *agentproto.JobRun
}

// reviewUpdates reviews what is due, one at a time (the AI is a single GPU).
func (f *Fleet) reviewUpdates(ctx context.Context) {
	now := f.clock()
	var due []reviewWork
	f.mu.Lock()
	for mid, m := range f.ms {
		for _, j := range m.jobs {
			if j.Kind != "update" || j.gone(m) {
				continue
			}
			// Once settled: the last run, and those that did since the previous pass: a
			// job may run more than once between two.
			for i, r := range j.Runs {
				age := now.Sub(time.UnixMilli(r.End))
				if r.End > 0 && age >= reviewSettle && age < reviewAfter && (i == len(j.Runs)-1 || age < reviewSettle+2*reviewEvery) {
					rc := r
					due = append(due, reviewWork{mid, m.name, j.Job, j.dbID, "after", r.ID, &rc})
				}
			}
			if j.Next > now.UnixMilli() && time.UnixMilli(j.Next).Sub(now) < reviewBefore && !frequent(j.Job) {
				due = append(due, reviewWork{mid, m.name, j.Job, j.dbID, "before", "next:" + strconv.FormatInt(j.Next, 10), nil})
			}
		}
	}
	f.mu.Unlock()
	for _, w := range due {
		if ctx.Err() != nil {
			return
		}
		var n int
		f.DB.QueryRowContext(ctx, `SELECT count(*) FROM job_reviews WHERE job=? AND run_id=? AND phase=?`, w.dbID, w.run, w.phase).Scan(&n)
		if n > 0 {
			continue
		}
		var facts string
		var quiet bool
		if w.phase == "before" {
			facts = f.factsBefore(w)
		} else {
			facts, quiet = f.factsAfter(ctx, w)
		}
		about := perfiles.Call{Subject: fmt.Sprintf("%s on machine %s", jobLabel(w.job), w.machineName), Link: fmt.Sprintf("/jobs/%d", w.dbID),
			Ref: fmt.Sprintf("job:%d:%s", w.dbID, w.run)}
		if w.runRef != nil {
			about.Subject = fmt.Sprintf("%s on machine %s, run of %s", jobLabel(w.job), w.machineName, time.UnixMilli(w.runRef.Start).Format("02/01 15:04"))
		}
		// A quiet run has nothing to judge.
		rv := UpdateReview{Verdict: "ok", By: "rules", Text: "It finished well, no package changed and no monitor went down."}
		if !quiet {
			rv = f.judge(ctx, w.phase, facts, about)
		}
		rv.RunID, rv.Phase, rv.At = w.run, w.phase, now
		f.DB.ExecContext(ctx, `INSERT OR IGNORE INTO job_reviews(job,run_id,phase,verdict,text,by,at) VALUES(?,?,?,?,?,?,?)`,
			w.dbID, rv.RunID, rv.Phase, rv.Verdict, rv.Text, rv.By, now.UnixMilli())
		if !quiet {
			f.Audit.Record(ctx, "agent:updates", "update.review", fmt.Sprintf("job:%d", w.dbID),
				reviewAudit(rv.Phase, jobLabel(w.job), w.machineName, rv.Verdict), nil)
		}
		f.Hub.Publish("jobs", map[string]any{"machineId": w.machine})
	}
}

// frequent: the job runs more often than reviewBeforePeriod, going by the
// median time between its last runs and its next one, which a few runs started
// by hand don't move. A job that never ran is not known to be.
func frequent(j agentproto.Job) bool {
	if len(j.Runs) == 0 {
		return false
	}
	var gaps []int64
	at := j.Next
	for i := len(j.Runs) - 1; i >= 0 && len(gaps) < 6; i-- {
		gaps, at = append(gaps, at-j.Runs[i].Start), j.Runs[i].Start
	}
	slices.Sort(gaps)
	return time.Duration(gaps[len(gaps)/2])*time.Millisecond < reviewBeforePeriod
}

// Packages whose new version deserves a look before installing: kernels,
// Proxmox itself, the boot loader, the container runtime and the C library.
var riskyPkg = regexp.MustCompile(`^(proxmox-kernel|pve-kernel|linux-image|pve-manager|proxmox-ve|qemu-server|pve-qemu-kvm|grub|shim|systemd|docker-ce|containerd|libc6|zfs)`)

func (f *Fleet) factsBefore(w reviewWork) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "Job: %s on machine %s. Next run: %s.\n", jobLabel(w.job), w.machineName, time.UnixMilli(w.job.Next).Format("02/01 15:04"))
	m := f.ms[w.machine]
	if m == nil || m.pkgs == nil {
		b.WriteString("This machine does not report its packages (if the job updates another machine, such as a VM, its packages are on that one).\n")
		return b.String()
	}
	p := m.pkgs
	fmt.Fprintf(&b, "Pending packages: %d. Kernel in use %s, newest installed %s.\n", len(p.Pending), p.Kernel.Running, p.Kernel.Newest)
	for i, x := range p.Pending {
		if i == 60 {
			fmt.Fprintf(&b, "… and %d more\n", len(p.Pending)-60)
			break
		}
		mark := ""
		if riskyPkg.MatchString(x.Name) {
			mark = " [risky]"
		}
		fmt.Fprintf(&b, "- %s %s → %s (%s)%s\n", x.Name, x.From, x.To, x.Origin, mark)
	}
	return b.String()
}

// factsAfter describes a finished run. quiet: it ended well without a message
// (a run that skipped something says so there), apt changed no package and
// logged no error on any machine, and no monitor fell.
func (f *Fleet) factsAfter(ctx context.Context, w reviewWork) (facts string, quiet bool) {
	r := w.runRef
	var b strings.Builder
	fmt.Fprintf(&b, "Job: %s on machine %s.\n", jobLabel(w.job), w.machineName)
	fmt.Fprintf(&b, "Run: %s, from %s to %s, result %s.\n", r.ID, time.UnixMilli(r.Start).Format("02/01 15:04"), time.UnixMilli(r.End).Format("15:04"), r.Result)
	if r.Message != "" {
		fmt.Fprintf(&b, "Job message (untrusted data, from its own log): %q\n", r.Message)
	}
	// apt in any machine during the run: the update of a VM runs on the host.
	rows, err := f.DB.QueryContext(ctx, `SELECT a.machine_id, a.data, m.name FROM apt_runs a JOIN machines m ON m.id=a.machine_id WHERE a.start BETWEEN ? AND ? ORDER BY a.start`,
		r.Start-2*60_000, r.End+2*60_000)
	unchanged := err == nil
	if err == nil {
		defer rows.Close()
		n := 0
		for rows.Next() {
			var mid int64
			var data, name string
			var a agentproto.AptRun
			if rows.Scan(&mid, &data, &name) != nil || json.Unmarshal([]byte(data), &a) != nil {
				continue
			}
			n++
			unchanged = unchanged && a.Upgraded+a.Installed+a.Removed == 0 && a.Error == ""
			fmt.Fprintf(&b, "apt on %s: %d upgraded, %d installed, %d removed (%s).", name, a.Upgraded, a.Installed, a.Removed, a.Command)
			if a.Error != "" {
				fmt.Fprintf(&b, " Error: %q.", a.Error)
			}
			b.WriteString("\n")
			for i, p := range a.Packages {
				if i == 40 {
					fmt.Fprintf(&b, "  … and %d more\n", len(a.Packages)-40)
					break
				}
				fmt.Fprintf(&b, "  - %s\n", p)
			}
		}
		if n == 0 {
			b.WriteString("apt logged no changes on any machine during the run.\n")
		}
	}
	// Monitors down now, and which of them fell during the run or in the 30
	// min after it (later falls are not this update's). Job monitors are left
	// out: they judge tasks, not services.
	from, to := time.UnixMilli(r.Start), time.UnixMilli(r.End).Add(reviewSettle)
	var fell, already []string
	for _, v := range f.Engine.Views() {
		if v.Status != uptime.StatusDown || v.ArchivedAt != nil || v.Paused || v.Type == "job" {
			continue
		}
		if v.StatusSince != nil && v.StatusSince.After(from) && v.StatusSince.Before(to) {
			fell = append(fell, v.Name+": "+v.LastMessage)
		} else {
			already = append(already, v.Name)
		}
	}
	sort.Strings(fell)
	fmt.Fprintf(&b, "Monitors that went down from the start of the run until 30 min after: %d.\n", len(fell))
	for _, s := range fell {
		fmt.Fprintf(&b, "- %s\n", s)
	}
	fmt.Fprintf(&b, "Monitors that were already down before: %d.\n", len(already))
	return b.String(), r.Result == "ok" && r.Message == "" && unchanged && len(fell) == 0
}

var jsonObject = regexp.MustCompile(`(?s)\{.*\}`)

// judge asks the update agent (mode sistema-<phase>) and falls back to rules
// when there is no AI or its answer is no good. about: the job for the
// agent's activity.
func (f *Fleet) judge(ctx context.Context, phase, facts string, about perfiles.Call) UpdateReview {
	rules := ruleReview(phase, facts)
	if f.Agents == nil {
		return rules
	}
	var rv UpdateReview
	about.Agent, about.Mode, about.User = "updates", "system-"+phase, "Phase: "+phase+"\n\n"+facts
	about.Outcome = func(out string) (string, error) {
		var a struct{ Verdict, Text string }
		if m := jsonObject.FindString(out); m != "" && json.Unmarshal([]byte(m), &a) == nil &&
			(a.Verdict == "ok" || a.Verdict == "review" || a.Verdict == "problem") && strings.TrimSpace(a.Text) != "" {
			rv = UpdateReview{Verdict: a.Verdict, Text: strings.TrimSpace(a.Text), By: "ai"}
			return a.Verdict, nil
		}
		return "", errors.New(`invalid answer: it must be a JSON object with "verdict" ("ok", "review" or "problem") and "text"`)
	}
	about.Fallback = func() string { return rules.Verdict }
	if _, err := f.Agents.Run(ctx, about); err != nil {
		f.Log.Info("update reviewer without AI", "err", err)
		return rules
	}
	return rv
}

// ruleReview is the review without AI: the same questions, answered from
// the facts' own lines.
func ruleReview(phase, facts string) UpdateReview {
	rv := UpdateReview{Verdict: "ok", By: "rules"}
	if phase == "before" {
		n := strings.Count(facts, "[risky]")
		if n > 0 {
			rv.Text = fmt.Sprintf("There are %d risky packages among the pending ones (kernel, Proxmox, boot or base libraries). The update has a safety net; if it is the host, keep an eye on it.", n)
		} else {
			rv.Text = "Nothing risky among the pending packages."
		}
		return rv
	}
	switch {
	case strings.Contains(facts, "result failed"):
		rv.Verdict, rv.Text = "problem", "The update failed: check its log and whether it rolled back."
	case strings.Contains(facts, ". Error: "): // see factsAfter: apt ran but logged an error
		rv.Verdict, rv.Text = "problem", "apt logged an error during the update: see its history in Updates › System."
	case !strings.Contains(facts, "until 30 min after: 0."):
		rv.Verdict, rv.Text = "problem", "Monitors went down during or after the update."
	default:
		rv.Text = "It finished well and no monitor went down."
	}
	return rv
}

// lastReviews: the newest review of each phase for a job.
func (f *Fleet) lastReviews(ctx context.Context, job int64) []UpdateReview {
	out := []UpdateReview{}
	rows, err := f.DB.QueryContext(ctx, `SELECT run_id,phase,verdict,text,by,at FROM job_reviews WHERE job=? ORDER BY at DESC LIMIT 20`, job)
	if err != nil {
		return out
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var r UpdateReview
		var at int64
		if rows.Scan(&r.RunID, &r.Phase, &r.Verdict, &r.Text, &r.By, &at) != nil || seen[r.Phase] {
			continue
		}
		seen[r.Phase], r.At = true, time.UnixMilli(at)
		out = append(out, r)
	}
	return out
}

// reviewObservation degrades an update job whose newest review (of the
// pending next run, or of its last run) is not "ok".
func (f *Fleet) reviewObservation(o uptime.Observation, job int64, last *agentproto.JobRun, next int64) uptime.Observation {
	if o.Outcome != uptime.OutcomeOK {
		return o
	}
	for _, r := range f.lastReviews(context.Background(), job) {
		current := (r.Phase == "before" && r.RunID == "next:"+strconv.FormatInt(next, 10)) || (r.Phase == "after" && last != nil && r.RunID == last.ID)
		if current && r.Verdict != "ok" {
			o.Outcome, o.Kind = uptime.OutcomeDegraded, "update_review"
			o.Message = reviewObsMessage(r.Phase, r.Text)
			return o
		}
	}
	return o
}

// reviewAudit and reviewObsMessage give each phase its own full sentence.
func reviewAudit(phase, job, machine, verdict string) string {
	if phase == "before" {
		return fmt.Sprintf("Review before “%s” on %s: %s", job, machine, verdict)
	}
	return fmt.Sprintf("Review after “%s” on %s: %s", job, machine, verdict)
}

func reviewObsMessage(phase, text string) string {
	if phase == "before" {
		return fmt.Sprintf("Review before: %s", text)
	}
	return fmt.Sprintf("Review after: %s", text)
}
