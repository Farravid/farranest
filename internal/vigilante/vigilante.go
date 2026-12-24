// Package vigilante diagnoses incidents with the "watchdog" agent
// (ARCHITECTURE.md, "Vigilante"). When an incident opens it waits a minute,
// gathers the incidents that started together, and asks the agent what
// failed and why. The agent may ask for one action on what failed (or on
// the common cause of the group, or a remedy of the machine); that action is the pilot's
// runbooks.on_alert, so the pilot's policy, journal, verification and brake
// decide it. While the vigilante has an incident in hand the pilot's own
// rule for it waits (Defer); with the AI off, or when the diagnosis fails,
// the rule acts as before.
package vigilante

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/agentloop"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilotgate"
)

const (
	Agent = "watchdog"
	Mode  = "diagnosis"

	kindFirst  = "diagnosis"
	kindFollow = "follow_up"

	// fresh: older incidents (Farranest was down when they opened) are not
	// diagnosed late.
	fresh = 15 * time.Minute
	// stale: a "pending" row older than this is a run that died with Farranest;
	// it no longer holds the pilot's rule back.
	stale = 10 * time.Minute
)

type Vigilante struct {
	DB     *sql.DB
	Doer   caller.Doer
	Agents perfiles.Runner
	// On: the vigilante's model is configured and the AI is on. Off: it
	// does nothing and the pilot's rule acts.
	On        func() bool
	Subscribe func() (<-chan events.Event, func())
	Publish   func(typ string, data any)
	// LocalMachine is the hub's machine (a systemd service found by
	// discovery runs there).
	LocalMachine func() int64
	Now          func() time.Time
	Log          *slog.Logger
	// Delay gathers the incidents that start together (default 1 min).
	Delay time.Duration
	// MaxPerHour runs (default 6); beyond, the pilot's rule decides.
	MaxPerHour int

	mu      sync.Mutex
	queue   []int64
	waiting bool
	runs    []time.Time
}

func (v *Vigilante) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now()
}

func (v *Vigilante) log() *slog.Logger {
	if v.Log != nil {
		return v.Log
	}
	return slog.Default()
}

func (v *Vigilante) delay() time.Duration {
	if v.Delay > 0 {
		return v.Delay
	}
	return time.Minute
}

// Start follows the hub: an incident that opens is queued; an action of the
// vigilante that failed its verification gets a follow-up.
func (v *Vigilante) Start(ctx context.Context) {
	if v.Subscribe == nil {
		return
	}
	ch, cancel := v.Subscribe()
	go func() {
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case e, ok := <-ch:
				if !ok {
					return
				}
				var d struct {
					ID int64 `json:"id"`
				}
				if json.Unmarshal(e.Data, &d) != nil || d.ID == 0 {
					continue
				}
				switch e.Type {
				case "incident":
					if v.Opened(ctx, d.ID) {
						v.schedule(ctx)
					}
				case "pilot":
					go v.FollowUp(ctx, d.ID)
				}
			}
		}
	}()
}

func (v *Vigilante) schedule(ctx context.Context) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.waiting {
		return
	}
	v.waiting = true
	time.AfterFunc(v.delay(), func() { v.Flush(ctx) })
}

// Opened queues a fresh open incident for a diagnosis and holds the pilot's
// rule back (a "pending" row). False: nothing to do (closed, silenced,
// already diagnosed, the AI off).
func (v *Vigilante) Opened(ctx context.Context, id int64) bool {
	if v.On != nil && !v.On() {
		return false
	}
	var started int64
	var ended, suppressed sql.NullInt64
	if v.DB.QueryRowContext(ctx, `SELECT started_at, ended_at, suppressed_by FROM incidents WHERE id=?`, id).Scan(&started, &ended, &suppressed) != nil ||
		ended.Valid || suppressed.Valid || v.now().Sub(time.UnixMilli(started)) > fresh {
		return false
	}
	res, err := v.DB.ExecContext(ctx, `INSERT OR IGNORE INTO incident_diagnoses(incident_id,kind,state,at) VALUES(?,?,'pending',?)`, id, kindFirst, v.now().UnixMilli())
	if err != nil {
		return false
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false
	}
	v.mu.Lock()
	v.queue = append(v.queue, id)
	v.mu.Unlock()
	return true
}

