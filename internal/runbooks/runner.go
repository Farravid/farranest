package runbooks

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/handsoff"
)

// Runner lists runbooks (the built-in restart runbook) and executes them.
type Runner struct {
	DB   *sql.DB
	Doer caller.Doer
	// Publish emits SSE events ("runbook").
	Publish func(event string, data any)
	// Audit records who launched a real run (dry runs change nothing and are not recorded).
	Audit func(ctx context.Context, actor, action, target, summary string)
	Log   *slog.Logger
	Now   func() time.Time
	// Location is the time zone of Settings, for the hours people read.
	Location func() *time.Location
	Sleep    func(ctx context.Context, d time.Duration) error
	// PollEvery is how often wait_container and verify look again (default 3 s).
	PollEvery time.Duration
	// ReadOnly (FARRANEST_READ_ONLY): only dry runs.
	ReadOnly bool

	base context.Context
}

// ForbiddenError: the caller lacks a permission the runbook needs.
type ForbiddenError struct{ Required []string }

func (e *ForbiddenError) Error() string {
	return "Missing permission to run this runbook: " + strings.Join(e.Required, ", ")
}

var ErrNotFound = errors.New("not_found")

// TargetError: the run's target is missing, unknown or ambiguous (HTTP 400).
type TargetError struct{ msg string }

func (e *TargetError) Error() string { return e.msg }

// ErrReadOnly: Farranest runs with FARRANEST_READ_ONLY and a real run would act.
var ErrReadOnly = errors.New("Farranest is in read-only mode (FARRANEST_READ_ONLY): runbooks can only be simulated")

// Options for one execution.
type Options struct {
	DryRun         bool
	IncidentID     int64
	IdempotencyKey string
	// Target is the container a runbook with a target acts on: its id
	// («<machineId>:<name>») or its name when only one machine has it.
	Target string
}

type StepResult struct {
	Index     int        `json:"index"`
	Type      string     `json:"type"`
	Summary   string     `json:"summary"`
	Status    string     `json:"status"` // pending | running | ok | failed | skipped
	StartedAt *time.Time `json:"startedAt"`
	EndedAt   *time.Time `json:"endedAt"`
	Message   string     `json:"message"`
}

// Run is one execution (docs/architecture/remediation.md).
type Run struct {
	ID          int64        `json:"id"`
	RunbookID   string       `json:"runbookId"`
	RunbookName string       `json:"runbookName"`
	Actor       string       `json:"actor"`
	ActorKind   string       `json:"actorKind"`
	DryRun      bool         `json:"dryRun"`
	IncidentID  *int64       `json:"incidentId"`
	Status      string       `json:"status"` // running | succeeded | failed
	StartedAt   time.Time    `json:"startedAt"`
	EndedAt     *time.Time   `json:"endedAt"`
	Steps       []StepResult `json:"steps"`
}

type StepView struct {
	Type    string `json:"type"`
	Summary string `json:"summary"`
}

