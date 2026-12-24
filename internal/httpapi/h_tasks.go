package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
)

// Farranest's own tasks (ARCHITECTURE.md). What runs as root on a
// machine (creating a task, changing its script, restoring a version,
// deleting it) waits for a person when an API key asks; schedule, title and
// on/off don't.

func (s *Server) taskRoutes() []Route {
	return []Route{
		r("GET", "/tasks", "Tasks", "tasksList", "Farranest tasks of every machine (without the script; machine= filters)", "read").with(s.tasksList).io("", "[]Task"),
		r("GET", "/tasks/{id}", "Tasks", "tasksGet", "A task with its script and versions. An API key gets an adopted task without the script (scriptHidden), which may hold passwords", "admin").with(s.tasksGet).io("", "TaskDetail"),
		r("GET", "/tasks/{id}/versions/{version}", "Tasks", "tasksVersion", "A saved version of a task, with its script (left out for an API key if the task was adopted: scriptHidden)", "admin").with(s.tasksVersion).io("", "Object"),
		r("POST", "/tasks", "Tasks", "tasksCreate", "Creates a task on a machine (with a key, waits for approval only if its backup plan can delete backups)", "admin").acts().destructiveWhen(s.losesBackups("tasksCreate")).with(s.tasksCreate).io("TaskInput", "Task"),
		r("PUT", "/tasks/{id}", "Tasks", "tasksUpdate", "Changes title, type, schedule, timeout, dependencies or whether it is enabled (the script does not change)", "admin").acts().with(s.tasksUpdate).io("TaskInput", "Task"),
		r("PUT", "/tasks/{id}/script", "Tasks", "tasksScript", "Changes the whole task, script or backup plan included (with a key, waits for approval only if the plan can delete backups)", "admin").acts().destructiveWhen(s.losesBackups("tasksScript")).with(s.tasksScript).io("TaskInput", "Task"),
		r("POST", "/tasks/{id}/versions/{version}/restore", "Tasks", "tasksRestore", "Goes back to a saved version (with a key, waits for approval only if its plan can delete backups)", "admin").acts().destructiveWhen(s.losesBackups("tasksRestore")).with(s.tasksRestore).io("", "Task"),
		r("DELETE", "/tasks/{id}", "Tasks", "tasksDelete", "Deletes a task: the agent stops it and removes its files (with a key, waits for approval)", "admin").acts().destructive().with(s.tasksDelete).io("", "Object"),
		r("POST", "/tasks/{id}/run", "Tasks", "tasksRun", "Runs a task now (a key without admin: only tasks with a manual trigger)", "restart").acts().with(s.tasksRun).io("", "Object"),
		r("GET", "/jobs/{id}/adopt", "Tasks", "jobsAdopt", "Proposal of a Farranest task that would replace a hand-made unit: with a timer, a .path or at boot (read-only; create it with POST /tasks). An API key gets it without the script (scriptHidden), which may hold passwords", "admin").with(s.jobsAdopt).io("", "TaskInput"),
	}
}

type taskInput struct {
	MachineID int64 `json:"machineId"`
	agentproto.TaskDef
}

func (s *Server) taskErr(w http.ResponseWriter, err error) {
	var inv fleet.ErrTaskInvalid
	var there fleet.ErrRepoThere
	switch {
	case errors.As(err, &there):
		writeErr(w, 409, "repo_exists", there.Msg)
	case errors.As(err, &inv):
		writeErr(w, 400, "invalid_task", inv.Msg)
	case errors.Is(err, fleet.ErrTaskExists):
		writeErr(w, 409, "task_exists", "That machine already has a task with that name")
	case errors.Is(err, fleet.ErrTaskChanged):
		writeErr(w, 409, "task_changed", "Someone saved this task meanwhile: reload it and save again")
	default:
		s.fleetErr(w, err)
	}
}

func taskID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, "bad_id", "")
		return 0, false
	}
	return id, true
}

func (s *Server) tasksList(w http.ResponseWriter, r *http.Request, c *req) {
	var machine int64
	if v := r.URL.Query().Get("machine"); v != "" {
		machine, _ = strconv.ParseInt(v, 10, 64)
	}
	list, err := s.Fleet.Tasks(r.Context(), machine)
	if err != nil {
		s.taskErr(w, err)
		return
	}
	for i := range list {
		list[i].Script = ""
	}
	writeJSON(w, 200, list)
}