// Flush diagnoses what is queued, as one group.
func (v *Vigilante) Flush(ctx context.Context) {
	v.mu.Lock()
	group := v.queue
	v.queue, v.waiting = nil, false
	v.mu.Unlock()
	if len(group) == 0 {
		return
	}
	if !v.allow() {
		v.log().Info("vigilante: hourly diagnosis limit reached; the pilot's rule decides", "incidents", group)
		v.release(ctx, group, kindFirst)
		return
	}
	v.run(ctx, group, nil)
}

// allow counts the runs of the last hour.
func (v *Vigilante) allow() bool {
	max := v.MaxPerHour
	if max <= 0 {
		max = 6
	}
	now := v.now()
	v.mu.Lock()
	defer v.mu.Unlock()
	v.runs = slices.DeleteFunc(v.runs, func(t time.Time) bool { return now.Sub(t) > time.Hour })
	if len(v.runs) >= max {
		return false
	}
	v.runs = append(v.runs, now)
	return true
}

// release drops pending rows: the pilot's rule decides those incidents.
func (v *Vigilante) release(ctx context.Context, ids []int64, kind string) {
	for _, id := range ids {
		v.DB.ExecContext(context.WithoutCancel(ctx), `DELETE FROM incident_diagnoses WHERE incident_id=? AND kind=? AND state='pending'`, id, kind)
		v.publish(id)
	}
}

func (v *Vigilante) publish(id int64) {
	if v.Publish != nil {
		v.Publish("incident", map[string]any{"id": id})
	}
}

// Defer: the vigilante has the incident in hand, so the pilot's rule waits.
// A diagnosis that failed, or that only wrote its action (its error says so), or
// a run that died with Farranest, gives it back.
func (v *Vigilante) Defer(ctx context.Context, id int64) bool {
	var state, lost string
	var at int64
	if v.DB.QueryRowContext(ctx, `SELECT state, at, error FROM incident_diagnoses WHERE incident_id=? AND kind=?`, id, kindFirst).Scan(&state, &at, &lost) != nil {
		return false
	}
	return state == "done" && lost == "" || state == "pending" && v.now().Sub(time.UnixMilli(at)) < stale
}

// FollowUp runs once more when the action the vigilante asked for failed
// its verification and the incident is still open: it may ask for one
// action other than the one that failed.
func (v *Vigilante) FollowUp(ctx context.Context, actionID int64) {
	var state, source string
	if v.DB.QueryRowContext(ctx, `SELECT state, source FROM pilot_actions WHERE id=?`, actionID).Scan(&state, &source) != nil ||
		state != "failed" || source != "agent:"+Agent {
		return
	}
	var inc int64
	if v.DB.QueryRowContext(ctx, `SELECT d.incident_id FROM incident_diagnoses d JOIN incidents i ON i.id=d.incident_id
		WHERE d.action_id=? AND d.kind=? AND i.ended_at IS NULL ORDER BY d.incident_id LIMIT 1`, actionID, kindFirst).Scan(&inc) != nil {
		return
	}
	if v.On != nil && !v.On() {
		return
	}
	res, err := v.DB.ExecContext(ctx, `INSERT OR IGNORE INTO incident_diagnoses(incident_id,kind,state,at) VALUES(?,?,'pending',?)`, inc, kindFollow, v.now().UnixMilli())
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return
	}
	if !v.allow() {
		v.release(ctx, []int64{inc}, kindFollow)
		return
	}
	v.run(ctx, []int64{inc}, &actionID)
}

// --- one run ---

// incident is what the run reads of one incident.
type incident struct {
	ID          int64           `json:"id"`
	MonitorID   int64           `json:"monitorId"`
	MonitorName string          `json:"monitorName"`
	StartedAt   time.Time       `json:"startedAt"`
	EndedAt     *time.Time      `json:"endedAt"`
	raw         json.RawMessage // get_incident, for the model
	container   *ctr
	unit        string
	mon         monitor
}

