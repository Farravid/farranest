package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
)

// tasksPeer accepts every tasks.apply.
type tasksPeer struct{ sets [][]agentproto.TaskDef }

func (p *tasksPeer) Call(ctx context.Context, name string, args any) (json.RawMessage, error) {
	if name == "tasks.apply" {
		p.sets = append(p.sets, args.(agentproto.TasksApplyArgs).Tasks)
		return json.Marshal(agentproto.TasksApplyResult{})
	}
	return nil, errors.New("unknown_command")
}

func (p *tasksPeer) Stream(ctx context.Context, name string, args any, fn func(agentproto.LogLine)) error {
	return nil
}

// With a key, a task is created and changed directly (every save is a
// version); only what can lose data for good waits for a person: deleting it,
// or a plan that can delete backups (planLosesBackups).
func TestTaskByKeyActsAlone(t *testing.T) {
	c, _, local := newFleetServer(t)
	c.setup()
	p := &tasksPeer{}
	c.srv.Fleet.AttachPeer(context.Background(), local, p)
	tok := c.newKey("hermes", []string{"read", "admin"}, false)

	in := map[string]any{"machineId": local, "name": "cert-check", "title": "Estado del SAI a Home Assistant", "kind": "task",
		"schedule": "every 1min", "enabled": true, "script": "#!/bin/bash\nupsc sai\n"}
	st, out := c.bearer(tok, "POST", "/api/v1/tasks", in)
	if st != 201 || out["applied"] != true {
		t.Fatalf("a key creates a task directly: %d %v", st, out)
	}
	id := int64(out["id"].(float64))
	if st, _ := c.bearer(tok, "GET", "/api/v1/jobs?kind=task", nil); st != 200 {
		t.Fatalf("jobs of kind task: %d", st)
	}
	_, list := c.doList("GET", "/api/v1/tasks")
	if len(list) != 1 || list[0]["script"] != "" {
		t.Fatalf("listed without the script: %v", list)
	}

	// Only the schedule: the script stays.
	if st, out := c.bearer(tok, "PUT", fmt.Sprintf("/api/v1/tasks/%d", id), map[string]any{"schedule": "every 2min", "script": "rm -rf /"}); st != 200 || out["schedule"] != "every 2min" {
		t.Fatalf("schedule by key: %d %v", st, out)
	}
	if got := p.sets[len(p.sets)-1]; len(got) != 1 || got[0].Script != "#!/bin/bash\nupsc sai\n" {
		t.Fatalf("the script must not change through PUT /tasks/{id}: %+v", got)
	}
	if st, out := c.bearer(tok, "PUT", fmt.Sprintf("/api/v1/tasks/%d/script", id), map[string]any{"script": "#!/bin/bash\nupsc sai@localhost\n"}); st != 200 || out["version"] != float64(3) {
		t.Fatalf("script by key, direct: %d %v", st, out)
	}
	if resp, got := c.do("GET", fmt.Sprintf("/api/v1/tasks/%d", id), nil, false); resp.StatusCode != 200 || len(got["versions"].([]any)) != 3 {
		t.Fatalf("versions: %d %v", resp.StatusCode, got)
	}

	// A pending change the task already has (sent again and applied directly)
	// closes itself; one that still changes something stays.
	same, _ := json.Marshal(map[string]any{"script": "#!/bin/bash\nupsc sai@localhost\n"})
	other, _ := json.Marshal(map[string]any{"script": "#!/bin/bash\necho other\n"})
	var pend []int64
	for _, body := range [][]byte{same, other} {
		res, err := c.srv.Store.DB.Exec(`INSERT INTO approvals(key_id,key_name,method,path,body,summary,requested_at,expires_at) VALUES(1,'hermes','PUT',?,?,'x',1,9999999999999)`,
			fmt.Sprintf("/api/v1/tasks/%d/script", id), string(body))
		if err != nil {
			t.Fatal(err)
		}
		n, _ := res.LastInsertId()
		pend = append(pend, n)
	}
	_, ap := c.do("GET", fmt.Sprintf("/api/v1/approvals/%d", pend[0]), nil, false)
	if ap["status"] != "expired" || ap["decidedBy"] != "ya aplicada" {
		t.Fatalf("already applied closes: %v", ap)
	}
	_, ap = c.do("GET", fmt.Sprintf("/api/v1/approvals/%d", pend[1]), nil, false)
	if ap["status"] != "pending" {
		t.Fatalf("a real change stays: %v", ap)
	}

	// Deleting waits, with what it deletes in the summary.
	st, out = c.bearer(tok, "DELETE", fmt.Sprintf("/api/v1/tasks/%d", id), nil)
	if st != 202 {
		t.Fatalf("delete by key waits: %d %v", st, out)
	}
	apID := int64(out["approval"].(map[string]any)["id"].(float64))
	_, ap = c.do("GET", fmt.Sprintf("/api/v1/approvals/%d", apID), nil, false)
	if !strings.Contains(fmt.Sprint(ap["summary"]), "Estado del SAI") {
		t.Fatalf("the person sees what: %v", ap)
	}
}

func TestPlanLosesBackups(t *testing.T) {
	plan := func(repo int64, tag string, d, m int) *agentproto.BackupPlan {
		return &agentproto.BackupPlan{Repo: repo, Tag: tag, Keep: agentproto.BackupKeep{Daily: d, Monthly: m}}
	}
	for _, c := range []struct {
		name      string
		cur, want *agentproto.BackupPlan
		loses     bool
	}{
		{"script, no plan", nil, nil, false},
		{"same plan", plan(1, "a", 30, 12), plan(1, "a", 30, 12), false},
		{"keeps more", plan(1, "a", 7, 12), plan(1, "a", 30, 12), false},
		{"keeps everything", plan(1, "a", 30, 12), plan(1, "a", 0, 0), false},
		{"keeps fewer dailies", plan(1, "a", 30, 12), plan(1, "a", 7, 12), true},
		{"drops the monthlies", plan(1, "a", 30, 12), plan(1, "a", 30, 0), true},
		{"first plan on a repository", nil, plan(1, "a", 30, 12), true},
		{"another repository", plan(1, "a", 30, 12), plan(2, "a", 30, 12), true},
		{"another tag", plan(1, "a", 30, 12), plan(1, "b", 30, 12), true},
		{"forget where it kept all", plan(1, "a", 0, 0), plan(1, "a", 30, 12), true},
	} {
		if got := planLosesBackups(c.cur, c.want); got != c.loses {
			t.Errorf("%s: %v, want %v", c.name, got, c.loses)
		}
	}
}

func TestLineDiff(t *testing.T) {
	a := "uno\ndos\ntres\ncuatro\ncinco\nseis\nsiete\nocho\n"
	b := "uno\ndos\ntres\nCUATRO\ncinco\nseis\nsiete\nocho\n"
	d := LineDiff(a, b)
	if !strings.Contains(d, "- cuatro\n+ CUATRO\n") || !strings.Contains(d, "  tres\n") || strings.Contains(d, "  uno\n") || !strings.Contains(d, "  …\n") {
		t.Fatalf("diff:\n%s", d)
	}
	if d := LineDiff("", "new\n"); !strings.HasPrefix(d, "+ new\n") {
		t.Fatalf("new script: %q", d)
	}
}