// View is the API shape of a runbook.
type View struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Scope       string     `json:"scope"`
	Scopes      []string   `json:"scopes"`
	Target      string     `json:"target"`
	Steps       []StepView `json:"steps"`
	LastRun     *Run       `json:"lastRun"`
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Runner) sleep(ctx context.Context, d time.Duration) error {
	if r.Sleep != nil {
		return r.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (r *Runner) poll() time.Duration {
	if r.PollEvery > 0 {
		return r.PollEvery
	}
	return 3 * time.Second
}

func (r *Runner) log() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}

// Start sets the context background runs use, and fails the runs a restart of
// the hub cut short.
func (r *Runner) Start(ctx context.Context) {
	r.base = ctx
	if _, err := r.DB.ExecContext(ctx, `UPDATE runbook_runs SET status='failed', ended_at=? WHERE status='running'`, r.now().UnixMilli()); err != nil {
		r.log().Error("fail interrupted runbook runs", "err", err)
	}
}

// --- the built-in restart runbook ---

// RestartID is the one runbook: it restarts any container, with the
// container as its only parameter. Fixed recipes (runbooks.yml) were removed
// on 4 Dec 2026: none was ever written, Farranest's tasks do fixed steps.
const RestartID = "restart"

var restartRunbook = Runbook{ID: RestartID, Name: "Restart a service", Scope: "restart",
	Description: "Restarts a container without triggering notices, along with the ones that use its network (the gluetun ones), and checks that they come back fine."}

func (r *Runner) Views(ctx context.Context) []View {
	v := View{ID: RestartID, Name: restartRunbook.Name, Description: restartRunbook.Description, Scope: "restart", Scopes: []string{"read", "restart"}, Target: "container",
		Steps: []StepView{
			{"maintenance", "Open a 3 min maintenance window for its monitors, if it has any"},
			{"container", "Restart the container"},
			{"wait_container", "Wait for it to be running and healthy (up to 120 s)"},
			{"container", "Restart the containers that use its network (network_mode), if any, and wait for them"},
			{"verify", "Close the maintenance window and check that its monitors respond (up to 180 s)"},
		}}
	if runs, err := r.Runs(ctx, RestartID, 1); err == nil && len(runs) > 0 {
		v.LastRun = &runs[0]
	}
	return []View{v}
}

// restartFor builds the steps of the restart runbook for one container. target is
// «<machineId>:<name>» or a name only one machine has. The containers that
// use its network (network_mode: container:/service:, as behind gluetun) lose
// it when it restarts, so they are restarted after it.
func (r *Runner) restartFor(ctx context.Context, c caller.Caller, target string) (Runbook, error) {
	var cts []containerRow
	if err := r.getJSON(ctx, c, "/api/v1/containers", &cts); err != nil {
		return Runbook{}, err
	}
	target = strings.TrimSpace(target)
	var hits []containerRow
	for _, ct := range cts {
		if ct.ID == target {
			hits = []containerRow{ct}
			break
		}
		if handsoff.Named(ct.ID, ct.Name, target) {
			hits = append(hits, ct)
		}
	}
	switch {
	case len(hits) == 0:
		return Runbook{}, &TargetError{fmt.Sprintf("there is no container %q", target)}
	case len(hits) > 1:
		ids := []string{}
		for _, h := range hits {
			ids = append(ids, h.ID)
		}
		return Runbook{}, &TargetError{fmt.Sprintf("there are several containers %q; say which one by its id: %s", target, strings.Join(ids, ", "))}
	}
	ct := hits[0]
	group := []containerRow{ct}
	for _, d := range cts {
		if d.MachineID == ct.MachineID && d.NetworkMode == "container:"+ct.Name && d.State == "running" {
			group = append(group, d)
		}
	}
	var ms []machineRow
	if err := r.getJSON(ctx, c, "/api/v1/machines", &ms); err != nil {
		return Runbook{}, err
	}
	machine := ""
	for _, m := range ms {
		if m.ID == ct.MachineID {
			machine = m.Name
		}
	}
	rb := restartRunbook
	rb.Name = "Restart " + ct.Name
	if len(group) > 1 {
		if len(group) == 2 {
			rb.Name += " and 1 that uses its network"
		} else {
			rb.Name += fmt.Sprintf(" and %d that use its network", len(group)-1)
		}
	}
	var names []string
	var ids []int64
	for _, g := range group {
		var m monitorRow
		if g.MonitorID != nil && r.getJSON(ctx, c, fmt.Sprintf("/api/v1/monitors/%d", *g.MonitorID), &m) == nil {
			names, ids = append(names, m.Name), append(ids, m.ID)
		}
	}
	if len(ids) > 0 {
		rb.Steps = append(rb.Steps, Step{Maintenance: &MaintenanceStep{Monitors: names, IDs: ids, Minutes: 3 * len(group)}})
	}
	for _, g := range group {
		rb.Steps = append(rb.Steps,
			Step{Container: &ContainerStep{Machine: machine, Name: g.Name, Action: "restart"}},
			Step{WaitContainer: &WaitContainerStep{Machine: machine, Name: g.Name, Timeout: 120}})
	}
	if len(ids) > 0 {
		rb.Steps = append(rb.Steps, Step{Verify: &VerifyStep{Monitors: names, IDs: ids, Timeout: 180}})
	}
	return rb, nil
}

type containerRow struct {
	ID          string `json:"id"`
	MachineID   int64  `json:"machineId"`
	Name        string `json:"name"`
	State       string `json:"state"`
	MonitorID   *int64 `json:"monitorId"`
	NetworkMode string `json:"networkMode"`
}

type machineRow struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Hostname string `json:"hostname"`
	Local    bool   `json:"local"`
}

type monitorRow struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// --- calls through the API ---

func (r *Runner) getJSON(ctx context.Context, c caller.Caller, path string, out any) error {
	st, body, err := r.Doer.Do(ctx, c, "GET", path, nil, nil)
	if err != nil {
		return err
	}
	if st < 200 || st > 299 {
		return apiError(st, body)
	}
	return json.Unmarshal(body, out)
}