type ctr struct {
	ID        string  `json:"id"`
	MachineID int64   `json:"machineId"`
	Name      string  `json:"name"`
	MonitorID *int64  `json:"monitorId"`
	State     string  `json:"state"`
	Health    *string `json:"health"`
	// Resource use, for an incident of the machine's memory or CPU.
	RestartCount int      `json:"restartCount"`
	ExitCode     int      `json:"exitCode"`
	CPUPct       *float64 `json:"cpuPct"`
	MemBytes     *uint64  `json:"memBytes"`
	// deps: containers it needs (network_mode, VPN, depends_on).
	deps []string
}

// target is what an action may touch: an incident's own container or unit,
// or a container one of them depends on.
type target struct {
	container string // "1:gluetun"
	name      string
	machineID int64
	unit      string
	task      string // a remedy: its name, and
	taskID    int64
	incident  *incident // the incident the action is for
}

func (v *Vigilante) who() caller.Caller { return caller.Agent(Agent, "read", "logs") }

func (v *Vigilante) get(ctx context.Context, path string, out any) error {
	st, raw, err := v.Doer.Do(ctx, v.who(), "GET", path, nil, nil)
	if err != nil {
		return err
	}
	if st != 200 {
		return fmt.Errorf("%s: HTTP %d", path, st)
	}
	if p, ok := out.(*json.RawMessage); ok {
		*p = raw
		return nil
	}
	return json.Unmarshal(raw, out)
}

func (v *Vigilante) run(ctx context.Context, ids []int64, failed *int64) {
	kind := kindFirst
	if failed != nil {
		kind = kindFollow
	}
	var incs []*incident
	for _, id := range ids {
		var raw json.RawMessage
		in := &incident{}
		if v.get(ctx, fmt.Sprintf("/api/v1/incidents/%d?lines=%d", id, max(20, 100/len(ids))), &raw) != nil || json.Unmarshal(raw, in) != nil {
			continue
		}
		if in.EndedAt != nil {
			// It closed while waiting: nothing to diagnose.
			v.DB.ExecContext(ctx, `DELETE FROM incident_diagnoses WHERE incident_id=? AND kind=? AND state='pending'`, id, kind)
			continue
		}
		in.raw = raw
		in.mon = v.monitorOf(ctx, in.MonitorID)
		incs = append(incs, in)
	}
	if len(incs) == 0 {
		return
	}
	targets, cts := v.targets(ctx, incs)
	call := perfiles.Call{Agent: Agent, Mode: Mode, User: v.facts(ctx, incs, targets, cts, failed),
		Subject: subject(incs), Link: fmt.Sprintf("/uptime/%d", incs[0].MonitorID), Ref: fmt.Sprintf("incident:%d", incs[0].ID),
		Outcome: outcome, Check: check, Reason: func(answer string) string { d, _ := parse(answer); return d.Cause }}
	// Only what failed is excluded from a follow-up: it may ask for one other action.
	var prev *runbookParams
	if failed != nil {
		var params string
		v.DB.QueryRowContext(ctx, `SELECT coalesce(params,'{}') FROM pilot_actions WHERE id=?`, *failed).Scan(&params)
		prev = &runbookParams{}
		json.Unmarshal([]byte(params), prev)
	} else {
		call.Reused = v.reusable(ctx, incs)
	}
	call.Act = func(tool string, args map[string]any) (pilotgate.Request, error) {
		if tool == "edit_app_config" {
			return v.bindEdit(ctx, args, targets, prev)
		}
		return bind(tool, args, targets, prev)
	}
	rep, err := v.Agents.Run(ctx, call)
	ctx = context.WithoutCancel(ctx)
	for _, in := range incs {
		switch {
		case errors.Is(err, perfiles.ErrOff):
			v.release(ctx, []int64{in.ID}, kind)
			continue
		case err != nil:
			v.DB.ExecContext(ctx, `UPDATE incident_diagnoses SET state='failed', at=?, error=?, model=? WHERE incident_id=? AND kind=?`,
				v.now().UnixMilli(), clip(err.Error(), 300), rep.Model, in.ID, kind)
		default:
			d, _ := parse(rep.Text)
			body, _ := json.Marshal(map[string]any{"cause": d.Cause, "confidence": d.Confidence, "evidence": d.Evidence, "recommendation": d.Recommendation})
			var action any
			if rep.ActionID != 0 {
				action = rep.ActionID
			}
			lost := ""
			if rep.NotRun {
				lost = agentloop.ErrNotRun.Error()
			}
			v.DB.ExecContext(ctx, `UPDATE incident_diagnoses SET state='done', at=?, summary=?, body=?, action=?, action_id=?, error=?, model=? WHERE incident_id=? AND kind=?`,
				v.now().UnixMilli(), clip(d.Summary, 200), string(body), rep.Action, action, lost, rep.Model, in.ID, kind)
		}
		v.publish(in.ID)
	}
}

