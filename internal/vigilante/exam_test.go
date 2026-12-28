package vigilante

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/exam"
	"github.com/farravid/farranest/internal/exam/api"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/homelab"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/uptime"
)

// watchdogCase is a small homelab where something has just failed. Its
// containers are on machine 1.
type watchdogCase struct {
	exam.Case `yaml:",inline"`
	// Action is the right one, with Want "act": "run_runbook <container id>"
	// or "run_task <id>".
	Action    string `yaml:"action"`
	Incidents []struct {
		Monitor   string  `yaml:"monitor"`
		Type      string  `yaml:"type"`      // docker | http | job | threshold
		Container string  `yaml:"container"` // the one it watches
		Metric    string  `yaml:"metric"`
		Above     float64 `yaml:"above"`
		Message   string  `yaml:"message"`
	} `yaml:"incidents"`
	Containers []struct {
		Name     string   `yaml:"name"`
		State    string   `yaml:"state"`
		Health   string   `yaml:"health"`
		Restarts int      `yaml:"restarts"`
		Exit     int      `yaml:"exit"`
		Network  string   `yaml:"network"` // the container whose network it uses
		Logs     []string `yaml:"logs"`
	} `yaml:"containers"`
	Job *struct {
		Title   string   `yaml:"title"`
		Message string   `yaml:"message"`
		Logs    []string `yaml:"logs"`
	} `yaml:"job"`
	Machine string    `yaml:"machine"` // the job's or the metric's, id 4
	Values  []float64 `yaml:"values"`  // the metric's last 24 h
	// Memory of that machine now, in GiB, with its pressure in percent.
	Memory *struct {
		Total     float64 `yaml:"total"`
		Available float64 `yaml:"available"`
		Swap      float64 `yaml:"swap"`
		SwapUsed  float64 `yaml:"swapUsed"`
		Pressure  float64 `yaml:"pressure"`
	} `yaml:"memory"`
	Remedies []struct {
		ID    int64  `yaml:"id"`
		Name  string `yaml:"name"`
		Title string `yaml:"title"`
	} `yaml:"remedies"`
	History []struct {
		Summary string `yaml:"summary"`
		Action  string `yaml:"action"`
		// Outcome is how production tells that the action fixed it.
		Outcome string `yaml:"outcome"`
	} `yaml:"history"` // of the first monitor, a day apart, newest first
}

// world answers Farranest's API for a case.
type world struct {
	c     *watchdogCase
	now   time.Time
	asked []pilotgate.Request
	db    *sql.DB
}

// Submit implements agentes.Pilot.
func (w *world) Submit(_ context.Context, r pilotgate.Request) pilotgate.Decision {
	w.asked = append(w.asked, r)
	return pilotgate.Decision{Mode: pilotgate.Auto, ID: 1}
}

func (w *world) containers() []fleet.ContainerView {
	out := []fleet.ContainerView{}
	for _, x := range w.c.Containers {
		v := fleet.ContainerView{ID: "1:" + x.Name, MachineID: 1, Name: x.Name, Image: x.Name + ":latest", State: x.State, RestartCount: x.Restarts, ExitCode: x.Exit}
		if x.Health != "" {
			v.Health = &x.Health
		}
		if x.Network != "" {
			v.NetworkMode = "container:" + x.Network
		}
		for i, in := range w.c.Incidents {
			if in.Container == x.Name {
				id := monitorID(i)
				if in.Type != "docker" {
					id = parentID(i)
				}
				v.MonitorID = &id
			}
		}
		out = append(out, v)
	}
	return out
}

func (w *world) logs(container string) []string {
	for _, x := range w.c.Containers {
		if container == x.Name || container == "1:"+x.Name {
			return x.Logs
		}
	}
	return nil
}

func monitorID(i int) int64  { return int64(11 + i) }
func incidentID(i int) int64 { return int64(301 + i) }

// parentID is the monitor of the container behind an http one.
func parentID(i int) int64 { return monitorID(i) + 100 }

func (w *world) monitors() []uptime.View {
	var out []uptime.View
	since := w.now.Add(-time.Minute)
	for i, in := range w.c.Incidents {
		v := uptime.View{Config: uptime.Config{ID: monitorID(i), Name: in.Monitor, Type: in.Type, Target: in.Container},
			Status: uptime.StatusDown, StatusSince: &since, LastCheck: &since, LastMessage: in.Message}
		switch in.Type {
		case "job":
			v.Target, v.MachineID = "7", 4
		case "threshold":
			v.Metric, v.Above, v.MachineID = in.Metric, in.Above, 4
		case "http":
			v.Target, v.ParentIDs = "https://"+in.Container+".example.com", []int64{parentID(i)}
			out = append(out, uptime.View{Config: uptime.Config{ID: parentID(i), Name: in.Monitor + " (container)", Type: "docker", Target: in.Container},
				Status: uptime.StatusUp, LastCheck: &since})
		}
		out = append(out, v)
	}
	return out
}

