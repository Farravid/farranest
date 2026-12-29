package fleet

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/audit"
)

// Farranest's own tasks (docs/architecture/jobs-and-tasks.md): a bash script that systemd
// runs as root on a schedule, defined here and applied by the machine's agent
// (tasks.apply). Every saved definition is kept as a version, so a change can
// be undone. The agent checks everything again; these checks only give a
// clear error before anything travels.

var (
	taskName     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	taskInterval = regexp.MustCompile(`^(every|after) [0-9]+(ms|s|min|m|h|d)$`)
	taskTimeout  = regexp.MustCompile(`^(infinity|[0-9]+(ms|s|min|m|h|d))$`)
	taskUnit     = regexp.MustCompile(`^[A-Za-z0-9@._:\\-]{1,200}\.(service|mount|target|socket)$`)
	taskPath     = regexp.MustCompile(`^/[A-Za-z0-9._@+:,/-]{0,250}$`)
)

func validTaskPath(p string) bool { return taskPath.MatchString(p) && path.Clean(p) == p }

// EventSchedule: the task runs when something happens (boot, a folder with
// something, a person), not every so often, so it is never late.
func EventSchedule(s string) bool {
	s = strings.TrimSpace(s)
	return s == "boot" || s == "manual" || strings.HasPrefix(s, "path ")
}

// newTriggers says whether a task needs an agent with
// agentproto.FeatureTaskTriggers.
func newTriggers(d agentproto.TaskDef) bool {
	return EventSchedule(d.Schedule) || len(d.RequiresMounts) > 0 || hasCopies(d) // a copy is a "manual" task
}

const taskScriptMax = 256 << 10

// ErrTaskInvalid wraps what is wrong with a definition (400).
type ErrTaskInvalid struct{ Msg string }

func (e ErrTaskInvalid) Error() string { return e.Msg }

// ErrTaskExists: that machine already has a task with that name (409).
var ErrTaskExists = errors.New("task_exists")

// ErrTaskChanged: someone saved the task while this save was being made.
var ErrTaskChanged = errors.New("task_changed")

// ValidateTask checks a definition as the agent will.
func ValidateTask(d agentproto.TaskDef) error {
	bad := func(m string) error { return ErrTaskInvalid{m} }
	switch {
	case !taskName.MatchString(d.Name):
		return bad("The name allows lowercase letters, digits and hyphens (40 at most) and starts with a letter or digit")
	case copyName.MatchString(d.Name):
		return bad("That name is reserved for the copies of backup plans")
	case strings.TrimSpace(d.Title) == "" || len(d.Title) > 120 || strings.ContainsAny(d.Title, "\r\n\t") || strings.ContainsFunc(d.Title, func(r rune) bool { return r < 0x20 }):
		return bad("The title is a single line of up to 120 characters")
	case d.Kind != "backup" && d.Kind != "update" && d.Kind != "task":
		return bad("The type is backup, update or task")
	case d.Plan != nil && d.Kind != "backup":
		return bad("A backup plan is a task of type backup")
	case strings.TrimSpace(d.Schedule) == "" || strings.ContainsAny(d.Schedule, "\r\n"):
		return bad("The schedule is missing: a systemd calendar (\"*-*-* 05:00\"), \"every 5m\", \"after 30m\", \"boot\", \"path /folder\" or \"manual\"")
	case (strings.HasPrefix(d.Schedule, "every ") || strings.HasPrefix(d.Schedule, "after ")) && !taskInterval.MatchString(d.Schedule):
		return bad("An interval is written \"every 5m\" or \"after 30m\" (s, min, m, h, d)")
	case strings.HasPrefix(d.Schedule, "path ") && (!validTaskPath(strings.TrimSpace(d.Schedule[5:])) || strings.TrimSpace(d.Schedule[5:]) == "/"):
		return bad("The folder is written \"path /absolute/path\", without spaces or percent signs")
	case d.Timeout != "" && !taskTimeout.MatchString(d.Timeout):
		return bad("The time limit is written \"4h\", \"30min\" or \"infinity\"")
	case strings.TrimSpace(d.Script) == "":
		return bad("The script is empty")
	case len(d.Script) > taskScriptMax:
		return bad("The script is over 256 KB")
	}
	if d.Replaces != "" && (!strings.HasSuffix(d.Replaces, ".service") || !taskUnit.MatchString(d.Replaces) || strings.HasPrefix(d.Replaces, "farranest-")) {
		return bad(fmt.Sprintf("“%s” is not a hand-made .service unit", d.Replaces))
	}
	for _, u := range d.Requires {
		if !taskUnit.MatchString(u) {
			return bad(fmt.Sprintf("“%s” is not a unit name (.service, .mount, .target or .socket)", u))
		}
	}
	for _, p := range d.RequiresMounts {
		if !validTaskPath(p) {
			return bad(fmt.Sprintf("“%s” is not an absolute path for a mount (no spaces or percent signs)", p))
		}
	}
	return nil
}