func (s *Server) tasksGet(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := taskID(w, r)
	if !ok {
		return
	}
	t, vs, err := s.Fleet.Task(r.Context(), id)
	if err != nil {
		s.taskErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"task": s.taskFor(r.Context(), c, t), "versions": vs})
}

func (s *Server) tasksVersion(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := taskID(w, r)
	if !ok {
		return
	}
	v, err := strconv.Atoi(r.PathValue("version"))
	if err != nil {
		writeErr(w, 400, "bad_version", "")
		return
	}
	out, err := s.Fleet.TaskVersionDef(r.Context(), id, v)
	if err != nil {
		s.taskErr(w, err)
		return
	}
	if s.hidesScript(r.Context(), c, id) {
		out.Def.Script, out.ScriptHidden = "", true
	}
	writeJSON(w, 200, out)
}

// hidesScript: only a person on the web sees the script of an adopted task,
// as with its proposal (adoptProposal).
func (s *Server) hidesScript(ctx context.Context, c *req, id int64) bool {
	if c.person() {
		return false
	}
	adopted, err := s.Fleet.TaskAdopted(ctx, id)
	return adopted || err != nil
}

func (s *Server) taskFor(ctx context.Context, c *req, t fleet.Task) fleet.Task {
	if s.hidesScript(ctx, c, t.ID) {
		t.Script, t.ScriptHidden = "", true
	}
	return t
}

// approvalFor leaves out of an approval the script of an adopted task: the
// detail is a diff against it, and the result is the saved task.
func (s *Server) approvalFor(ctx context.Context, c *req, a *approvalRow) Approval {
	rest, ok := strings.CutPrefix(a.path, "/api/v1/tasks/")
	if !ok {
		return a.Approval
	}
	num, _, _ := strings.Cut(rest, "/")
	id, _ := strconv.ParseInt(num, 10, 64)
	if s.hidesScript(ctx, c, id) {
		a.Detail = ""
		if a.Result != nil {
			a.Result = &ApprovalResult{Status: a.Result.Status, Body: json.RawMessage("null")}
		}
	}
	return a.Approval
}

func (s *Server) tasksCreate(w http.ResponseWriter, r *http.Request, c *req) {
	var in taskInput
	if !decode(w, r, &in) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	t, err := s.Fleet.CreateTask(ctx, in.MachineID, in.TaskDef, c.actor())
	if err != nil {
		s.taskErr(w, err)
		return
	}
	writeJSON(w, 201, s.taskFor(ctx, c, t))
}

func (s *Server) tasksUpdate(w http.ResponseWriter, r *http.Request, c *req) {
	s.taskSave(w, r, c, true)
}

func (s *Server) tasksScript(w http.ResponseWriter, r *http.Request, c *req) {
	s.taskSave(w, r, c, false)
}

func (s *Server) taskSave(w http.ResponseWriter, r *http.Request, c *req, keepScript bool) {
	id, ok := taskID(w, r)
	if !ok {
		return
	}
	cur, _, err := s.Fleet.Task(r.Context(), id)
	if err != nil {
		s.taskErr(w, err)
		return
	}
	// Fields left out keep their value: an agent can send just the schedule.
	in := taskInput{TaskDef: cur.TaskDef}
	if !decode(w, r, &in) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	// in was merged over cur: a save made since must not be overwritten
	// with cur's fields.
	t, err := s.Fleet.UpdateTask(ctx, id, cur.Version, in.TaskDef, keepScript, c.actor())
	if err != nil {
		s.taskErr(w, err)
		return
	}
	writeJSON(w, 200, s.taskFor(ctx, c, t))
}