func apiError(st int, body json.RawMessage) error {
	var e struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	json.Unmarshal(body, &e)
	msg := e.Message
	if msg == "" {
		msg = e.Error
	}
	if msg == "" {
		msg = http.StatusText(st)
	}
	return fmt.Errorf("%s (HTTP %d)", msg, st)
}

// --- runs ---

// exec is one execution in progress.
type exec struct {
	r        *Runner
	c        caller.Caller
	rb       Runbook
	opts     Options
	run      *Run
	machines []machineRow
	windows  []int64 // maintenance windows this run opened
}

func (x *exec) headers(step int, effect bool) map[string]string {
	h := map[string]string{"X-Farranest-Runbook-Run": strconv.FormatInt(x.run.ID, 10)}
	if x.opts.IncidentID > 0 {
		h["X-Farranest-Incident"] = strconv.FormatInt(x.opts.IncidentID, 10)
	}
	if effect {
		h["Idempotency-Key"] = x.stepKey(step)
	}
	return h
}

// stepKey is stable for a given run request, so retrying the same run
// (same Idempotency-Key) never acts twice.
func (x *exec) stepKey(step int) string {
	if x.opts.IdempotencyKey == "" {
		return fmt.Sprintf("runbook-run-%d-step-%d", x.run.ID, step)
	}
	h := sha256.Sum256([]byte(x.opts.IdempotencyKey + ":" + x.rb.ID + ":" + strconv.Itoa(step)))
	return "runbook-" + hex.EncodeToString(h[:16])
}

func (x *exec) do(ctx context.Context, step int, method, path string, body any, effect bool) (json.RawMessage, error) {
	st, resp, err := x.r.Doer.Do(ctx, x.c, method, path, body, x.headers(step, effect))
	if err != nil {
		return nil, err
	}
	if st == http.StatusAccepted && effect {
		return nil, errors.New("the action is waiting for approval: a runbook cannot wait for a person")
	}
	if st < 200 || st > 299 {
		return nil, apiError(st, resp)
	}
	return resp, nil
}

func (x *exec) machine(ctx context.Context, name string) (machineRow, error) {
	if x.machines == nil {
		if err := x.r.getJSON(ctx, x.c, "/api/v1/machines", &x.machines); err != nil {
			return machineRow{}, err
		}
	}
	for _, m := range x.machines {
		if strings.EqualFold(m.Name, name) || strings.EqualFold(m.Hostname, name) || strconv.FormatInt(m.ID, 10) == name {
			return m, nil
		}
	}
	return machineRow{}, fmt.Errorf("there is no machine named %q", name)
}

func (x *exec) containerID(ctx context.Context, machine, name string) (string, error) {
	if machine == "" {
		return name, nil
	}
	m, err := x.machine(ctx, machine)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d:%s", m.ID, name), nil
}

// Run executes a runbook and returns when it ends. Launch is the
// non-blocking variant the API uses.
func (r *Runner) Run(ctx context.Context, c caller.Caller, id string, opts Options) (Run, error) {
	x, existing, err := r.prepare(ctx, c, id, opts)
	if err != nil || existing != nil {
		if existing != nil {
			return *existing, nil
		}
		return Run{}, err
	}
	r.execute(ctx, x)
	return *x.run, nil
}

// Launch starts a run and returns it in «running» state; a dry run is short
// and finishes before returning.
func (r *Runner) Launch(ctx context.Context, c caller.Caller, id string, opts Options) (Run, error) {
	x, existing, err := r.prepare(ctx, c, id, opts)
	if err != nil || existing != nil {
		if existing != nil {
			return *existing, nil
		}
		return Run{}, err
	}
	if opts.DryRun {
		r.execute(ctx, x)
		return *x.run, nil
	}
	if r.Audit != nil {
		summary := fmt.Sprintf("Launched runbook '%s'", x.run.RunbookName)
		if opts.IncidentID > 0 {
			summary = fmt.Sprintf("Launched runbook '%s' for incident %d", x.run.RunbookName, opts.IncidentID)
		}
		r.Audit(ctx, c.Actor, "runbook.run", fmt.Sprintf("runbook_run:%d", x.run.ID), summary)
	}
	snapshot := cloneRun(*x.run)
	base := r.base
	if base == nil {
		base = context.Background()
	}
	go r.execute(base, x)
	return snapshot, nil
}