// Task is a task as the API shows it.
type Task struct {
	ID            int64  `json:"id"`
	MachineID     int64  `json:"machineId"`
	MachineName   string `json:"machineName"`
	MachineStatus string `json:"machineStatus"`
	agentproto.TaskDef
	Version int `json:"version"`
	// Applied: the agent has this version. ApplyError: why it refused it.
	Applied    bool      `json:"applied"`
	ApplyError string    `json:"applyError,omitempty"`
	UpdatedBy  string    `json:"updatedBy"`
	UpdatedAt  time.Time `json:"updatedAt"`
	// CreatesRepo: its script runs restic init when it can't read the
	// repository, which can hide an unmounted disk or destroy a good one.
	CreatesRepo bool `json:"createsRepo,omitempty"`
	// JobID is the job this task's runs show up as (0 until the agent reports it).
	JobID int64 `json:"jobId,omitempty"`
	// ScriptHidden: Script was left out for this caller (TaskAdopted).
	ScriptHidden bool `json:"scriptHidden,omitempty"`
}

// TaskVersion is one saved definition.
type TaskVersion struct {
	Version int                 `json:"version"`
	By      string              `json:"by"`
	At      time.Time           `json:"at"`
	Def     *agentproto.TaskDef `json:"def,omitempty"`
	// ScriptHidden: Def.Script was left out for this caller (TaskAdopted).
	ScriptHidden bool `json:"scriptHidden,omitempty"`
}

type taskRow struct {
	id, machine      int64
	def              agentproto.TaskDef
	version, applied int
	applyErr, by     string
	at               int64
}

func (f *Fleet) taskRows(ctx context.Context, where string, args ...any) ([]taskRow, error) {
	rows, err := f.DB.QueryContext(ctx, `SELECT id,machine_id,def,version,applied_version,apply_error,updated_by,updated_at FROM tasks `+where+` ORDER BY machine_id,name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []taskRow
	for rows.Next() {
		var r taskRow
		var def string
		if rows.Scan(&r.id, &r.machine, &def, &r.version, &r.applied, &r.applyErr, &r.by, &r.at) != nil || json.Unmarshal([]byte(def), &r.def) != nil {
			continue
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (f *Fleet) taskView(r taskRow, now time.Time) Task {
	t := Task{ID: r.id, MachineID: r.machine, TaskDef: r.def, Version: r.version, Applied: r.applied == r.version, ApplyError: r.applyErr,
		UpdatedBy: r.by, UpdatedAt: time.UnixMilli(r.at), CreatesRepo: createsRepo(r.def.Script)}
	if t.Requires == nil {
		t.Requires = []string{}
	}
	f.mu.Lock()
	if m := f.ms[r.machine]; m != nil {
		t.MachineName, t.MachineStatus = m.name, f.rawLocked(m, now)
		for _, j := range m.jobs {
			if j.Task == r.def.Name && !j.gone(m) {
				t.JobID = j.dbID
			}
		}
	}
	f.mu.Unlock()
	return t
}

// Tasks lists Farranest's tasks of every machine (machine 0) or of one.
func (f *Fleet) Tasks(ctx context.Context, machine int64) ([]Task, error) {
	where, args := "", []any{}
	if machine != 0 {
		where, args = "WHERE machine_id=?", []any{machine}
	}
	rows, err := f.taskRows(ctx, where, args...)
	if err != nil {
		return nil, err
	}
	now := f.clock()
	out := make([]Task, 0, len(rows))
	for _, r := range rows {
		out = append(out, f.taskView(r, now))
	}
	return out, nil
}

// Task is one task with its versions (newest first, without their scripts).
func (f *Fleet) Task(ctx context.Context, id int64) (Task, []TaskVersion, error) {
	rows, err := f.taskRows(ctx, "WHERE id=?", id)
	if err != nil {
		return Task{}, nil, err
	}
	if len(rows) == 0 {
		return Task{}, nil, sql.ErrNoRows
	}
	vs := []TaskVersion{}
	vr, err := f.DB.QueryContext(ctx, `SELECT version,by,at FROM task_versions WHERE task=? ORDER BY version DESC`, id)
	if err != nil {
		return Task{}, nil, err
	}
	defer vr.Close()
	for vr.Next() {
		var v TaskVersion
		var at int64
		if vr.Scan(&v.Version, &v.By, &at) == nil {
			v.At = time.UnixMilli(at)
			vs = append(vs, v)
		}
	}
	return f.taskView(rows[0], f.clock()), vs, vr.Err()
}

// TaskAdopted says whether a task took over a hand-made unit, whose script and
// Environment= values may hold passwords. It looks at every saved version:
// clearing Replaces in the current one doesn't clean the script.
func (f *Fleet) TaskAdopted(ctx context.Context, id int64) (bool, error) {
	var yes bool
	err := f.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_versions WHERE task=? AND coalesce(json_extract(def,'$.replaces'),'')<>'')`, id).Scan(&yes)
	return yes, err
}