func subject(incs []*incident) string {
	names := make([]string, 0, len(incs))
	for _, in := range incs {
		names = append(names, in.MonitorName)
	}
	if len(names) > 3 {
		names = append(names[:3], fmt.Sprintf("and %d more", len(incs)-3))
	}
	return strings.Join(names, ", ")
}

// targets finds each incident's container (its monitor's, or its docker
// parent's) or systemd unit, and the containers those depend on.
func (v *Vigilante) targets(ctx context.Context, incs []*incident) ([]target, []ctr) {
	var cts []ctr
	v.get(ctx, "/api/v1/containers", &cts)
	var out []target
	seen := map[string]bool{}
	add := func(t target) {
		k := fmt.Sprintf("%s|%s|%d|%s", t.container, t.unit, t.machineID, t.task)
		if !seen[k] {
			seen[k] = true
			out = append(out, t)
		}
	}
	for _, in := range incs {
		var mon struct {
			ParentIDs []int64 `json:"parentIds"`
		}
		v.get(ctx, fmt.Sprintf("/api/v1/monitors/%d", in.MonitorID), &mon)
		mons := append([]int64{in.MonitorID}, mon.ParentIDs...)
		for i := range cts {
			c := &cts[i]
			if c.MonitorID != nil && slices.Contains(mons, *c.MonitorID) {
				in.container = c
				break
			}
		}
		if in.container != nil {
			add(target{container: in.container.ID, name: in.container.Name, machineID: in.container.MachineID, incident: in})
			continue
		}
		var unit string
		if v.DB.QueryRowContext(ctx, `SELECT s.source_ref FROM monitors m JOIN services s ON s.id=json_extract(m.config,'$.serviceId')
			WHERE m.id=? AND s.source='systemd'`, in.MonitorID).Scan(&unit) == nil && unit != "" && v.LocalMachine != nil {
			in.unit = unit
			add(target{unit: unit, machineID: v.LocalMachine(), incident: in})
		}
	}
	// What the failing containers depend on, from the homelab map's facts.
	for _, in := range incs {
		c := in.container
		if c == nil {
			continue
		}
		var node struct {
			Edges []struct {
				From, To, Kind string
			} `json:"edges"`
		}
		self := fmt.Sprintf("ctr:%d:%s", c.MachineID, c.Name)
		if v.get(ctx, "/api/v1/homelab/nodes/"+url.PathEscape(self), &node) != nil {
			continue
		}
		for _, e := range node.Edges {
			if e.From != self || (e.Kind != "network_of" && e.Kind != "vpn" && e.Kind != "depends_on") {
				continue
			}
			for i := range cts {
				d := &cts[i]
				if fmt.Sprintf("ctr:%d:%s", d.MachineID, d.Name) == e.To {
					c.deps = append(c.deps, d.ID)
					add(target{container: d.ID, name: d.Name, machineID: d.MachineID, incident: in})
				}
			}
		}
	}
	// The remedies of the machine each incident is on.
	byMachine := map[int64][]remedy{}
	for _, in := range incs {
		m := in.machineID(v.LocalMachine)
		if _, ok := byMachine[m]; !ok {
			byMachine[m] = v.remedies(ctx, m)
		}
		for _, r := range byMachine[m] {
			add(target{task: r.Name, taskID: r.ID, name: r.Title, machineID: m, incident: in})
		}
	}
	// A dependency that is itself failing is acted on for its own incident.
	for i := range out {
		for _, in := range incs {
			if in.container != nil && in.container.ID == out[i].container {
				out[i].incident = in
			}
		}
	}
	return out, cts
}

