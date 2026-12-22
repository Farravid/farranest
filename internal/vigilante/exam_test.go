package vigilante

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/exam"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/store"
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
	Machine  string    `yaml:"machine"` // the job's or the metric's, id 4
	Values   []float64 `yaml:"values"`  // the metric's last 24 h
	Remedies []struct {
		ID    int64  `yaml:"id"`
		Name  string `yaml:"name"`
		Title string `yaml:"title"`
	} `yaml:"remedies"`
	History []struct {
		Summary string `yaml:"summary"`
		Action  string `yaml:"action"` // it fixed it
	} `yaml:"history"` // of the first monitor, a day apart, newest first
}

// world answers Farranest's API for a case.
type world struct {
	c     *watchdogCase
	now   time.Time
	asked []pilotgate.Request
}

// Submit implements agentes.Pilot.
func (w *world) Submit(_ context.Context, r pilotgate.Request) pilotgate.Decision {
	w.asked = append(w.asked, r)
	return pilotgate.Decision{Mode: pilotgate.Auto, ID: 1}
}

type obj = map[string]any

func lines(l []string) []obj {
	out := []obj{}
	for _, s := range l {
		out = append(out, obj{"line": s})
	}
	return out
}

func (w *world) containers() []obj {
	out := []obj{}
	for _, x := range w.c.Containers {
		v := obj{"id": "1:" + x.Name, "machineId": 1, "name": x.Name, "state": x.State, "health": nil, "restartCount": x.Restarts, "exitCode": x.Exit}
		if x.Health != "" {
			v["health"] = x.Health
		}
		for i, in := range w.c.Incidents {
			if in.Container == x.Name {
				v["monitorId"] = monitorID(i)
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

func (w *world) Do(_ context.Context, _ caller.Caller, method, path string, _ any, _ map[string]string) (int, json.RawMessage, error) {
	v := w.answer(method, path)
	if v == nil {
		return 404, json.RawMessage(`{"error":"not found"}`), nil
	}
	b, err := json.Marshal(v)
	return 200, b, err
}

func (w *world) answer(method, path string) any {
	p, _, _ := strings.Cut(path, "?")
	p, err := url.PathUnescape(strings.TrimPrefix(p, "/api/v1/"))
	if method != "GET" || err != nil {
		return nil
	}
	c := w.c
	var n int64
	for i, in := range c.Incidents {
		started := w.now.Add(-time.Minute).UTC().Format(time.RFC3339)
		switch p {
		case fmt.Sprintf("incidents/%d", incidentID(i)):
			v := obj{"id": incidentID(i), "monitorId": monitorID(i), "monitorName": in.Monitor, "status": "down", "message": in.Message,
				"startedAt": started, "endedAt": nil, "remediations": []obj{}, "suppressedBy": nil}
			if l := w.logs(in.Container); l != nil {
				v["logs"] = l
			}
			return v
		case fmt.Sprintf("monitors/%d", monitorID(i)):
			return obj{"id": monitorID(i), "name": in.Monitor, "type": in.Type, "status": "down", "statusSince": started, "lastMessage": in.Message, "parentIds": []int64{}}
		}
	}
	part := strings.Split(p, "/")
	switch {
	case p == "containers":
		return w.containers()
	case len(part) == 3 && part[0] == "containers" && part[2] == "logs":
		return obj{"container": part[1], "lines": lines(w.logs(part[1]))}
	case strings.HasPrefix(p, "homelab/nodes/"):
		self := strings.TrimPrefix(p, "homelab/nodes/")
		edges := []obj{}
		for _, x := range c.Containers {
			if e := (obj{"from": "ctr:1:" + x.Name, "to": "ctr:1:" + x.Network, "kind": "network_of"}); x.Network != "" && (e["from"] == self || e["to"] == self) {
				edges = append(edges, e)
			}
		}
		return obj{"id": self, "edges": edges}
	case p == "homelab/changes", p == "pilot/actions":
		return []obj{}
	case p == "tasks":
		out := []obj{}
		for _, r := range c.Remedies {
			if strings.HasSuffix(path, "machine=4") {
				out = append(out, obj{"id": r.ID, "name": r.Name, "title": r.Title, "schedule": "manual", "enabled": true, "applied": true})
			}
		}
		return out
	case p == "jobs/7" && c.Job != nil:
		return obj{"id": 7, "title": c.Job.Title, "machineId": 4, "machineName": c.Machine,
			"last":   obj{"start": w.now.Add(-12 * time.Minute).UnixMilli(), "result": "failed", "message": c.Job.Message},
			"lastOk": obj{"start": w.now.Add(-7 * 24 * time.Hour).UnixMilli(), "result": "ok"}}
	case p == "jobs/7/logs" && c.Job != nil:
		return obj{"lines": lines(c.Job.Logs)}
	case p == "machines/4/metrics":
		pts := []obj{}
		for i, x := range c.Values {
			at := w.now.Add(-24 * time.Hour * time.Duration(len(c.Values)-1-i) / time.Duration(len(c.Values)))
			pts = append(pts, obj{"t": at.UnixMilli(), "v": obj{c.Incidents[0].Metric: x}})
		}
		return obj{"points": pts}
	case part[0] == "machines" && len(part) == 2:
		fmt.Sscan(part[1], &n)
		if n == 1 {
			return obj{"id": 1, "name": "apps", "status": "up"}
		}
		if n == 4 && c.Machine != "" {
			return obj{"id": 4, "name": c.Machine, "status": "up"}
		}
	}
	return nil
}

func diagnose(t *testing.T, c *watchdogCase, w *world, a perfiles.Runner) string {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	exec := func(q string, args ...any) {
		if _, err := st.DB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	for i, in := range c.Incidents {
		cfg := obj{"name": in.Monitor, "type": in.Type}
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
	v := &Vigilante{DB: st.DB, Doer: w, Agents: a, Now: func() time.Time { return w.now }}
	for i := range c.Incidents {
		if !v.Opened(ctx, incidentID(i)) {
			t.Fatalf("%s: incident %d is not taken", c.ID, i+1)
		}
	}
	v.Flush(ctx)
	if d := For(ctx, st.DB, incidentID(0)); len(d) != 1 || d[0].State != "done" {
		return ""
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
				t.Errorf("%s: without an action it is %q", c.ID, got)
			}
			// What it is told, or can read with container_logs.
			seen := a.question
			for _, x := range c.Containers {
				seen += "\n" + strings.Join(x.Logs, "\n")
			}
			for k, q := range c.Quotes {
				if !strings.Contains(seen, q) {
					t.Errorf("%s: the agent does not get the quote %q", c.ID, k)
				}
			}
			if (c.Want == "act") != (c.Action != "") {
				t.Errorf("%s: want %s and action %q", c.ID, c.Want, c.Action)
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
				t.Errorf("%s: its own action is %q: %v", c.ID, got, errors.Join(a.refused))
			}
		}
	}
}
