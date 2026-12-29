// Package vigilante diagnoses incidents with the "watchdog" agent
// (docs/architecture/watchdog.md). When an incident opens it waits a minute,
// gathers the incidents that started together, and asks the agent what
// failed and why. The agent may ask for one action on what failed (or on
// the common cause of the group, or a remedy of the machine); that action is the pilot's
// runbooks.on_alert, so the pilot's policy, journal, verification and brake
// decide it. While the vigilante has an incident in hand the pilot's own
// rule for it waits (Defer); with the AI off, or when the diagnosis fails,
// the rule acts as before.
package vigilante

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/farravid/farranest/internal/agentloop"
	"github.com/farravid/farranest/internal/appedit"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/uptime"
)

const (
	Agent = "watchdog"
	Mode  = "diagnosis"

	kindFirst  = "diagnosis"
	kindFollow = "follow_up"

	// fresh: older incidents (Farranest was down when they opened) are not
	// diagnosed late.
	fresh = 15 * time.Minute
)

// retryAfter is how long after each failure of the AI its diagnosis is asked
// again, while the incident is open; the last one repeats.
var retryAfter = []time.Duration{2 * time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour}

type Vigilante struct {
	DB     *sql.DB
	Doer   caller.Doer
	Agents perfiles.Runner
	// On: the vigilante's model is configured and the AI is on. Off: it
	// does nothing and the pilot's rule acts.
	On        func() bool
	Subscribe func() (<-chan events.Event, func())
	Publish   func(typ string, data any)
	// Notify tells people that the AI did not finish and the case is theirs.
	Notify func(notify.Notification)
	// LocalMachine is the hub's machine (a systemd service found by
	// discovery runs there).
	LocalMachine func() int64
	Now          func() time.Time
	Log          *slog.Logger
	// Delay gathers the incidents that start together (default 1 min).
	Delay time.Duration
	// Every is how often a failed diagnosis is looked for (default 30 s).
	Every time.Duration
	// MaxPerHour runs (default 6); beyond, the pilot's rule decides.
	MaxPerHour int

	mu      sync.Mutex
	queue   []int64
	waiting bool
	runs    []time.Time
	// hand counts, by incident, the diagnoses queued or under way.
	hand map[int64]int
	// retrying: a pass of Retry is under way.
	retrying atomic.Bool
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
	// Nothing runs yet: a pending diagnosis is one that died with Farranest.
	v.DB.ExecContext(ctx, `UPDATE incident_diagnoses SET state='failed', error=`+unlessTold+`, tries=tries+1, retry_at=? WHERE state='pending'`,
		errDied, v.now().Add(retryAfter[0]).UnixMilli())
	go func() {
		defer cancel()
		tick := time.NewTicker(cmp.Or(v.Every, 30*time.Second))
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				// Not here: the model takes minutes, and an event nobody reads is lost.
				go v.Retry(ctx)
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
	// The same monitor went down again while what was done about it is still
	// being checked: that check fails, and its follow-up takes this incident.
	var busy int
	v.DB.QueryRowContext(ctx, `SELECT count(*) FROM pilot_actions a JOIN incidents i ON i.id=? WHERE a.source=? AND a.state IN ('applying','verifying')
		AND json_extract(a.params,'$.monitorId')=i.monitor_id AND json_extract(a.params,'$.incidentId')<>i.id`, id, "agent:"+Agent).Scan(&busy)
	if busy > 0 {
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
	v.hold([]int64{id}, 1)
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
	defer v.hold(group, -1)
	if !v.allow() {
		v.log().Info("vigilante: hourly diagnosis limit reached; the pilot's rule decides", "incidents", group)
		v.later(ctx, group, kindFirst, errLimit)
		return
	}
	v.run(ctx, group, kindFirst, nil)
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

// refund gives back the last run allow counted: it diagnosed nothing.
func (v *Vigilante) refund() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if n := len(v.runs); n > 0 {
		v.runs = v.runs[:n-1]
	}
}

// Retry asks again for the diagnoses the AI failed to make and for those sweep
// finds, once their time comes and while their incident is open. Meanwhile the
// pilot's rule acts: what it did is waited for, and told to the model.
func (v *Vigilante) Retry(ctx context.Context) {
	if !v.retrying.CompareAndSwap(false, true) {
		return
	}
	defer v.retrying.Store(false)
	if v.On != nil && !v.On() {
		return
	}
	v.sweep(ctx)
	for _, kind := range []string{kindFirst, kindFollow} {
		for v.retryGroup(ctx, kind) {
		}
	}
}

// retryGroup asks again for the oldest diagnosis that is due, with those of the
// incidents that started together with it. False: none is due, or none may run.
func (v *Vigilante) retryGroup(ctx context.Context, kind string) bool {
	rows, err := v.DB.QueryContext(ctx, `SELECT d.incident_id, i.started_at FROM incident_diagnoses d JOIN incidents i ON i.id=d.incident_id
		WHERE d.kind=? AND d.state='failed' AND d.retry_at<=? AND i.ended_at IS NULL AND i.suppressed_by IS NULL
		AND NOT EXISTS (SELECT 1 FROM pilot_actions a WHERE a.state IN ('applying','verifying') AND json_extract(a.params,'$.monitorId')=i.monitor_id)
		ORDER BY i.started_at, d.incident_id`, kind, v.now().UnixMilli())
	if err != nil {
		return false
	}
	var ids []int64
	var first int64
	for rows.Next() {
		var id, started int64
		rows.Scan(&id, &started)
		if len(ids) == 0 {
			first = started
		}
		if started-first <= v.delay().Milliseconds() {
			ids = append(ids, id)
		}
	}
	rows.Close()
	if len(ids) == 0 || !v.allow() {
		return false
	}
	var failed *int64
	for _, id := range ids {
		if _, err := v.DB.ExecContext(ctx, `UPDATE incident_diagnoses SET state='pending', at=? WHERE incident_id=? AND kind=?`, v.now().UnixMilli(), id, kind); err != nil {
			return false // still due: the next pass
		}
		in := &incident{ID: id}
		var started int64
		v.DB.QueryRowContext(ctx, `SELECT monitor_id, started_at FROM incidents WHERE id=?`, id).Scan(&in.MonitorID, &started)
		in.StartedAt = time.UnixMilli(started)
		if acts, _ := v.tried(ctx, in); failed == nil && len(acts) > 0 {
			failed = &acts[0]
		}
	}
	v.run(ctx, ids, kind, failed)
	return true
}

// maxReopened is how many times a diagnosis is asked again because its
// incident opened again.
const maxReopened = 3

// settled is what an incident has to close by itself after an action that ended,
// when another incident's monitor said that it worked.
const settled = 5 * time.Minute

const (
	errLimit  = "the hourly limit of diagnoses was reached"
	errLost   = "Farranest could not read the incident or keep the diagnosis"
	ErrClosed = "the alert closed before the diagnosis"
	errAgain  = "the alert opened again"
	errDied   = "Farranest restarted before the diagnosis ended"
	errOver   = "The alert is still open after what was tried: a person has to look at it"
	// forPerson goes before the AI's second error in a row, and marks that
	// people were told.
	forPerson = "The AI did not finish after two tries, so this one is for a person: "
	// unlessTold keeps that mark when a try ends for another reason.
	unlessTold = `iif(error LIKE '` + forPerson + `%', error, ?)`
)

// sweep keeps the rule of the open incidents the vigilante took: each has a
// diagnosis under way or with a retry, or an action that lives, or an end
// written for it. What it finds loose, whatever the reason, goes back to Retry:
//   - a pending diagnosis nobody is making;
//   - one whose incident closed before its action was applied, and opened again;
//   - an action that ended with the incident open: its follow-up. A job's
//     alert is the exception: it stays open until its next run.
//
// Each is asked again maxReopened times at most; then its end is written.
func (v *Vigilante) sweep(ctx context.Context) {
	now := v.now()
	rows, err := v.DB.QueryContext(ctx, `SELECT d.incident_id, d.kind, d.reopened, CASE
			WHEN d.state='pending' THEN iif(d.at<?,'lost','')
			WHEN d.state='failed' AND d.retry_at IS NOT NULL OR d.reopened>? THEN ''
			WHEN a.state='skipped' OR a.id IS NULL AND d.state='done' AND d.retry_at IS NOT NULL THEN 'again'
			WHEN coalesce(a.verified_at,0)>? OR json_extract(m.config,'$.type')='job' AND json_extract(a.params,'$.taskId')>0 THEN ''
			WHEN a.state='done' OR d.kind=? AND (a.state='failed' OR a.`+undoneByPilot+`) THEN 'tried'
			ELSE '' END AS loose
		FROM incident_diagnoses d JOIN incidents i ON i.id=d.incident_id JOIN monitors m ON m.id=i.monitor_id LEFT JOIN pilot_actions a ON a.id=d.action_id
		WHERE i.ended_at IS NULL AND i.suppressed_by IS NULL AND loose<>''
		AND (d.kind=? OR NOT EXISTS (SELECT 1 FROM incident_diagnoses f WHERE f.incident_id=d.incident_id AND f.kind=?))`,
		now.Add(-time.Minute).UnixMilli(), maxReopened, now.Add(-settled).UnixMilli(), kindFirst, kindFollow, kindFollow)
	if err != nil {
		return
	}
	type row struct {
		id          int64
		kind, loose string
		reopened    int
	}
	var found []row
	for rows.Next() {
		var r row
		if rows.Scan(&r.id, &r.kind, &r.reopened, &r.loose) == nil {
			found = append(found, r)
		}
	}
	rows.Close()
	for _, r := range found {
		switch {
		case r.loose == "lost":
			v.mu.Lock()
			held := v.hand[r.id] > 0
			v.mu.Unlock()
			if held {
				continue
			}
			v.later(ctx, []int64{r.id}, r.kind, errLost)
		case r.loose == "tried" && r.kind == kindFirst:
			v.DB.ExecContext(ctx, `INSERT OR IGNORE INTO incident_diagnoses(incident_id,kind,state,at,error,retry_at) VALUES(?,?,'failed',?,?,?)`,
				r.id, kindFollow, now.UnixMilli(), errAgain, now.UnixMilli())
		case r.loose == "tried" || r.reopened == maxReopened:
			v.DB.ExecContext(ctx, `UPDATE incident_diagnoses SET error=?, retry_at=NULL, reopened=? WHERE incident_id=? AND kind=?`, errOver, maxReopened+1, r.id, r.kind)
			v.publish(r.id)
		default:
			v.DB.ExecContext(ctx, `UPDATE incident_diagnoses SET state='failed', error=?, retry_at=?, reopened=reopened+1 WHERE incident_id=? AND kind=?`, errAgain, now.UnixMilli(), r.id, r.kind)
		}
	}
}

// later leaves pending diagnoses to Retry; meanwhile the pilot's rule acts.
func (v *Vigilante) later(ctx context.Context, ids []int64, kind, why string) {
	for _, id := range ids {
		var tries int
		v.DB.QueryRowContext(ctx, `SELECT tries FROM incident_diagnoses WHERE incident_id=? AND kind=?`, id, kind).Scan(&tries)
		v.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE incident_diagnoses SET state='failed', at=?, error=`+unlessTold+`, tries=tries+1, retry_at=? WHERE incident_id=? AND kind=? AND state='pending'`,
			v.now().UnixMilli(), why, v.now().Add(retryAfter[min(tries, len(retryAfter)-1)]).UnixMilli(), id, kind)
		v.publish(id)
	}
}

// hold notes that the diagnoses of ids are in hand (1) or no longer (-1).
func (v *Vigilante) hold(ids []int64, n int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.hand == nil {
		v.hand = map[int64]int{}
	}
	for _, id := range ids {
		if v.hand[id] += n; v.hand[id] == 0 {
			delete(v.hand, id)
		}
	}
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
// a run that died with Farranest (Start fails it), gives it back; one still
// thinking doesn't, however long it takes.
func (v *Vigilante) Defer(ctx context.Context, id int64) bool {
	var n int
	v.DB.QueryRowContext(ctx, `SELECT count(*) FROM incident_diagnoses WHERE incident_id=? AND (state='done' AND error='' OR state='pending')`, id).Scan(&n)
	return n > 0
}

// FollowUp runs once more when the action the vigilante asked for failed
// its verification (and was undone, if it could be) and the monitor is still
// down, in the same incident or in a new one: it may ask for one action other
// than those that failed.
func (v *Vigilante) FollowUp(ctx context.Context, actionID int64) {
	var inc int64
	if v.DB.QueryRowContext(ctx, `SELECT n.id FROM pilot_actions a JOIN incident_diagnoses d ON d.action_id=a.id
		JOIN incidents i ON i.id=d.incident_id JOIN incidents n ON n.monitor_id=i.monitor_id AND n.id>=i.id AND n.ended_at IS NULL AND n.suppressed_by IS NULL
		WHERE a.id=? AND a.source=? AND (a.state='failed' OR a.`+undoneByPilot+`) ORDER BY n.id LIMIT 1`, actionID, "agent:"+Agent).Scan(&inc) != nil {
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
		v.later(ctx, []int64{inc}, kindFollow, errLimit)
		return
	}
	v.run(ctx, []int64{inc}, kindFollow, &actionID)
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
	parents     []int64 // the monitors its own hangs from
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
	StartedAt    string   `json:"startedAt"`
	CPUPct       *float64 `json:"cpuPct"`
	MemBytes     *uint64  `json:"memBytes"`
	// deps: containers it needs (network_mode, VPN, depends_on). fine: those
	// of them that work.
	deps, fine []string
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
	// One of the hands (hands.go) instead of the above.
	guest    string // "qemu/101"
	revert   int64  // the update run to go back from, on
	to       string // what it goes back to
	back     *pilotgate.Step
	fix      *fix
	code     int    // what the app answers its monitor
	revertOf string // the container of revert or fix, for its pilot label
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

func (v *Vigilante) run(ctx context.Context, ids []int64, kind string, failed *int64) {
	v.hold(ids, 1)
	defer v.hold(ids, -1)
	var incs []*incident
	for _, id := range ids {
		var raw json.RawMessage
		in := &incident{}
		if v.get(ctx, fmt.Sprintf("/api/v1/incidents/%d?lines=%d", id, max(20, 100/len(ids))), &raw) != nil || json.Unmarshal(raw, in) != nil {
			continue // sweep finds it
		}
		if in.EndedAt != nil {
			// Nothing to diagnose, unless it opens again.
			v.later(ctx, []int64{id}, kind, ErrClosed)
			continue
		}
		in.raw = raw
		in.mon = v.monitorOf(ctx, in.MonitorID)
		incs = append(incs, in)
	}
	if len(incs) == 0 {
		v.refund()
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
		var r pilotgate.Request
		var err error
		if tool == "edit_app_config" {
			r, err = v.bindEdit(ctx, args, targets, prev)
		} else if tool == "run_command" {
			r, err = v.bindCommand(ctx, args, incs, prev)
		} else {
			r, err = bind(tool, args, targets, prev)
		}
		if err != nil {
			return r, err
		}
		return v.place(ctx, r)
	}
	rep, err := v.Agents.Run(ctx, call)
	if err != nil && ctx.Err() != nil && rep.ActionID == 0 {
		return // Farranest is stopping: Start finds it pending and asks again
	}
	ctx = context.WithoutCancel(ctx)
	var down *agentloop.Failure
	if errors.As(err, &down) {
		v.refund()
	}
	// An action asked for an incident that had closed was not even written down:
	// with one of them open, now or later, sweep asks again.
	var again any
	for _, in := range incs {
		var closed bool
		if v.DB.QueryRowContext(ctx, `SELECT ended_at IS NOT NULL FROM incidents WHERE id=?`, in.ID).Scan(&closed); closed && rep.ActionID == 0 {
			again = v.now().UnixMilli()
		}
	}
	var left []*incident // the AI failed twice in a row on them, and nobody was told yet
	for _, in := range incs {
		switch {
		case errors.Is(err, perfiles.ErrOff):
			v.release(ctx, []int64{in.ID}, kind)
			continue
		case err != nil:
			var tries int
			var before string
			var retry any
			why := err.Error()
			v.DB.QueryRowContext(ctx, `SELECT tries, error FROM incident_diagnoses WHERE incident_id=? AND kind=?`, in.ID, kind).Scan(&tries, &before)
			if down != nil && rep.ActionID == 0 {
				again := tries > 0 && !slices.Contains([]string{"", errLimit, errLost, ErrClosed, errAgain, errDied}, before)
				told := strings.HasPrefix(before, forPerson)
				if again && !told {
					// Closed meanwhile, it is nobody's case: if it opens again, it is asked again.
					v.DB.QueryRowContext(ctx, `SELECT ended_at IS NULL FROM incidents WHERE id=?`, in.ID).Scan(&again)
				}
				// The AI may be back later; one that does not get to an answer won't.
				if !again || down.Why != agentloop.Answer {
					retry = v.now().Add(retryAfter[min(tries, len(retryAfter)-1)]).UnixMilli()
				}
				if again {
					why = forPerson + why
					if !told {
						left = append(left, in)
					}
				}
			}
			var action any
			if rep.ActionID != 0 {
				action = rep.ActionID
			}
			v.DB.ExecContext(ctx, `UPDATE incident_diagnoses SET state='failed', at=?, error=?, model=?, tries=?, retry_at=?, action=?, action_id=? WHERE incident_id=? AND kind=?`,
				v.now().UnixMilli(), clip(why, 300), rep.Model, tries+1, retry, rep.Action, action, in.ID, kind)
		default:
			d, _ := parse(rep.Text)
			body, _ := json.Marshal(map[string]any{"cause": d.Cause, "confidence": d.Confidence, "evidence": d.Evidence,
				"ruledOut": d.RuledOut, "looked": looked(rep.Steps), "recommendation": d.Recommendation})
			var action any
			if rep.ActionID != 0 {
				action = rep.ActionID
			}
			lost := ""
			if rep.NotRun {
				lost = agentloop.ErrNotRun.Error()
			}
			v.DB.ExecContext(ctx, `UPDATE incident_diagnoses SET state='done', at=?, summary=?, body=?, action=?, action_id=?, error=?, model=?, retry_at=? WHERE incident_id=? AND kind=?`,
				v.now().UnixMilli(), clip(d.Summary, 200), string(body), rep.Action, action, lost, rep.Model, again, in.ID, kind)
		}
		v.publish(in.ID)
	}
	if len(left) > 0 && v.Notify != nil {
		v.Notify(notify.Notification{Kind: "agent.unfinished", Severity: notify.SeverityWarning, Tags: []string{"warning"},
			Title: fmt.Sprintf("The AI did not finish with the alert on %s", subject(left)), Message: clip(forPerson+err.Error(), 300),
			MonitorID: left[0].MonitorID, Click: call.Link})
	}
}

// looked is what the call read, in order and once each: Farranest's own record of
// it, not the model's.
func looked(steps []perfiles.Step) []string {
	out := []string{}
	for _, s := range steps {
		if p, ok := perfiles.Get(Agent); ok && slices.Contains(p.Modes[0].Effects, s.Tool) {
			continue
		}
		l := s.Tool
		var args map[string]any
		if json.Unmarshal([]byte(s.Args), &args) == nil {
			for _, k := range slices.Sorted(maps.Keys(args)) {
				l += fmt.Sprintf(" %s=%v", k, args[k])
			}
		}
		if l = clip(l, 120); !slices.Contains(out, l) && len(out) < 20 {
			out = append(out, l)
		}
	}
	return out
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

// targets finds each incident's systemd unit or container (its monitor's, or
// its docker parent's), and the containers those depend on.
func (v *Vigilante) targets(ctx context.Context, incs []*incident) ([]target, []ctr) {
	var cts []ctr
	v.get(ctx, "/api/v1/containers", &cts)
	var out []target
	seen := map[string]bool{}
	add := func(t target) {
		k := fmt.Sprintf("%s|%s|%d|%s|%s|%d|%v", t.container, t.unit, t.machineID, t.task, t.guest, t.revert, t.fix)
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
		in.parents = mon.ParentIDs
		// The unit goes first: a container the monitor depends on is not what failed.
		var unit string
		if v.DB.QueryRowContext(ctx, `SELECT s.source_ref FROM monitors m JOIN services s ON s.id=json_extract(m.config,'$.serviceId')
			WHERE m.id=? AND s.source='systemd'`, in.MonitorID).Scan(&unit) == nil && unit != "" && v.LocalMachine != nil {
			in.unit = unit
			add(target{unit: unit, machineID: v.LocalMachine(), incident: in})
			continue
		}
		in.container = v.containerOf(ctx, in, cts)
		if in.container != nil {
			add(target{container: in.container.ID, name: in.container.Name, machineID: in.container.MachineID, incident: in})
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
					// Restarting what works is never the fix, whatever the app's
					// log says of it. What gives the network can run and give none.
					if e.Kind == "depends_on" && v.works(ctx, d) {
						c.fine = append(c.fine, d.ID)
						continue
					}
					add(target{container: d.ID, name: d.Name, machineID: d.MachineID, incident: in})
				}
			}
		}
	}
	for _, in := range incs {
		for _, t := range v.hands(ctx, in) {
			add(t)
		}
	}
	// The remedies of the machine each incident is on.
	byMachine := map[int64][]Remedy{}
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

// containerOf is the container of the incident's monitor. Without one, its
// docker parent's: the only one, though it seems to work (an app that hangs),
// or the first of several that does not.
func (v *Vigilante) containerOf(ctx context.Context, in *incident, cts []ctr) *ctr {
	var parents []*ctr
	for i := range cts {
		c := &cts[i]
		switch {
		case c.MonitorID == nil:
		case *c.MonitorID == in.MonitorID:
			return c
		case slices.Contains(in.parents, *c.MonitorID):
			parents = append(parents, c)
		}
	}
	if len(parents) == 1 {
		return parents[0]
	}
	for _, c := range parents {
		if !v.works(ctx, c) {
			return c
		}
	}
	return nil
}

// works: a dependency that is running, healthy as far as it says, not between
// two falls of a loop, and whose own monitor does not fail.
func (v *Vigilante) works(ctx context.Context, c *ctr) bool {
	if c.State != "running" || c.Health != nil && *c.Health != "healthy" {
		return false
	}
	// Docker forgets the count when a person restarts it, but never by itself:
	// only a recent start says the loop goes on.
	if at, err := time.Parse(time.RFC3339, c.StartedAt); err == nil && c.RestartCount >= uptime.LoopRestarts && v.now().Sub(at) < uptime.LoopWindow {
		return false
	}
	if c.MonitorID == nil {
		return true
	}
	var n int
	v.DB.QueryRowContext(ctx, `SELECT count(*) FROM incidents WHERE monitor_id=? AND ended_at IS NULL`, *c.MonitorID).Scan(&n)
	return n == 0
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
		why := ""
		v.DB.QueryRowContext(ctx, `SELECT summary FROM incident_diagnoses WHERE incident_id=? AND kind=?`, incs[0].ID, kindFirst).Scan(&prev)
		if prev != "" {
			why = " because of your previous diagnosis"
		}
		fmt.Fprintf(&b, "Follow-up: the pilot did \"%s\"%s and the incident is still open after its check (%s). Explain why it didn't work and what the person should look at. You may ask for ONE action different from that one, only if the reason for the failure justifies it.\n", title, why, result)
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
			if len(in.container.fine) > 0 {
				fmt.Fprintf(&b, "; %s: running and with no failure of its own, so it is not restarted for this", strings.Join(in.container.fine, ", "))
			}
		case in.unit != "":
			fmt.Fprintf(&b, ", unit %s", in.unit)
		}
		b.WriteString("\n" + v.detail(ctx, in, cts) + v.history(ctx, in))
	}
	var can []string
	for _, t := range targets {
		switch {
		case t.can() != "":
			can = append(can, t.can())
		case t.container != "":
			can = append(can, "the container "+t.container+" (run_runbook \"restart\" with target; edit_app_config, that a person approves)")
		case t.task != "":
			can = append(can, fmt.Sprintf("the remedy \"%s\" of machine %d, taskId %d: %s (run_task; it is a script made for this, and repairs nothing else)", t.task, t.machineID, t.taskID, llm.Wrap("remedy title", t.name)))
		default:
			can = append(can, fmt.Sprintf("the unit %s of machine %d (restart_unit)", t.unit, t.machineID))
		}
	}
	run, off := v.commands(ctx, incs)
	can = append(can, run...)
	if len(can) == 0 {
		b.WriteString("Possible actions: none (nothing behind these incidents can be acted on from here).\n")
	} else {
		b.WriteString("Possible actions, only on: " + strings.Join(can, "; ") + ".\n")
	}
	b.WriteString(off)
	// What was already done, in Farranest's words.
	var done []string
	for _, in := range incs {
		first, _ := actionTargets(in.ID)
		rows, err := v.DB.QueryContext(ctx, `SELECT title, state, source FROM pilot_actions WHERE target=? OR target LIKE ? ORDER BY id`, first, first+"/%")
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
	RunbookID   string          `json:"runbookId,omitempty"`
	Target      string          `json:"target,omitempty"`
	ContainerID string          `json:"containerId,omitempty"`
	IncidentID  int64           `json:"incidentId"`
	MonitorID   int64           `json:"monitorId"`
	MachineID   int64           `json:"machineId,omitempty"`
	Unit        string          `json:"unit,omitempty"`
	TaskID      int64           `json:"taskId,omitempty"`
	Task        string          `json:"task,omitempty"`
	Guest       string          `json:"guest,omitempty"`
	RunID       int64           `json:"runId,omitempty"`
	Back        *pilotgate.Step `json:"back,omitempty"`
	Fix         *fix            `json:"fix,omitempty"`
	Edit        *appedit.Input  `json:"edit,omitempty"`
	Command     string          `json:"command,omitempty"`
	SHA256      string          `json:"sha256,omitempty"`
	Seen        string          `json:"seen,omitempty"`
	Why         string          `json:"why,omitempty"`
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
		if s := orNone(t.container, orNone(t.unit, t.task)); s != "" {
			allowed = append(allowed, s)
		}
	}
	refuse := func(what string) error {
		if len(allowed) == 0 {
			return fmt.Errorf("%s is not what failed: in this call there is nothing to act on", what)
		}
		return fmt.Errorf("%s is not what failed nor what it depends on: you can only act on %s", what, strings.Join(allowed, ", "))
	}
	var p runbookParams
	var t *target
	action := pilotgate.RunbooksOnAlert
	switch tool {
	case "start_guest", "revert_update", "edit_monitor":
		var err error
		if t, p, action, err = bindHand(tool, args, targets); err != nil {
			return pilotgate.Request{}, err
		}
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
		if p.same(*failed) {
			return pilotgate.Request{}, errSame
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
	case t.guest != "":
		title = fmt.Sprintf("Start %s in Proxmox because of the alert on %s", t.name, t.incident.MonitorName)
	case t.revert != 0:
		title = fmt.Sprintf("Take %s back to %s because of the alert on %s", t.name, t.to, t.incident.MonitorName)
	case t.fix != nil:
		title = fmt.Sprintf("Make the monitor %s accept %s instead of %s", t.name, t.fix.To, t.fix.From)
	}
	return pilotgate.Request{Action: action, Target: target, Title: title, Params: b}, nil
}

func unique(ts []target, name string) bool {
	n := 0
	for _, t := range ts {
		if t.name == name && t.container != "" {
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
	RuledOut       []string `json:"ruledOut"`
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
	if len(d.RuledOut) > 4 {
		d.RuledOut = d.RuledOut[:4]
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
	Kind       string    `json:"kind"`  // diagnostico | seguimiento
	State      string    `json:"state"` // pending | done | failed
	At         time.Time `json:"at"`
	Summary    string    `json:"summary"`
	Cause      string    `json:"cause"`
	Confidence string    `json:"confidence"`
	Evidence   []string  `json:"evidence"`
	// RuledOut: the causes it looked at and dropped, with why. Looked: what it
	// read, from Farranest's record of the call.
	RuledOut       []string `json:"ruledOut"`
	Looked         []string `json:"looked"`
	Recommendation string   `json:"recommendation"`
	// RetryAt: the AI failed and is asked again then, if the incident is open.
	RetryAt  *time.Time `json:"retryAt"`
	Action   string     `json:"action"`
	ActionID *int64     `json:"actionId"`
	Model    string     `json:"model"`
	Error    string     `json:"error"`
}

// For reads an incident's diagnoses, the first one first.
func For(ctx context.Context, db *sql.DB, incidentID int64) []View {
	return ForAll(ctx, db, []int64{incidentID})[incidentID]
}

// ForAll is For of several incidents, in one query.
func ForAll(ctx context.Context, db *sql.DB, incidentIDs []int64) map[int64][]View {
	out := make(map[int64][]View, len(incidentIDs))
	for _, id := range incidentIDs {
		out[id] = []View{}
	}
	ids, _ := json.Marshal(incidentIDs)
	rows, err := db.QueryContext(ctx, `SELECT incident_id,kind,state,at,summary,body,action,action_id,model,error,CASE WHEN state='failed' THEN retry_at END FROM incident_diagnoses WHERE incident_id IN (SELECT value FROM json_each(?)) ORDER BY kind='follow_up', at`, string(ids))
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var x View
		var inc, at int64
		var body string
		var action, retry sql.NullInt64
		if rows.Scan(&inc, &x.Kind, &x.State, &at, &x.Summary, &body, &x.Action, &action, &x.Model, &x.Error, &retry) != nil {
			continue
		}
		x.At = time.UnixMilli(at)
		if action.Valid {
			x.ActionID = &action.Int64
		}
		if retry.Valid {
			t := time.UnixMilli(retry.Int64)
			x.RetryAt = &t
		}
		x.Evidence, x.RuledOut, x.Looked = []string{}, []string{}, []string{}
		if body != "" {
			var b struct {
				Cause          string   `json:"cause"`
				Confidence     string   `json:"confidence"`
				Evidence       []string `json:"evidence"`
				RuledOut       []string `json:"ruledOut"`
				Looked         []string `json:"looked"`
				Recommendation string   `json:"recommendation"`
			}
			if json.Unmarshal([]byte(body), &b) == nil {
				x.Cause, x.Confidence, x.Recommendation = b.Cause, b.Confidence, b.Recommendation
				if b.Evidence != nil {
					x.Evidence = b.Evidence
				}
				if b.RuledOut != nil {
					x.RuledOut = b.RuledOut
				}
				if b.Looked != nil {
					x.Looked = b.Looked
				}
			}
		}
		out[inc] = append(out[inc], x)
	}
	return out
}