// TaskVersionDef is a saved definition, script included.
func (f *Fleet) TaskVersionDef(ctx context.Context, id int64, version int) (TaskVersion, error) {
	var def string
	var at int64
	v := TaskVersion{Version: version}
	if err := f.DB.QueryRowContext(ctx, `SELECT def,by,at FROM task_versions WHERE task=? AND version=?`, id, version).Scan(&def, &v.By, &at); err != nil {
		return v, err
	}
	var d agentproto.TaskDef
	if err := json.Unmarshal([]byte(def), &d); err != nil {
		return v, err
	}
	v.Def, v.At = &d, time.UnixMilli(at)
	return v, nil
}

// needTriggers refuses a task with the newer schedules or mounts for a
// machine whose agent didn't say it knows them: an older agent would apply
// it without its mounts, silently, and retire the unit it replaces.
func (f *Fleet) needTriggers(machine int64) error {
	name, ok := f.hasFeature(machine, agentproto.FeatureTaskTriggers)
	if ok {
		return nil
	}
	if f.measuresOnly(machine) {
		return ErrTaskInvalid{fmt.Sprintf(windowsNoTasks, name)}
	}
	return ErrTaskInvalid{fmt.Sprintf("The agent of %s does not know the \"boot\", \"path\" and \"manual\" schedules or required mounts (it is older, or has not connected since Farranest started): update it with install.sh and try again", name)}
}

const windowsNoTasks = "%s runs Windows, where the agent only measures: it cannot run tasks or backups"

func (f *Fleet) measuresOnly(machine int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.ms[machine]
	return m != nil && m.measuresOnly()
}

// hasFeature says whether the machine's agent reported feature, and the
// machine's name.
func (f *Fleet) hasFeature(machine int64, feature string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.ms[machine]
	if m == nil {
		return "", false
	}
	return m.name, slices.Contains(m.features, feature)
}

// Knows says whether the machine's agent told it has a feature.
func (f *Fleet) Knows(machine int64, feature string) bool {
	_, ok := f.hasFeature(machine, feature)
	return ok
}

func (f *Fleet) approvedMachine(id int64) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.ms[id]
	if m == nil || m.approval != "approved" {
		return "", false
	}
	return m.name, true
}

