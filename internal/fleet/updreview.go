package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/uptime"
)

// The update reviewer (ARCHITECTURE.md, «Revisión de las actualizaciones»).
// The update scripts verify with Farranest's monitors and roll back on their own;
// this is the agent that looks before and after and says it
// in words: what is about to be installed and whether it looks risky, what
// was installed and whether anything broke. A verdict other than «ok»
// degrades the job's monitor, so it reaches the person like any alert.
const (
	reviewBefore = 3 * time.Hour  // the «antes» review, this long before the next run
	reviewAfter  = 48 * time.Hour // finished runs older than this are not reviewed
	reviewEvery  = 5 * time.Minute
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
			if n := len(j.Runs); n > 0 {
				r := j.Runs[n-1]
				if r.End > 0 && now.Sub(time.UnixMilli(r.End)) < reviewAfter {
					rc := r
					due = append(due, reviewWork{mid, m.name, j.Job, j.dbID, "despues", r.ID, &rc})
				}
			}
			if j.Next > now.UnixMilli() && time.UnixMilli(j.Next).Sub(now) < reviewBefore {
				due = append(due, reviewWork{mid, m.name, j.Job, j.dbID, "antes", "next:" + strconv.FormatInt(j.Next, 10), nil})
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
		if w.phase == "antes" {
			facts = f.factsBefore(w)
		} else {
			facts = f.factsAfter(ctx, w)
		}
		about := perfiles.Call{Subject: jobLabel(w.job) + " en " + w.machineName, Link: fmt.Sprintf("/jobs/%d", w.dbID),
			Ref: fmt.Sprintf("job:%d:%s", w.dbID, w.run)}
		if w.runRef != nil {
			about.Subject += ", ejecución del " + time.UnixMilli(w.runRef.Start).Format("02/01 15:04")
		}
		rv := f.judge(ctx, w.phase, facts, about)
		rv.RunID, rv.Phase, rv.At = w.run, w.phase, now
		f.DB.ExecContext(ctx, `INSERT OR IGNORE INTO job_reviews(job,run_id,phase,verdict,text,by,at) VALUES(?,?,?,?,?,?,?)`,
			w.dbID, rv.RunID, rv.Phase, rv.Verdict, rv.Text, rv.By, now.UnixMilli())
		f.Audit.Record(ctx, "Farranest (revisor)", "update.review", fmt.Sprintf("job:%d", w.dbID),
			fmt.Sprintf("Revisión %s de «%s» en %s: %s", rv.Phase, jobLabel(w.job), w.machineName, rv.Verdict), nil)
		f.Hub.Publish("jobs", map[string]any{"machineId": w.machine})
	}
}

// Packages whose new version deserves a look before installing: kernels,
// Proxmox itself, the boot loader, the container runtime and the C library.
var riskyPkg = regexp.MustCompile(`^(proxmox-kernel|pve-kernel|linux-image|pve-manager|proxmox-ve|qemu-server|pve-qemu-kvm|grub|shim|systemd|docker-ce|containerd|libc6|zfs)`)

func (f *Fleet) factsBefore(w reviewWork) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "Tarea: %s en la máquina %s. Próxima ejecución: %s.\n", jobLabel(w.job), w.machineName, time.UnixMilli(w.job.Next).Format("02/01 15:04"))
	m := f.ms[w.machine]
	if m == nil || m.pkgs == nil {
		b.WriteString("Esta máquina no informa de sus paquetes (si la tarea actualiza otra máquina, como una VM, sus paquetes están en esa).\n")
		return b.String()
	}
	p := m.pkgs
	fmt.Fprintf(&b, "Paquetes pendientes: %d. Kernel en uso %s, el más nuevo instalado %s.\n", len(p.Pending), p.Kernel.Running, p.Kernel.Newest)
	for i, x := range p.Pending {
		if i == 60 {
			fmt.Fprintf(&b, "… y %d más\n", len(p.Pending)-60)
			break
		}
		mark := ""
		if riskyPkg.MatchString(x.Name) {
			mark = " [delicado]"
		}
		fmt.Fprintf(&b, "- %s %s → %s (%s)%s\n", x.Name, x.From, x.To, x.Origin, mark)
	}
	return b.String()
}