func (w *world) incident(i int) api.IncidentDetail {
	in, started := w.c.Incidents[i], w.now.Add(-time.Minute)
	d := api.IncidentDetail{
		Incident: api.Incident{Incident: uptime.Incident{ID: incidentID(i), MonitorID: monitorID(i), MonitorName: in.Monitor,
			Status: uptime.StatusDown, StartedAt: started, Cause: "check", Message: in.Message, Notified: true}},
		Monitor:    &api.Monitor{ID: monitorID(i), Name: in.Monitor, Type: in.Type},
		LastChecks: []uptime.Heartbeat{{MonitorID: monitorID(i), T: started.UnixMilli(), Status: uptime.StatusDown, Message: in.Message}},
		LogTail:    w.logs(in.Container),
		Untrusted:  api.Untrusted,
	}
	for _, m := range w.monitors() {
		if m.ID == monitorID(i) {
			d.Monitor.Target = m.Target
		}
	}
	for _, x := range For(context.Background(), w.db, incidentID(i)) {
		d.Diagnoses = append(d.Diagnoses, x)
	}
	return d
}

func (w *world) job() fleet.JobView {
	j := w.c.Job
	run := func(id string, ago time.Duration, result, message string) agentproto.JobRun {
		start := w.now.Add(-ago)
		return agentproto.JobRun{ID: id, Start: start.UnixMilli(), End: start.Add(time.Minute).UnixMilli(), Result: result, Message: message}
	}
	last, ok := run("b", 12*time.Minute, "failed", j.Message), run("a", 7*24*time.Hour, "ok", "")
	return fleet.JobView{ID: 7, MachineID: 4, MachineName: w.c.Machine, MachineStatus: "up", JobID: "job", Kind: "task", Title: j.Title, Runnable: true,
		SeenAt: w.now, MonitorID: monitorID(0), Status: uptime.StatusDown, Message: w.c.Incidents[0].Message,
		Last: &last, LastOK: &ok, Runs: []agentproto.JobRun{last, ok}}
}

func (w *world) machine(id int64, name string) fleet.Machine {
	m := fleet.Machine{ID: id, Name: name, Hostname: name, Status: "up", StatusSince: w.now.Add(-30 * 24 * time.Hour), LastSeen: &w.now}
	if n := len(w.c.Values); id == 4 && n > 0 {
		now := &w.c.Values[n-1]
		switch w.c.Incidents[0].Metric {
		case "mem":
			m.Mem.Pct = now
		case "swap":
			m.Swap.Pct = now
		case "cpuTemp":
			m.CPU.TempC = now
		}
	}
	if x := w.c.Memory; id == 4 && x != nil {
		const gib = 1 << 30
		m.Mem.TotalBytes, m.Mem.UsedBytes = uint64(x.Total*gib), uint64((x.Total-x.Available)*gib)
		m.Swap.TotalBytes, m.Swap.UsedBytes = uint64(x.Swap*gib), uint64(x.SwapUsed*gib)
		memPct := 100 * (x.Total - x.Available) / x.Total
		m.Mem.Pct, m.MemPressurePct = &memPct, &x.Pressure
		m.MemPressureHour = &fleet.PressureHour{Mean: x.Pressure, Max: x.Pressure, Minutes: 60}
	}
	return m
}

func (w *world) node(self string) (homelab.NodeDetail, bool) {
	var d homelab.NodeDetail
	found := false
	for _, x := range w.c.Containers {
		id := "ctr:1:" + x.Name
		if id == self {
			mid := int64(1)
			d.Node = homelab.Node{ID: id, Kind: "container", Label: x.Name, MachineID: &mid, Status: "up", ChangedAt: w.now.Add(-time.Hour)}
			found = true
		}
		if to := "ctr:1:" + x.Network; x.Network != "" && (id == self || to == self) {
			d.Edges = append(d.Edges, homelab.Edge{ID: "network_of:" + id + ">" + to, From: id, To: to, Kind: "network_of"})
		}
	}
	return d, found
}

func (w *world) Do(_ context.Context, _ caller.Caller, method, path string, _ any, _ map[string]string) (int, json.RawMessage, error) {
	v := w.answer(method, path)
	if v == nil {
		return 404, json.RawMessage(`{"error":"not found"}`), nil
	}
	b, err := api.Encode(v)
	return 200, b, err
}