// CreateTask adds a task to a machine and applies it.
func (f *Fleet) CreateTask(ctx context.Context, machine int64, d agentproto.TaskDef, actor string) (Task, error) {
	name, ok := f.approvedMachine(machine)
	if !ok {
		return Task{}, sql.ErrNoRows
	}
	if f.measuresOnly(machine) {
		return Task{}, ErrTaskInvalid{fmt.Sprintf(windowsNoTasks, name)}
	}
	if err := f.withPlan(ctx, machine, &d); err != nil {
		return Task{}, err
	}
	if err := ValidateTask(d); err != nil {
		return Task{}, err
	}
	if newTriggers(d) {
		if err := f.needTriggers(machine); err != nil {
			return Task{}, err
		}
	}
	b, _ := json.Marshal(d)
	now := f.clock().UnixMilli()
	tx, err := f.DB.BeginTx(ctx, nil)
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO tasks(machine_id,name,def,version,updated_by,updated_at) VALUES(?,?,?,1,?,?) ON CONFLICT DO NOTHING`, machine, d.Name, string(b), actor, now)
	if err != nil {
		return Task{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Task{}, ErrTaskExists
	}
	id, _ := res.LastInsertId()
	if _, err := tx.ExecContext(ctx, `INSERT INTO task_versions(task,version,def,by,at) VALUES(?,1,?,?,?)`, id, string(b), actor, now); err != nil {
		return Task{}, err
	}
	if err := tx.Commit(); err != nil {
		return Task{}, err
	}
	f.Audit.Record(ctx, actor, "task.create", fmt.Sprintf("task:%d", id), fmt.Sprintf("Created the task “%s” on %s", d.Title, name), nil)
	f.syncCopyLocks(ctx, machine)
	f.SyncTasks(ctx, machine)
	t, _, err := f.Task(ctx, id)
	return t, err
}

// UpdateTask saves a new version of a task (its name and machine stay) and
// applies it. keepScript keeps the saved script whatever d says: it is how
// the routes that can't change scripts call it. expect, when not 0, is the
// version d was built from: a save made since gives ErrTaskChanged.
func (f *Fleet) UpdateTask(ctx context.Context, id int64, expect int, d agentproto.TaskDef, keepScript bool, actor string) (Task, error) {
	rows, err := f.taskRows(ctx, "WHERE id=?", id)
	if err != nil {
		return Task{}, err
	}
	if len(rows) == 0 {
		return Task{}, sql.ErrNoRows
	}
	old := rows[0]
	if expect != 0 && old.version != expect {
		return Task{}, ErrTaskChanged
	}
	d.Name = old.def.Name
	if keepScript {
		// A plan is the script written another way: it changes with it.
		d.Script, d.Plan = old.def.Script, old.def.Plan
	} else if err := f.withPlan(ctx, old.machine, &d); err != nil {
		return Task{}, err
	}
	if err := ValidateTask(d); err != nil {
		return Task{}, err
	}
	if newTriggers(d) && !newTriggers(old.def) {
		if err := f.needTriggers(old.machine); err != nil {
			return Task{}, err
		}
	}
	b, _ := json.Marshal(d)
	ob, _ := json.Marshal(old.def)
	if string(b) == string(ob) {
		return f.taskView(old, f.clock()), nil
	}
	v, now := old.version+1, f.clock().UnixMilli()
	tx, err := f.DB.BeginTx(ctx, nil)
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback()
	// Only over the version this save started from: a save in between would
	// otherwise be overwritten under the same version number.
	// The old version's refusal is not this one's: kept, it would mark the new
	// version refused and syncTasksIfNeeded would never send it.
	res, err := tx.ExecContext(ctx, `UPDATE tasks SET def=?, version=?, apply_error='', updated_by=?, updated_at=? WHERE id=? AND version=?`, string(b), v, actor, now, id, old.version)
	if err != nil {
		return Task{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		var left int
		tx.QueryRowContext(ctx, `SELECT count(*) FROM tasks WHERE id=?`, id).Scan(&left)
		if left == 0 {
			return Task{}, sql.ErrNoRows // deleted meanwhile
		}
		return Task{}, ErrTaskChanged
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO task_versions(task,version,def,by,at) VALUES(?,?,?,?,?)`, id, v, string(b), actor, now); err != nil {
		return Task{}, err
	}
	if err := tx.Commit(); err != nil {
		return Task{}, err
	}
	what := fmt.Sprintf("Changed the task “%s”: version %d", d.Title, v)
	if d.Script != old.def.Script {
		what = fmt.Sprintf("Changed the task “%s” (the script too): version %d", d.Title, v)
	}
	f.Audit.Record(ctx, actor, "task.update", fmt.Sprintf("task:%d", id), what, nil)
	if actor != "system" {
		f.syncCopyLocks(ctx, old.machine)
	}
	f.SyncTasks(ctx, old.machine)
	t, _, err := f.Task(ctx, id)
	return t, err
}

// deletedTask is a deleted task with its whole history, kept in the audit
// log so «Undo» can bring it back.
type deletedTask struct {
	ID       int64          `json:"id"`
	Machine  int64          `json:"machineId"`
	Name     string         `json:"name"`
	Def      string         `json:"def"`
	Version  int            `json:"version"`
	Versions []savedVersion `json:"versions"`
}

type savedVersion struct {
	Version int    `json:"version"`
	Def     string `json:"def"`
	By      string `json:"by"`
	At      int64  `json:"at"`
}