func cloneRun(r Run) Run {
	r.Steps = append([]StepResult(nil), r.Steps...)
	return r
}

func (r *Runner) prepare(ctx context.Context, c caller.Caller, id string, opts Options) (*exec, *Run, error) {
	if id != RestartID {
		return nil, nil, ErrNotFound
	}
	rb := restartRunbook
	if opts.Target == "" {
		return nil, nil, &TargetError{"target is missing: the container to restart (its id or its name)"}
	}
	if !opts.DryRun && r.ReadOnly {
		return nil, nil, ErrReadOnly
	}
	if !opts.DryRun {
		var missing []string
		for _, sc := range rb.Scopes() {
			if !c.Has(sc) {
				missing = append(missing, sc)
			}
		}
		if len(missing) > 0 {
			return nil, nil, &ForbiddenError{Required: missing}
		}
	} else if !c.Has("read") {
		return nil, nil, &ForbiddenError{Required: []string{"read"}}
	}
	if opts.IdempotencyKey != "" {
		if prev, err := r.runByKey(ctx, c.Actor, opts.IdempotencyKey); err == nil {
			return nil, &prev, nil
		}
	}
	rb, err := r.restartFor(ctx, c, opts.Target)
	if err != nil {
		return nil, nil, err
	}
	run := &Run{RunbookID: rb.ID, RunbookName: rb.Name, Actor: c.Actor, ActorKind: c.Kind, DryRun: opts.DryRun, Status: "running", StartedAt: r.now().UTC()}
	if opts.IncidentID > 0 {
		inc := opts.IncidentID
		run.IncidentID = &inc
	}
	for i := range rb.Steps {
		run.Steps = append(run.Steps, StepResult{Index: i, Type: rb.Steps[i].Type(), Summary: rb.Steps[i].Summary(), Status: "pending"})
	}
	if err := r.insert(ctx, run, opts.IdempotencyKey); err != nil {
		return nil, nil, err
	}
	return &exec{r: r, c: c, rb: rb, opts: opts, run: run}, nil, nil
}

func (r *Runner) execute(ctx context.Context, x *exec) {
	failed := false
	for i := range x.rb.Steps {
		sr := &x.run.Steps[i]
		if failed && !x.opts.DryRun {
			sr.Status = "skipped"
			continue
		}
		t := r.now().UTC()
		sr.StartedAt, sr.Status = &t, "running"
		r.save(ctx, x.run)
		var msg string
		var err error
		if x.opts.DryRun {
			msg, err = x.dry(ctx, i)
		} else {
			msg, err = x.step(ctx, i)
		}
		e := r.now().UTC()
		sr.EndedAt = &e
		if err != nil {
			sr.Status, sr.Message = "failed", err.Error()
			failed = true
		} else {
			sr.Status, sr.Message = "ok", msg
		}
	}
	// A failed run must not leave its monitors silenced: close the windows it
	// opened so the failure alerts normally.
	if failed && !x.opts.DryRun && len(x.windows) > 0 {
		for _, w := range x.windows {
			x.do(ctx, len(x.rb.Steps), "DELETE", fmt.Sprintf("/api/v1/maintenance/%d", w), nil, true)
		}
		x.windows = nil
	}
	end := r.now().UTC()
	x.run.EndedAt = &end
	x.run.Status = "succeeded"
	if failed {
		x.run.Status = "failed"
	}
	r.save(ctx, x.run)
}

// step runs step i for real.
func (x *exec) step(ctx context.Context, i int) (string, error) {
	s := &x.rb.Steps[i]
	switch {
	case s.Maintenance != nil:
		ids := s.Maintenance.IDs
		now := x.r.now().UTC()
		body := map[string]any{"name": "Runbook '" + x.rb.Name + "'", "monitorIds": ids, "startsAt": now, "endsAt": now.Add(time.Duration(s.Maintenance.Minutes) * time.Minute),
			"recurrence": "none", "reason": fmt.Sprintf("Run %d of runbook %s, launched by %s", x.run.ID, x.rb.ID, x.c.Actor), "quiet": true}
		resp, err := x.do(ctx, i, "POST", "/api/v1/maintenance", body, true)
		if err != nil {
			return "", err
		}
		var w struct {
			ID int64 `json:"id"`
		}
		json.Unmarshal(resp, &w)
		if w.ID > 0 {
			x.windows = append(x.windows, w.ID)
		}
		if x.r.Location != nil {
			now = now.In(x.r.Location())
		}
		return fmt.Sprintf("Window %d open until %s", w.ID, now.Add(time.Duration(s.Maintenance.Minutes)*time.Minute).Format("15:04")), nil
	case s.Container != nil:
		cid, err := x.containerID(ctx, s.Container.Machine, s.Container.Name)
		if err != nil {
			return "", err
		}
		resp, err := x.do(ctx, i, "POST", "/api/v1/containers/"+url.PathEscape(cid)+"/"+s.Container.Action, map[string]any{}, true)
		if err != nil {
			return "", err
		}
		var out struct {
			Verified *bool  `json:"verified"`
			Message  string `json:"message"`
		}
		json.Unmarshal(resp, &out)
		if out.Verified != nil && !*out.Verified && s.Container.Action != "stop" {
			return "", fmt.Errorf("the container did not come back healthy: %s", out.Message)
		}
		if out.Message == "" {
			out.Message = "done"
		}
		return out.Message, nil
	case s.WaitContainer != nil:
		return x.waitContainer(ctx, i, s.WaitContainer)
	case s.Verify != nil:
		return x.verify(ctx, i, s.Verify)
	}
	return "", errors.New("unknown step")
}