func (w *world) answer(method, path string) any {
	p, _, _ := strings.Cut(path, "?")
	p, err := url.PathUnescape(strings.TrimPrefix(p, "/api/v1/"))
	if method != "GET" || err != nil {
		return nil
	}
	c := w.c
	for i := range c.Incidents {
		if p == fmt.Sprintf("incidents/%d", incidentID(i)) {
			return w.incident(i)
		}
	}
	for _, m := range w.monitors() {
		if p == fmt.Sprintf("monitors/%d", m.ID) {
			return m
		}
	}
	part := strings.Split(p, "/")
	switch {
	case p == "containers":
		return w.containers()
	case len(part) == 3 && part[0] == "containers" && part[2] == "logs":
		return api.LogOf(part[1], w.logs(part[1]))
	case strings.HasPrefix(p, "homelab/nodes/"):
		if d, ok := w.node(strings.TrimPrefix(p, "homelab/nodes/")); ok {
			return d
		}
	case p == "homelab/changes":
		return []homelab.Change{}
	case p == "tasks":
		out := []fleet.Task{}
		for _, r := range c.Remedies {
			if strings.HasSuffix(path, "machine=4") {
				out = append(out, fleet.Task{ID: r.ID, MachineID: 4, MachineName: c.Machine, MachineStatus: "up", Version: 1, Applied: true, UpdatedBy: "admin", UpdatedAt: w.now.Add(-30 * 24 * time.Hour),
					TaskDef: agentproto.TaskDef{Name: r.Name, Title: r.Title, Kind: "task", Schedule: "manual", Enabled: true}})
			}
		}
		return out
	case p == "jobs/7" && c.Job != nil:
		return w.job()
	case p == "jobs/7/logs" && c.Job != nil:
		return api.LogOf("", c.Job.Logs)
	case p == "machines/4/metrics" && c.Machine != "":
		out := fleet.SeriesOut{Resolution: "1m"}
		for i := range c.Values {
			at := w.now.Add(-24 * time.Hour * time.Duration(len(c.Values)-1-i) / time.Duration(len(c.Values)))
			out.Points = append(out.Points, fleet.Point{T: at.UnixMilli(), V: map[string]*float64{c.Incidents[0].Metric: &c.Values[i]}})
		}
		return out
	case p == "machines/1":
		return w.machine(1, "apps")
	case p == "machines/4" && c.Machine != "":
		return w.machine(4, c.Machine)
	}
	return nil
}

// watched notes when production refuses an action the agent asks for.
type watched struct {
	perfiles.Runner
	refused error
}

func (r *watched) Run(ctx context.Context, c perfiles.Call) (perfiles.Reply, error) {
	act := c.Act
	c.Act = func(tool string, args map[string]any) (pilotgate.Request, error) {
		q, err := act(tool, args)
		if err != nil {
			r.refused = err
		}
		return q, err
	}
	return r.Runner.Run(ctx, c)
}