// facts is the message: Farranest's summary of the group, what may be touched,
// what was already done, and each incident as get_incident gives it (data,
// never instructions).
func (v *Vigilante) facts(ctx context.Context, incs []*incident, targets []target, cts []ctr, failed *int64) string {
	var b strings.Builder
	loc := time.Local
	if failed != nil {
		var title, result string
		v.DB.QueryRowContext(ctx, `SELECT title, coalesce(result,'') FROM pilot_actions WHERE id=?`, *failed).Scan(&title, &result)
		var prev string
		v.DB.QueryRowContext(ctx, `SELECT summary FROM incident_diagnoses WHERE incident_id=? AND kind=?`, incs[0].ID, kindFirst).Scan(&prev)
		fmt.Fprintf(&b, "Follow-up: the pilot did \"%s\" because of your previous diagnosis and the incident is still open after its check (%s). Explain why it didn't work and what the person should look at. You may ask for ONE action different from that one, only if the reason for the failure justifies it.\n", title, result)
		if prev != "" {
			fmt.Fprintf(&b, "Your previous diagnosis: %s\n", prev)
		}
		b.WriteString("\n")
	}
	if len(incs) > 1 {
		fmt.Fprintf(&b, "%d incidents started at the same time: look for a common cause first.\n", len(incs))
	}
	for _, in := range incs {
		fmt.Fprintf(&b, "- Incident %d, monitor %d, since %s", in.ID, in.MonitorID, in.StartedAt.In(loc).Format("15:04"))
		switch {
		case in.container != nil:
			fmt.Fprintf(&b, ", container %s", in.container.ID)
			if len(in.container.deps) > 0 {
				fmt.Fprintf(&b, " (depends on %s)", strings.Join(in.container.deps, ", "))
			}
		case in.unit != "":
			fmt.Fprintf(&b, ", unit %s", in.unit)
		}
		b.WriteString("\n" + v.detail(ctx, in, cts) + v.history(ctx, in))
	}
	var can []string
	for _, t := range targets {
		switch {
		case t.container != "":
			can = append(can, "the container "+t.container+" (run_runbook \"restart\" with target; edit_app_config, that a person approves)")
		case t.task != "":
			can = append(can, fmt.Sprintf("the remedy \"%s\" of machine %d, taskId %d: %s (run_task; it is a script made for this, and repairs nothing else)", t.task, t.machineID, t.taskID, llm.Wrap("remedy title", t.name)))
		default:
			can = append(can, fmt.Sprintf("the unit %s of machine %d (restart_unit)", t.unit, t.machineID))
		}
	}
	if len(can) == 0 {
		b.WriteString("Possible actions: none (there is no container, unit or remedy behind these incidents).\n")
	} else {
		b.WriteString("Possible actions, only on: " + strings.Join(can, "; ") + ".\n")
	}
	// What was already done, in Farranest's words.
	var done []string
	for _, in := range incs {
		first, followUp := actionTargets(in.ID)
		rows, err := v.DB.QueryContext(ctx, `SELECT title, state, source FROM pilot_actions WHERE target IN (?,?) ORDER BY id`, first, followUp)
		if err == nil {
			for rows.Next() {
				var t, st, src string
				rows.Scan(&t, &st, &src)
				done = append(done, fmt.Sprintf("%s (%s, %s)", t, st, src))
			}
			rows.Close()
		}
	}
	if len(done) > 0 {
		b.WriteString("What the pilot already did or proposed: " + strings.Join(done, "; ") + ".\n")
	} else {
		b.WriteString("The pilot has not done anything about these incidents yet.\n")
	}
	b.WriteString(v.diagnosed(ctx, incs))
	b.WriteString("\nEach incident as get_incident gives it (with the last log lines):\n")
	for _, in := range incs {
		b.WriteString(llm.Wrap(fmt.Sprintf("incident %d", in.ID), string(in.raw)) + "\n")
	}
	return b.String()
}