func (x *exec) waitContainer(ctx context.Context, i int, w *WaitContainerStep) (string, error) {
	cid, err := x.containerID(ctx, w.Machine, w.Name)
	if err != nil {
		return "", err
	}
	deadline := x.r.now().Add(time.Duration(w.Timeout) * time.Second)
	last := ""
	for {
		resp, err := x.do(ctx, i, "GET", "/api/v1/containers/"+url.PathEscape(cid), nil, false)
		if err == nil {
			var c struct {
				State  string  `json:"state"`
				Health *string `json:"health"`
			}
			json.Unmarshal(resp, &c)
			healthy := c.Health == nil || *c.Health == "healthy"
			if c.State == "running" && healthy {
				return w.Name + " running and healthy", nil
			}
			last = c.State
			if c.Health != nil {
				last += " (" + *c.Health + ")"
			}
		} else {
			last = err.Error()
		}
		if !x.r.now().Before(deadline) {
			return "", fmt.Errorf("%s was not healthy within %d s: %s", w.Name, w.Timeout, last)
		}
		if err := x.r.sleep(ctx, x.r.poll()); err != nil {
			return "", err
		}
	}
}

// verify closes the windows this run opened (a monitor in maintenance shows
// «maintenance», not its real state) and checks the monitors until all are up.
func (x *exec) verify(ctx context.Context, i int, v *VerifyStep) (string, error) {
	ids := v.IDs
	for _, w := range x.windows {
		if _, err := x.do(ctx, i, "DELETE", fmt.Sprintf("/api/v1/maintenance/%d", w), nil, true); err != nil {
			return "", fmt.Errorf("could not close window %d: %w", w, err)
		}
	}
	x.windows = nil
	deadline := x.r.now().Add(time.Duration(v.Timeout) * time.Second)
	pending := slices.Clone(ids)
	status := map[int64]string{}
	for {
		var still []int64
		for _, id := range pending {
			resp, err := x.do(ctx, i, "POST", fmt.Sprintf("/api/v1/monitors/%d/check", id), map[string]any{}, false)
			st := ""
			if err == nil {
				var hb struct {
					Status string `json:"status"`
				}
				json.Unmarshal(resp, &hb)
				st = hb.Status
			} else {
				st = err.Error()
			}
			status[id] = st
			if st != "up" {
				still = append(still, id)
			}
		}
		pending = still
		if len(pending) == 0 {
			return "All respond normally", nil
		}
		if !x.r.now().Before(deadline) {
			onlyMaint := true
			for _, id := range pending {
				if status[id] != "maintenance" {
					onlyMaint = false
				}
			}
			if onlyMaint {
				return "Could not check: they are in another maintenance window", nil
			}
			var bad []string
			for _, id := range pending {
				bad = append(bad, fmt.Sprintf("%s: %s", monitorName(v, id), status[id]))
			}
			return "", fmt.Errorf("still not responding after %d s (%s)", v.Timeout, strings.Join(bad, "; "))
		}
		if err := x.r.sleep(ctx, x.r.poll()); err != nil {
			return "", err
		}
	}
}

func monitorName(v *VerifyStep, id int64) string {
	if i := slices.Index(v.IDs, id); i >= 0 && i < len(v.Monitors) {
		return v.Monitors[i]
	}
	return strconv.FormatInt(id, 10)
}