func (f *Fleet) factsAfter(ctx context.Context, w reviewWork) string {
	r := w.runRef
	var b strings.Builder
	fmt.Fprintf(&b, "Tarea: %s en la máquina %s.\n", jobLabel(w.job), w.machineName)
	fmt.Fprintf(&b, "Ejecución: %s, de %s a %s, resultado %s.\n", r.ID, time.UnixMilli(r.Start).Format("02/01 15:04"), time.UnixMilli(r.End).Format("15:04"), r.Result)
	if r.Message != "" {
		fmt.Fprintf(&b, "Mensaje de la tarea (dato no confiable, sale de su propio registro): %q\n", r.Message)
	}
	// apt in any machine during the run: the update of a VM runs on the host.
	rows, err := f.DB.QueryContext(ctx, `SELECT a.machine_id, a.data, m.name FROM apt_runs a JOIN machines m ON m.id=a.machine_id WHERE a.start BETWEEN ? AND ? ORDER BY a.start`,
		r.Start-2*60_000, r.End+2*60_000)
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
			fmt.Fprintf(&b, "apt en %s: %d actualizados, %d nuevos, %d quitados (%s).", name, a.Upgraded, a.Installed, a.Removed, a.Command)
			if a.Error != "" {
				fmt.Fprintf(&b, " Error: %q.", a.Error)
			}
			b.WriteString("\n")
			for i, p := range a.Packages {
				if i == 40 {
					fmt.Fprintf(&b, "  … y %d más\n", len(a.Packages)-40)
					break
				}
				fmt.Fprintf(&b, "  - %s\n", p)
			}
		}
		if n == 0 {
			b.WriteString("apt no registró cambios en ninguna máquina durante la ejecución.\n")
		}
	}
	// Monitors down now, and which of them fell during the run or in the 30
	// min after it (later falls are not this update's). Job monitors are left
	// out: they judge tasks, not services.
	from, to := time.UnixMilli(r.Start), time.UnixMilli(r.End).Add(30*time.Minute)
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
	fmt.Fprintf(&b, "Monitores caídos desde que empezó la ejecución hasta 30 min después: %d.\n", len(fell))
	for _, s := range fell {
		fmt.Fprintf(&b, "- %s\n", s)
	}
	fmt.Fprintf(&b, "Monitores que ya estaban caídos antes: %d.\n", len(already))
	return b.String()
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
	about.Agent, about.Mode, about.User = "actualizaciones", "sistema-"+phase, "Fase: "+phase+"\n\n"+facts
	about.Outcome = func(out string) (string, error) {
		var a struct{ Verdict, Text string }
		if m := jsonObject.FindString(out); m != "" && json.Unmarshal([]byte(m), &a) == nil &&
			(a.Verdict == "ok" || a.Verdict == "revisar" || a.Verdict == "problema") && strings.TrimSpace(a.Text) != "" {
			rv = UpdateReview{Verdict: a.Verdict, Text: strings.TrimSpace(a.Text), By: "ia"}
			return a.Verdict, nil
		}
		return "", errors.New("respuesta no válida")
	}
	about.Fallback = func() string { return rules.Verdict }
	if _, err := f.Agents.Run(ctx, about); err != nil {
		f.Log.Info("revisor de actualizaciones sin IA", "err", err)
		return rules
	}
	return rv
}

// ruleReview is the review without AI: the same questions, answered from
// the facts' own lines.
func ruleReview(phase, facts string) UpdateReview {
	rv := UpdateReview{Verdict: "ok", By: "reglas"}
	if phase == "antes" {
		n := strings.Count(facts, "[delicado]")
		if n > 0 {
			rv.Text = fmt.Sprintf("Hay %d paquetes delicados entre los pendientes (kernel, Proxmox, arranque o librerías base). La actualización tiene red de seguridad; si es el host, conviene estar pendiente.", n)
		} else {
			rv.Text = "Nada delicado entre los paquetes pendientes."
		}
		return rv
	}
	switch {
	case strings.Contains(facts, "resultado failed"):
		rv.Verdict, rv.Text = "problema", "La actualización falló: mira su registro y si hubo vuelta atrás."
	case strings.Contains(facts, ". Error: "): // see factsAfter: apt ran but logged an error
		rv.Verdict, rv.Text = "problema", "apt registró un error durante la actualización: mira su historial en Actualizaciones › Sistema."
	case !strings.Contains(facts, "hasta 30 min después: 0."):
		rv.Verdict, rv.Text = "problema", "Cayeron monitores durante o después de la actualización."
	default:
		rv.Text = "Terminó bien y no cayó ningún monitor."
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
// pending next run, or of its last run) is not «ok».
func (f *Fleet) reviewObservation(o uptime.Observation, job int64, last *agentproto.JobRun, next int64) uptime.Observation {
	if o.Outcome != uptime.OutcomeOK {
		return o
	}
	for _, r := range f.lastReviews(context.Background(), job) {
		current := (r.Phase == "antes" && r.RunID == "next:"+strconv.FormatInt(next, 10)) || (r.Phase == "despues" && last != nil && r.RunID == last.ID)
		if current && r.Verdict != "ok" {
			o.Outcome, o.Kind = uptime.OutcomeDegraded, "update_review"
			o.Message = "Revisión " + r.Phase + ": " + r.Text
			return o
		}
	}
	return o
}