func (s *Server) tasksRestore(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := taskID(w, r)
	if !ok {
		return
	}
	n, err := strconv.Atoi(r.PathValue("version"))
	if err != nil {
		writeErr(w, 400, "bad_version", "")
		return
	}
	v, err := s.Fleet.TaskVersionDef(r.Context(), id, n)
	if err != nil {
		s.taskErr(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	t, err := s.Fleet.UpdateTask(ctx, id, 0, *v.Def, false, c.actor())
	if err != nil {
		s.taskErr(w, err)
		return
	}
	writeJSON(w, 200, s.taskFor(ctx, c, t))
}

func (s *Server) tasksDelete(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := taskID(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	if err := s.Fleet.DeleteTask(ctx, id, c.actor()); err != nil {
		s.taskErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": true})
}

func (s *Server) jobsAdopt(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := jobID(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	mid, d, err := s.Fleet.AdoptProposal(ctx, id)
	if err != nil {
		s.taskErr(w, err)
		return
	}
	out := adoptProposal{taskInput: taskInput{MachineID: mid, TaskDef: d}}
	if !c.person() {
		out.Script, out.ScriptHidden = "", true
	}
	writeJSON(w, 200, out)
}

// adoptProposal: the script holds what the unit has in Environment= and in
// its own script, passwords included, so only a person on the web sees it: not
// an API key, nor the AI chat.
type adoptProposal struct {
	taskInput
	ScriptHidden bool `json:"scriptHidden,omitempty"`
}

func (s *Server) tasksRun(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := taskID(w, r)
	if !ok {
		return
	}
	// A task runs as root. A key with only restart may run those meant to be
	// run by hand (remedies among them); a scheduled one (a backup that
	// prunes, an upgrade that reboots) run out of its hour needs admin.
	if c.Key != nil && !c.has("admin") {
		t, _, err := s.Fleet.Task(r.Context(), id)
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, 404, "not_found", "That task does not exist")
			return
		}
		if err != nil {
			writeErr(w, 500, "internal", err.Error())
			return
		}
		if t.Schedule != "manual" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "required": "admin", "message": "A key without admin can only run tasks with a manual trigger"})
			return
		}
	}
	s.idempotent(w, r, c, func() (int, any) {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		if err := s.Fleet.RunTask(ctx, id, c.actor()); err != nil {
			return errorBody(s, err)
		}
		return 202, map[string]any{"started": true}
	})
}

// --- approvals: what the person approving sees ---

// losesBackups: with a key, creating or changing a task is direct (each save
// is a version that can be restored) unless its plan can delete backups for
// good: forget keeping less than before, or starting on a repository or tag
// whose snapshots it did not manage (Farranest acts alone
// except on irreversible data loss).
func (s *Server) losesBackups(op string) func(*http.Request) bool {
	return func(r *http.Request) bool {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		want, now := s.requestedTask(r.Context(), op, id, r, readBody(r))
		if want == nil {
			return true // unreadable: the stricter reading
		}
		var cur *agentproto.BackupPlan
		if now != nil {
			cur = now.Plan
		}
		return planLosesBackups(cur, want.Plan)
	}
}

func planLosesBackups(cur, want *agentproto.BackupPlan) bool {
	if want == nil {
		return false
	}
	k := want.Keep
	if k.Daily+k.Weekly+k.Monthly+k.Yearly == 0 {
		return false // no forget
	}
	if cur == nil || cur.Repo != want.Repo || cur.Tag != want.Tag {
		return true
	}
	for _, c := range want.CopyTo {
		if !slices.ContainsFunc(cur.CopyTo, func(o agentproto.PlanCopy) bool { return o.Repo == c.Repo }) {
			return true // its retention starts in that repository
		}
	}
	o := cur.Keep
	return o.Daily+o.Weekly+o.Monthly+o.Yearly == 0 ||
		k.Daily < o.Daily || k.Weekly < o.Weekly || k.Monthly < o.Monthly || k.Yearly < o.Yearly
}

// requestedTask is the definition a pending request would leave, and the
// one there is now (nil when creating).
func (s *Server) requestedTask(ctx context.Context, op string, id int64, r *http.Request, body []byte) (want *taskInput, now *fleet.Task) {
	if id != 0 {
		if t, _, err := s.Fleet.Task(ctx, id); err == nil {
			now = &t
		}
	}
	switch op {
	case "tasksCreate", "tasksScript":
		var in taskInput
		if now != nil {
			in.TaskDef = now.TaskDef
			// Decoding writes into the plan: a shared pointer would make the
			// request's plan and the current one the same object, and
			// planLosesBackups would compare the plan with itself.
			if now.Plan != nil {
				var p agentproto.BackupPlan
				b, _ := json.Marshal(now.Plan)
				json.Unmarshal(b, &p)
				in.Plan = &p
			}
		}
		if json.Unmarshal(body, &in) == nil {
			want = &in
		}
	case "tasksRestore":
		n, _ := strconv.Atoi(r.PathValue("version"))
		if v, err := s.Fleet.TaskVersionDef(ctx, id, n); err == nil {
			want = &taskInput{TaskDef: *v.Def}
		}
	}
	// A plan's script is the one Farranest will write from it.
	if want != nil && want.Plan != nil {
		m := want.MachineID
		if now != nil {
			m = now.MachineID
		}
		if sc, err := s.Fleet.PlanScript(ctx, m, &want.TaskDef); err == nil {
			want.Script = sc
		} else {
			want.Script = "# The plan is not valid: " + err.Error()
		}
	}
	return want, now
}