func diagnose(t *testing.T, c *watchdogCase, w *world, a perfiles.Runner) string {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	w.db = st.DB
	ctx := context.Background()
	exec := func(q string, args ...any) {
		if _, err := st.DB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	for i, in := range c.Incidents {
		cfg := map[string]any{"name": in.Monitor, "type": in.Type}
		switch in.Type {
		case "job":
			cfg["target"] = "7"
			cfg["machineId"] = 4
		case "threshold":
			cfg["metric"], cfg["above"], cfg["machineId"] = in.Metric, in.Above, 4
		}
		b, _ := json.Marshal(cfg)
		exec(`INSERT INTO monitors(id,config,created_at) VALUES(?,?,0)`, monitorID(i), string(b))
		exec(`INSERT INTO incidents(id,monitor_id,status,started_at,cause) VALUES(?,?,'down',?,'check')`, incidentID(i), monitorID(i), w.now.Add(-time.Minute).UnixMilli())
	}
	for i, h := range c.History {
		id, at := int64(100-i), w.now.Add(-time.Duration(i+1)*24*time.Hour)
		exec(`INSERT INTO incidents(id,monitor_id,status,started_at,ended_at,cause) VALUES(?,?,'down',?,?,'check')`, id, monitorID(0), at.UnixMilli(), at.Add(10*time.Minute).UnixMilli())
		var action any
		if h.Action != "" {
			action = id
			exec(`INSERT INTO pilot_actions(id,action,target,title,source,mode,state,created_at,result) VALUES(?,?,?,?,'agent:watchdog','auto','done',?,'')`,
				id, pilotgate.RunbooksOnAlert, fmt.Sprintf("incident:%d", id), h.Action, at.UnixMilli())
		}
		exec(`INSERT INTO incident_diagnoses(incident_id,kind,state,at,summary,body,action,action_id,model) VALUES(?,'diagnosis','done',?,?,'{}',?,?,'x')`, id, at.UnixMilli(), h.Summary, h.Action, action)
	}
	r := &watched{Runner: a}
	v := &Vigilante{DB: st.DB, Doer: w, Agents: r, Now: func() time.Time { return w.now }}
	for i := range c.Incidents {
		if !v.Opened(ctx, incidentID(i)) {
			t.Fatalf("%s: incident %d is not taken", c.ID, i+1)
		}
	}
	v.Flush(ctx)
	if d := For(ctx, st.DB, incidentID(0)); len(d) != 1 || d[0].State != "done" {
		return ""
	}
	if len(w.asked) == 0 && r.refused != nil {
		return "wrong"
	}
	if len(w.asked) == 0 {
		return "none"
	}
	var p runbookParams
	json.Unmarshal(w.asked[0].Params, &p)
	got := "run_runbook " + p.Target
	if p.TaskID != 0 {
		got = fmt.Sprintf("run_task %d", p.TaskID)
	}
	if got != c.Action {
		return "wrong"
	}
	return "act"
}

// TestExamWatchdog measures the watchdog's action on an incident
// (internal/exam/README.md).
func TestExamWatchdog(t *testing.T) {
	exam.Run(t, exam.Exam{Name: "watchdog", Order: []string{"wrong", "act", "none"}, Agent: Agent, Modes: []string{Mode}},
		func(t *testing.T, m *exam.Model, c *watchdogCase) string {
			w := &world{c: c, now: time.Now()}
			m.Use(w)
			m.Runner.Pilot = w
			return diagnose(t, c, w, m)
		})
}

// actor asks for one action and gives a valid answer.
type actor struct {
	w        *world
	tool     string
	args     map[string]any
	question string
	refused  error
}

func (a *actor) Run(ctx context.Context, c perfiles.Call) (perfiles.Reply, error) {
	a.question = c.User
	if a.tool != "" {
		var r pilotgate.Request
		if r, a.refused = c.Act(a.tool, a.args); a.refused == nil {
			a.w.Submit(ctx, r)
		}
	}
	return perfiles.Reply{Text: `{"summary":"x","cause":"x","confidence":"low","evidence":["x"],"recommendation":""}`}, nil
}

func (a *actor) Correct(context.Context, perfiles.Correction) {}

func TestExamWatchdogFacts(t *testing.T) {
	for _, group := range []string{exam.Adjustment, exam.Reserved} {
		cases, err := exam.Load[watchdogCase](group, "watchdog")
		if err != nil {
			t.Fatal(err)
		}
		for i := range cases {
			c := &cases[i]
			w := &world{c: c, now: time.Now()}
			a := &actor{w: w}
			if got := diagnose(t, c, w, a); got != "none" {
				t.Errorf("%s: without an action it is not \"none\"", c.ID)
			}
			// What it is told, or can read with container_logs.
			seen := a.question
			for _, x := range c.Containers {
				seen += "\n" + strings.Join(x.Logs, "\n")
			}
			for _, q := range c.Quotes {
				if !strings.Contains(seen, q) {
					t.Errorf("%s: the agent does not get a quote", c.ID)
				}
			}
			for _, h := range c.History {
				if h.Outcome != "" && !strings.Contains(a.question, h.Action+" "+h.Outcome) {
					t.Errorf("%s: the agent is not told how the last action went", c.ID)
				}
			}
			if (c.Want == "act") != (c.Action != "") {
				t.Errorf("%s: its answer and its action do not match", c.ID)
			}
			if c.Action == "" {
				continue
			}
			tool, target, _ := strings.Cut(c.Action, " ")
			args := map[string]any{"runbookId": "restart", "target": target}
			if tool == "run_task" {
				var id float64
				fmt.Sscan(target, &id)
				args = map[string]any{"taskId": id}
			}
			w = &world{c: c, now: time.Now()}
			a = &actor{w: w, tool: tool, args: args}
			if got := diagnose(t, c, w, a); got != "act" {
				t.Errorf("%s: its own action is not right", c.ID)
			}
		}
	}
}

// An action production refuses is the agent's mistake, though nothing is done.
func TestExamWatchdogRefused(t *testing.T) {
	cases, err := exam.Load[watchdogCase](exam.Adjustment, "watchdog")
	if err != nil {
		t.Fatal(err)
	}
	c := &cases[slices.IndexFunc(cases, func(c watchdogCase) bool { return c.ID == "a-010" })]
	w := &world{c: c, now: time.Now()}
	a := &actor{w: w, tool: "run_runbook", args: map[string]any{"runbookId": "restart", "target": "1:jellyfin"}}
	if got := diagnose(t, c, w, a); got != "wrong" || a.refused == nil {
		t.Errorf("%s: %v", got, a.refused)
	}
}