// dry describes step i without acting: the machine must resolve and the
// caller must hold the permission.
func (x *exec) dry(ctx context.Context, i int) (string, error) {
	s := &x.rb.Steps[i]
	if sc := s.stepScope(); sc != "" && !x.c.Has(sc) {
		return "", fmt.Errorf("would do '%s', but the permission %s is missing", s.Summary(), sc)
	}
	var err error
	switch {
	case s.Container != nil:
		_, err = x.containerID(ctx, s.Container.Machine, s.Container.Name)
	case s.WaitContainer != nil:
		_, err = x.containerID(ctx, s.WaitContainer.Machine, s.WaitContainer.Name)
	}
	if err != nil {
		return "", err
	}
	return "Would do: " + s.Summary(), nil
}

// --- persistence ---

func (r *Runner) insert(ctx context.Context, run *Run, key string) error {
	steps, _ := json.Marshal(run.Steps)
	var idem, inc any
	if key != "" {
		idem = key
	}
	if run.IncidentID != nil {
		inc = *run.IncidentID
	}
	res, err := r.DB.ExecContext(ctx, `INSERT INTO runbook_runs(runbook_id,runbook_name,actor,actor_kind,dry_run,incident_id,status,started_at,steps,idem_key) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		run.RunbookID, run.RunbookName, run.Actor, run.ActorKind, run.DryRun, inc, run.Status, run.StartedAt.UnixMilli(), string(steps), idem)
	if err != nil {
		return err
	}
	run.ID, _ = res.LastInsertId()
	r.publish(run)
	return nil
}

func (r *Runner) save(ctx context.Context, run *Run) {
	steps, _ := json.Marshal(run.Steps)
	var ended any
	if run.EndedAt != nil {
		ended = run.EndedAt.UnixMilli()
	}
	// A cancelled request context must not leave the record «running».
	if _, err := r.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE runbook_runs SET status=?, ended_at=?, steps=? WHERE id=?`, run.Status, ended, string(steps), run.ID); err != nil {
		r.log().Warn("runbook: could not save the run", "run", run.ID, "err", err)
	}
	r.publish(run)
}

func (r *Runner) publish(run *Run) {
	if r.Publish != nil {
		r.Publish("runbook", map[string]any{"runId": run.ID, "runbookId": run.RunbookID, "status": run.Status})
	}
}

const runCols = `id,runbook_id,runbook_name,actor,actor_kind,dry_run,incident_id,status,started_at,ended_at,steps`

func scanRun(row interface{ Scan(...any) error }) (Run, error) {
	var run Run
	var inc, ended sql.NullInt64
	var started int64
	var steps string
	if err := row.Scan(&run.ID, &run.RunbookID, &run.RunbookName, &run.Actor, &run.ActorKind, &run.DryRun, &inc, &run.Status, &started, &ended, &steps); err != nil {
		return Run{}, err
	}
	run.StartedAt = time.UnixMilli(started).UTC()
	if inc.Valid {
		v := inc.Int64
		run.IncidentID = &v
	}
	if ended.Valid {
		t := time.UnixMilli(ended.Int64).UTC()
		run.EndedAt = &t
	}
	json.Unmarshal([]byte(steps), &run.Steps)
	if run.Steps == nil {
		run.Steps = []StepResult{}
	}
	return run, nil
}

func (r *Runner) GetRun(ctx context.Context, id int64) (Run, error) {
	run, err := scanRun(r.DB.QueryRowContext(ctx, `SELECT `+runCols+` FROM runbook_runs WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, ErrNotFound
	}
	return run, err
}

func (r *Runner) runByKey(ctx context.Context, actor, key string) (Run, error) {
	return scanRun(r.DB.QueryRowContext(ctx, `SELECT `+runCols+` FROM runbook_runs WHERE actor=? AND idem_key=?`, actor, key))
}

// Runs lists executions, newest first; runbookID "" means all.
func (r *Runner) Runs(ctx context.Context, runbookID string, limit int) ([]Run, error) {
	return r.RunsBefore(ctx, runbookID, limit, 0)
}

// RunsBefore is Runs continuing after the run with id before (0: from the newest).
func (r *Runner) RunsBefore(ctx context.Context, runbookID string, limit int, before int64) ([]Run, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT ` + runCols + ` FROM runbook_runs WHERE 1=1`
	args := []any{}
	if runbookID != "" {
		q += ` AND runbook_id=?`
		args = append(args, runbookID)
	}
	if before > 0 {
		q += ` AND id<?`
		args = append(args, before)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := r.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Run{}
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}