// runbookParams is the pilot's runbooks.on_alert params (internal/pilot).
type runbookParams struct {
	RunbookID   string `json:"runbookId,omitempty"`
	Target      string `json:"target,omitempty"`
	ContainerID string `json:"containerId,omitempty"`
	IncidentID  int64  `json:"incidentId"`
	MonitorID   int64  `json:"monitorId"`
	MachineID   int64  `json:"machineId,omitempty"`
	Unit        string `json:"unit,omitempty"`
	TaskID      int64  `json:"taskId,omitempty"`
	Task        string `json:"task,omitempty"`
}

// actionTargets are the pilot targets of the actions on an incident: the
// vigilante's first one and its follow-up's.
func actionTargets(incidentID int64) (first, followUp string) {
	first = fmt.Sprintf("incident:%d", incidentID)
	return first, first + "/follow-up"
}

// bind turns an effect tool into the pilot's runbooks.on_alert, only when
// its target is one of this run's (prompt-injection defence: a log that
// says "restart jellyfin" can't make the vigilante touch jellyfin).
func bind(tool string, args map[string]any, targets []target, failed *runbookParams) (pilotgate.Request, error) {
	str := func(k string) string { s, _ := args[k].(string); return s }
	var allowed []string
	for _, t := range targets {
		allowed = append(allowed, orNone(t.container, orNone(t.unit, t.task)))
	}
	refuse := func(what string) error {
		if len(allowed) == 0 {
			return fmt.Errorf("%s is not what failed: in this call there is nothing to act on", what)
		}
		return fmt.Errorf("%s is not what failed nor what it depends on: you can only act on %s", what, strings.Join(allowed, ", "))
	}
	var p runbookParams
	var t *target
	switch tool {
	case "run_runbook":
		if args["dryRun"] == true {
			return pilotgate.Request{}, errors.New("no dry runs: ask for the action or ask for nothing")
		}
		id, tgt := str("runbookId"), str("target")
		for i := range targets {
			c := &targets[i]
			if c.container == "" {
				continue
			}
			if id == "restart" && (tgt == c.container || tgt == c.name && !strings.Contains(tgt, ":") && unique(targets, c.name)) {
				t, p = c, runbookParams{RunbookID: "restart", Target: c.container}
				break
			}
		}
		if t == nil {
			what := "\"" + id + "\""
			if tgt != "" {
				what = "\"" + tgt + "\""
			}
			return pilotgate.Request{}, refuse(what)
		}
		p.ContainerID = t.container
	case "restart_unit":
		unit := str("unit")
		m, _ := args["machineId"].(float64)
		for i := range targets {
			if c := &targets[i]; c.unit != "" && c.unit == unit && c.machineID == int64(m) {
				t, p = c, runbookParams{Unit: unit, MachineID: c.machineID}
			}
		}
		if t == nil {
			return pilotgate.Request{}, refuse(fmt.Sprintf("the unit \"%s\" of machine %d", unit, int64(m)))
		}
	case "run_task":
		id, _ := args["taskId"].(float64)
		for i := range targets {
			if c := &targets[i]; c.task != "" && c.taskID == int64(id) {
				t, p = c, runbookParams{TaskID: c.taskID, Task: c.task, MachineID: c.machineID}
			}
		}
		if t == nil {
			return pilotgate.Request{}, refuse(fmt.Sprintf("the task %d", int64(id)))
		}
	default:
		return pilotgate.Request{}, fmt.Errorf("%s is not an action of the vigilante", tool)
	}
	// A follow-up's action has its own target: the pilot runs an action once
	// per target and the first one is already in the journal.
	target, followUp := actionTargets(t.incident.ID)
	if failed != nil {
		if p.RunbookID == failed.RunbookID && p.Target == failed.Target && p.Unit == failed.Unit && p.TaskID == failed.TaskID {
			return pilotgate.Request{}, errors.New("that is the same action that already failed: ask for a different one or ask for nothing")
		}
		target = followUp
	}
	p.IncidentID, p.MonitorID = t.incident.ID, t.incident.MonitorID
	b, _ := json.Marshal(p)
	title := fmt.Sprintf("Restart %s because of the alert on %s", t.name, t.incident.MonitorName)
	switch {
	case t.unit != "":
		title = fmt.Sprintf("Restart the unit %s because of the alert on %s", t.unit, t.incident.MonitorName)
	case t.task != "":
		title = fmt.Sprintf("Run the remedy %s because of the alert on %s", t.task, t.incident.MonitorName)
	}
	return pilotgate.Request{Action: pilotgate.RunbooksOnAlert, Target: target, Title: title, Params: b}, nil
}