// DeleteTask removes a task: the agent stops it and deletes its files. The
// task and its versions go to the audit entry, which can undo it.
func (f *Fleet) DeleteTask(ctx context.Context, id int64, actor string) error {
	tx, err := f.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	d := deletedTask{ID: id}
	if err := tx.QueryRowContext(ctx, `SELECT machine_id,name,def,version FROM tasks WHERE id=?`, id).Scan(&d.Machine, &d.Name, &d.Def, &d.Version); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT version,def,by,at FROM task_versions WHERE task=? ORDER BY version`, id)
	if err != nil {
		return err
	}
	for rows.Next() {
		var v savedVersion
		if err := rows.Scan(&v.Version, &v.Def, &v.By, &v.At); err != nil {
			rows.Close()
			return err
		}
		d.Versions = append(d.Versions, v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM task_versions WHERE task=?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM tasks WHERE id=?`, id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	var def agentproto.TaskDef
	json.Unmarshal([]byte(d.Def), &def)
	f.Audit.Record(ctx, actor, "task.delete", fmt.Sprintf("task:%d", id), fmt.Sprintf("Deleted the task “%s”", def.Title), audit.NewUndo("task.restore", d))
	f.SyncTasks(ctx, d.Machine)
	return nil
}

// restoreTask is «Undo» on a deletion: the task comes back with its
// versions, under its old id if nothing took it, and goes to the agent.
func (f *Fleet) restoreTask(ctx context.Context, data json.RawMessage) error {
	var d deletedTask
	if err := json.Unmarshal(data, &d); err != nil {
		return err
	}
	if _, ok := f.approvedMachine(d.Machine); !ok {
		return errors.New("its machine is no longer in Farranest")
	}
	// Deleted by an older hub, it can have a script that creates its
	// repository. Replaced before it is saved, so no sync can send it.
	var def agentproto.TaskDef
	if err := json.Unmarshal([]byte(d.Def), &def); err != nil {
		return err
	}
	if def.Plan != nil && createsRepo(def.Script) {
		if err := f.withPlan(ctx, d.Machine, &def); err != nil {
			return fmt.Errorf("its saved script creates the repository when it cannot read it, and Farranest could not write a new one from the plan (%w). Create the backup again", err)
		}
		if b, _ := json.Marshal(def); string(b) != d.Def {
			d.Def, d.Version = string(b), d.Version+1
			d.Versions = append(d.Versions, savedVersion{Version: d.Version, Def: d.Def, By: "system", At: f.clock().UnixMilli()})
		}
	}
	tx, err := f.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// A NULL id takes a new one.
	res, err := tx.ExecContext(ctx, `INSERT INTO tasks(id,machine_id,name,def,version,updated_by,updated_at)
		VALUES((SELECT CASE WHEN EXISTS(SELECT 1 FROM tasks WHERE id=?) THEN NULL ELSE ? END),?,?,?,?,?,?) ON CONFLICT DO NOTHING`,
		d.ID, d.ID, d.Machine, d.Name, d.Def, d.Version, audit.UndoneBy(ctx), f.clock().UnixMilli())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("the machine already has a task called %s", d.Name)
	}
	id, _ := res.LastInsertId()
	for _, v := range d.Versions {
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_versions(task,version,def,by,at) VALUES(?,?,?,?,?)`, id, v.Version, v.Def, v.By, v.At); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	f.syncCopyLocks(ctx, d.Machine)
	f.SyncTasks(ctx, d.Machine)
	return nil
}

// AdoptProposal asks the agent what Farranest task would replace a hand-made job
// (tasks.inspect). It only reads; creating the task is CreateTask.
func (f *Fleet) AdoptProposal(ctx context.Context, jobID int64) (int64, agentproto.TaskDef, error) {
	mid, j, p, err := f.jobOf(jobID)
	if err != nil {
		return 0, agentproto.TaskDef{}, err
	}
	if j.Task != "" || j.Source != "systemd" || j.Unit == "" {
		return 0, agentproto.TaskDef{}, ErrTaskInvalid{"Only hand-made systemd tasks can be handed over to Farranest"}
	}
	raw, err := p.Call(ctx, "tasks.inspect", agentproto.UnitArgs{Unit: j.Unit})
	if err != nil {
		return 0, agentproto.TaskDef{}, err
	}
	var d agentproto.TaskDef
	return mid, d, json.Unmarshal(raw, &d)
}

// RunTask starts a task now.
func (f *Fleet) RunTask(ctx context.Context, id int64, actor string) error {
	rows, err := f.taskRows(ctx, "WHERE id=?", id)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return sql.ErrNoRows
	}
	p, err := f.peer(rows[0].machine)
	if err != nil {
		return ErrNotConnected
	}
	target := fmt.Sprintf("task:%d", id)
	if _, err := p.Call(ctx, "jobs.run", agentproto.JobArgs{ID: "task:" + rows[0].def.Name}); err != nil {
		f.Audit.Record(ctx, actor, "task.run", target, fmt.Sprintf("Failed to launch “%s”: %v", rows[0].def.Title, err), nil)
		return err
	}
	f.Audit.Record(ctx, actor, "task.run", target, fmt.Sprintf("Launched “%s”", rows[0].def.Title), nil)
	return nil
}

// SyncTasks sends the machine its whole set of tasks. An agent that is not
// connected gets them when it connects; what it refuses stays in
// apply_error, and the version it has in applied_version.
func (f *Fleet) SyncTasks(ctx context.Context, machine int64) {
	defer f.Hub.Publish("tasks", map[string]any{"machineId": machine})
	// Held from reading the set to recording the answer: the last set read
	// is the last one the agent gets.
	mu, _ := f.taskSync.LoadOrStore(machine, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	p, err := f.peer(machine)
	if err != nil {
		return
	}
	rows, err := f.taskRows(ctx, "WHERE machine_id=?", machine)
	if err != nil {
		return
	}
	args := agentproto.TasksApplyArgs{Tasks: []agentproto.TaskDef{}}
	names := f.repoNames(ctx)
	copies := map[int64][]agentproto.TaskDef{}
	for _, r := range rows {
		copies[r.id] = copyTasks(r.def, names)
		args.Tasks = append(append(args.Tasks, r.def), copies[r.id]...)
	}
	// Not the caller's cancel: the lock must stay held while the agent may
	// still be applying this set.
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	raw, err := p.Call(c, "tasks.apply", args)
	// What the agent answered is recorded even if the caller went away.
	ctx = context.WithoutCancel(ctx)
	var refused *RemoteError
	if err != nil && !errors.As(err, &refused) {
		// It never reached the agent (gone, timeout): not a refusal. The
		// tasks stay pending and the next jobs report sends them again.
		return
	}
	if err != nil {
		for _, r := range rows {
			f.DB.ExecContext(ctx, `UPDATE tasks SET apply_error=? WHERE id=? AND version=?`, fmt.Sprintf("The agent did not apply them: %s", err), r.id, r.version)
		}
		return
	}
	var res agentproto.TasksApplyResult
	json.Unmarshal(raw, &res)
	for _, r := range rows {
		e := res.Errors[r.def.Name]
		for _, c := range copies[r.id] {
			if x := res.Errors[c.Name]; x != "" && e == "" {
				e = fmt.Sprintf("“%s”: %s", c.Title, x)
			}
		}
		if e != "" {
			f.DB.ExecContext(ctx, `UPDATE tasks SET apply_error=? WHERE id=? AND version=?`, e, r.id, r.version)
		} else {
			f.DB.ExecContext(ctx, `UPDATE tasks SET applied_version=?, apply_error='' WHERE id=? AND version=?`, r.version, r.id, r.version)
		}
	}
}

// syncTasksIfNeeded runs after a jobs report: the agent has Farranest tasks Farranest
// doesn't know (deleted while it was away) or misses some Farranest has.
func (f *Fleet) syncTasksIfNeeded(ctx context.Context, machine int64, r agentproto.JobsReport) {
	rows, err := f.taskRows(ctx, "WHERE machine_id=?", machine)
	if err != nil {
		return
	}
	want := map[string]bool{}
	refused := map[string]bool{}
	pending := false
	for _, t := range rows {
		for _, d := range append(copyTasks(t.def, nil), t.def) {
			want[d.Name], refused[d.Name] = true, t.applyErr != ""
		}
		pending = pending || (t.applied != t.version && t.applyErr == "")
	}
	have := map[string]bool{}
	for _, j := range r.Jobs {
		if j.Task != "" {
			have[j.Task] = true
			if !want[j.Task] {
				pending = true
			}
		}
	}
	for n := range want {
		if !have[n] && !refused[n] {
			pending = true
		}
	}
	if pending {
		f.SyncTasks(ctx, machine)
	}
}

func (f *Fleet) forgetTasks(ctx context.Context, machine int64) {
	f.DB.ExecContext(ctx, `DELETE FROM task_versions WHERE task IN (SELECT id FROM tasks WHERE machine_id=?)`, machine)
	f.DB.ExecContext(ctx, `DELETE FROM tasks WHERE machine_id=?`, machine)
}