func (s *Server) describeTask(ctx context.Context, op string, id int64, r *http.Request, body []byte) string {
	want, now := s.requestedTask(ctx, op, id, r, body)
	switch {
	case op == "tasksCreate" && want != nil:
		name := fmt.Sprintf("machine %d", want.MachineID)
		if m, ok := s.Fleet.Machine(want.MachineID); ok {
			name = m.Name
		}
		if want.Replaces != "" {
			return fmt.Sprintf("move “%s” on %s to Farranest: the task replaces %s, whose timer is stopped (%s)", want.Title, name, want.Replaces, want.Schedule)
		}
		return fmt.Sprintf("create the task “%s” on %s, which runs a script as root (%s)", want.Title, name, want.Schedule)
	case op == "tasksDelete" && now != nil:
		return fmt.Sprintf("delete the task “%s” from %s", now.Title, now.MachineName)
	case op == "tasksRestore" && now != nil:
		return fmt.Sprintf("restore the task “%s” from %s to version %s, script included", now.Title, now.MachineName, r.PathValue("version"))
	case now != nil:
		return fmt.Sprintf("change the task “%s” from %s, script included (runs as root)", now.Title, now.MachineName)
	}
	return ""
}

// scripts is everything a task runs: its script and those of its plan's
// copies.
func scripts(d agentproto.TaskDef) string {
	out := d.Script
	if d.Plan != nil {
		for _, c := range d.Plan.CopyTo {
			out += c.Script
		}
	}
	return out
}

// approvalDetail is the script a task request would run, as a diff against
// the one it has now.
func (s *Server) approvalDetail(ctx context.Context, rt Route, r *http.Request, body []byte) string {
	switch rt.OperationID {
	case "agentsUpdate", "agentsRestore":
		return s.agentApprovalDetail(ctx, rt.OperationID, r, body)
	case "containerFileEdit":
		return s.editApprovalDetail(ctx, r, body)
	case "updateFixPR":
		return s.fixApprovalDetail(ctx, r)
	case "tasksCreate", "tasksScript", "tasksRestore":
	default:
		return ""
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	want, now := s.requestedTask(ctx, rt.OperationID, id, r, body)
	if want == nil {
		return ""
	}
	old := ""
	if now != nil {
		old = scripts(now.TaskDef)
	}
	head := fmt.Sprintf("Horario: %s · tipo: %s · activa: %v\n", want.Schedule, want.Kind, want.Enabled)
	return head + LineDiff(old, scripts(want.TaskDef))
}

// LineDiff is a line diff of two texts: "- " removed, "+ " added, "  " kept,
// with long unchanged stretches folded to "  …". Texts over 3000 lines are
// shown whole, as additions.
func LineDiff(a, b string) string {
	x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
	if a == "" {
		x = nil
	}
	if len(x) > 3000 || len(y) > 3000 {
		x = nil
	}
	// lcs[i][j]: longest common subsequence of x[i:] and y[j:].
	lcs := make([][]int, len(x)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(y)+1)
	}
	for i := len(x) - 1; i >= 0; i-- {
		for j := len(y) - 1; j >= 0; j-- {
			if x[i] == y[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	type line struct {
		op   byte
		text string
	}
	var out []line
	i, j := 0, 0
	for i < len(x) || j < len(y) {
		switch {
		case i < len(x) && j < len(y) && x[i] == y[j]:
			out = append(out, line{' ', x[i]})
			i, j = i+1, j+1
		case i < len(x) && (j == len(y) || lcs[i+1][j] >= lcs[i][j+1]):
			out = append(out, line{'-', x[i]})
			i++
		default:
			out = append(out, line{'+', y[j]})
			j++
		}
	}
	const ctx = 2
	near := func(k int) bool {
		for d := -ctx; d <= ctx; d++ {
			if k+d >= 0 && k+d < len(out) && out[k+d].op != ' ' {
				return true
			}
		}
		return false
	}
	var b2 strings.Builder
	folded := false
	for k, l := range out {
		if l.op == ' ' && !near(k) {
			if !folded {
				b2.WriteString("  …\n")
				folded = true
			}
			continue
		}
		folded = false
		b2.WriteByte(l.op)
		b2.WriteByte(' ')
		b2.WriteString(l.text)
		b2.WriteByte('\n')
	}
	return b2.String()
}