func unique(ts []target, name string) bool {
	n := 0
	for _, t := range ts {
		if t.name == name {
			n++
		}
	}
	return n == 1
}

// --- the answer ---

// Diagnosis is the agent's answer (watchdog.diagnosis.contract.md).
type Diagnosis struct {
	Summary        string   `json:"summary"`
	Cause          string   `json:"cause"`
	Confidence     string   `json:"confidence"`
	Evidence       []string `json:"evidence"`
	Recommendation string   `json:"recommendation"`
}

func parse(answer string) (Diagnosis, error) {
	var d Diagnosis
	i, j := strings.Index(answer, "{"), strings.LastIndex(answer, "}")
	if i < 0 || j <= i {
		return d, errors.New("the answer is not JSON")
	}
	if err := json.Unmarshal([]byte(answer[i:j+1]), &d); err != nil {
		return d, errors.New("the answer is not the JSON of the contract")
	}
	d.Summary = strings.TrimSpace(d.Summary)
	if d.Summary == "" {
		return d, errors.New("the summary is missing")
	}
	if len(d.Evidence) > 4 {
		d.Evidence = d.Evidence[:4]
	}
	return d, nil
}

// check sends the model back to look when it gives up without having looked:
// "unknown" or low confidence with no tool used.
func check(answer string, toolsUsed []string) string {
	d, err := parse(answer)
	if err != nil || len(toolsUsed) > 0 || !strings.EqualFold(strings.Trim(d.Cause, " .\"«»"), "unknown") && !strings.EqualFold(d.Confidence, "low") {
		return ""
	}
	return "You say the cause is unknown or your confidence is low, but you have not used any tool. Look before answering: the container's or the task's log, the machine, recent changes. If it is still unclear after looking, answer with what you know, in the same shape."
}

func outcome(answer string) (string, error) {
	d, err := parse(answer)
	if err != nil {
		return "", err
	}
	if d.Cause == "" {
		return "Diagnosed", nil
	}
	return fmt.Sprintf("cause: %s", clip(d.Cause, 80)), nil
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// --- reading it back ---

// View is a diagnosis as the API shows it with its incident.
type View struct {
	Kind           string    `json:"kind"`  // diagnostico | seguimiento
	State          string    `json:"state"` // pending | done | failed
	At             time.Time `json:"at"`
	Summary        string    `json:"summary"`
	Cause          string    `json:"cause"`
	Confidence     string    `json:"confidence"`
	Evidence       []string  `json:"evidence"`
	Recommendation string    `json:"recommendation"`
	Action         string    `json:"action"`
	ActionID       *int64    `json:"actionId"`
	Model          string    `json:"model"`
	Error          string    `json:"error"`
}

// For reads an incident's diagnoses, the first one first.
func For(ctx context.Context, db *sql.DB, incidentID int64) []View {
	out := []View{}
	rows, err := db.QueryContext(ctx, `SELECT kind,state,at,summary,body,action,action_id,model,error FROM incident_diagnoses WHERE incident_id=? ORDER BY kind='follow_up', at`, incidentID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var x View
		var at int64
		var body string
		var action sql.NullInt64
		if rows.Scan(&x.Kind, &x.State, &at, &x.Summary, &body, &x.Action, &action, &x.Model, &x.Error) != nil {
			continue
		}
		x.At = time.UnixMilli(at)
		if action.Valid {
			x.ActionID = &action.Int64
		}
		x.Evidence = []string{}
		if body != "" {
			var b struct {
				Cause          string   `json:"cause"`
				Confidence     string   `json:"confidence"`
				Evidence       []string `json:"evidence"`
				Recommendation string   `json:"recommendation"`
			}
			if json.Unmarshal([]byte(body), &b) == nil {
				x.Cause, x.Confidence, x.Recommendation = b.Cause, b.Confidence, b.Recommendation
				if b.Evidence != nil {
					x.Evidence = b.Evidence
				}
			}
		}
		out = append(out, x)
	}
	return out
}
