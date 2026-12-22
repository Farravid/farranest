package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/caller"
)

// tasksPeer accepts every tasks.apply.
type tasksPeer struct{ sets [][]agentproto.TaskDef }

func (p *tasksPeer) Call(ctx context.Context, name string, args any) (json.RawMessage, error) {
	if name == "tasks.apply" {
		p.sets = append(p.sets, args.(agentproto.TasksApplyArgs).Tasks)
		return json.Marshal(agentproto.TasksApplyResult{})
	}
	if name == "tasks.inspect" {
		return json.Marshal(agentproto.TaskDef{Name: "nightly", Title: "Nightly", Kind: "backup", Schedule: "*-*-* 05:00:00", Script: "#!/bin/bash\nexport TOKEN=hunter2\n", Replaces: "nightly.service"})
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

	in := map[string]any{"machineId": local, "name": "backup-sync", "title": "Backup sync", "kind": "task",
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
	if ap["status"] != "expired" || ap["decidedBy"] != "Already applied" {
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
	if !strings.Contains(fmt.Sprint(ap["summary"]), "Backup sync") {
		t.Fatalf("the person sees what: %v", ap)
	}
}

func TestPlanLosesBackups(t *testing.T) {
	plan := func(repo int64, tag string, d, m int) *agentproto.BackupPlan {
		return &agentproto.BackupPlan{Repo: repo, Tag: tag, Keep: agentproto.BackupKeep{Daily: d, Monthly: m}}
	}
	copied := func(p *agentproto.BackupPlan, to ...int64) *agentproto.BackupPlan {
		for _, r := range to {
			p.CopyTo = append(p.CopyTo, agentproto.PlanCopy{Repo: r})
		}
		return p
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
		{"a new copy", copied(plan(1, "a", 30, 12), 2), copied(plan(1, "a", 30, 12), 2, 3), true},
		{"a new copy that keeps everything", plan(1, "a", 0, 0), copied(plan(1, "a", 0, 0), 2), false},
		{"the same copies", copied(plan(1, "a", 30, 12), 2, 3), copied(plan(1, "a", 30, 12), 3, 2), false},
		{"one copy less", copied(plan(1, "a", 30, 12), 2, 3), copied(plan(1, "a", 30, 12), 2), false},
	} {
		if got := planLosesBackups(c.cur, c.want); got != c.loses {
			t.Errorf("%s: %v, want %v", c.name, got, c.loses)
		}
	}
}

func TestLineDiff(t *testing.T) {
	a := "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\n"
	b := "one\ntwo\nthree\nFOUR\nfive\nsix\nseven\neight\n"
	d := LineDiff(a, b)
	if !strings.Contains(d, "- four\n+ FOUR\n") || !strings.Contains(d, "  three\n") || strings.Contains(d, "  one\n") || !strings.Contains(d, "  …\n") {
		t.Fatalf("diff:\n%s", d)
	}
	if d := LineDiff("", "new\n"); !strings.HasPrefix(d, "+ new\n") {
		t.Fatalf("new script: %q", d)
	}
}

// A key that shrinks the retention of an existing plan, or moves it to
// another repository or tag, waits for a person: the next forget would delete
// backups for good. The comparison used to see the plan against itself.
func TestKeyShrinksExistingPlanWaits(t *testing.T) {
	c, _, local := newFleetServer(t)
	c.setup()
	ctx := context.Background()
	c.srv.Fleet.AttachPeer(ctx, local, &tasksPeer{})
	var repos []int64
	for _, n := range []string{"a", "b"} {
		res, err := c.srv.Store.DB.ExecContext(ctx, `INSERT INTO backup_repos(machine_id,name,url,password_file,options,lock,created_by,created_at) VALUES(?,?,?,?,?,?,?,?)`,
			local, n, "sftp:u@192.0.2.10:/repo-"+n, "/root/.restic/p", "[]", "", "t", 1)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		repos = append(repos, id)
	}
	plan := func(repo int64, tag string, daily int) *agentproto.BackupPlan {
		return &agentproto.BackupPlan{Repo: repo, Tag: tag, Paths: []string{"/etc"}, Keep: agentproto.BackupKeep{Daily: daily}}
	}
	tk, err := c.srv.Fleet.CreateTask(ctx, local, agentproto.TaskDef{Name: "backup-etc", Title: "Backup etc", Kind: "backup",
		Schedule: "*-*-* 01:25", Enabled: true, Plan: plan(repos[0], "etc", 30)}, "sam")
	if err != nil {
		t.Fatal(err)
	}
	tok := c.newKey("hermes", []string{"read", "admin"}, false)
	path := fmt.Sprintf("/api/v1/tasks/%d/script", tk.ID)
	for name, p := range map[string]*agentproto.BackupPlan{
		"fewer dailies":      plan(repos[0], "etc", 1),
		"another repository": plan(repos[1], "etc", 30),
		"another tag":        plan(repos[0], "other", 30),
	} {
		if st, out := c.bearer(tok, "PUT", path, map[string]any{"plan": p}); st != 202 {
			t.Errorf("%s: %d %v", name, st, out)
		}
	}
	if st, out := c.bearer(tok, "PUT", path, map[string]any{"plan": plan(repos[0], "etc", 60)}); st != 200 {
		t.Fatalf("keeping more is direct: %d %v", st, out)
	}
}

// S42: a key with only restart runs tasks meant to be run by hand (remedies),
// not a scheduled one (a backup that prunes, an upgrade that reboots).
func TestRestartKeyRunsOnlyRemedies(t *testing.T) {
	c, _, local := newFleetServer(t)
	c.setup()
	c.srv.Fleet.AttachPeer(context.Background(), local, &tasksPeer{})
	admin := c.newKey("builder", []string{"read", "admin", "restart"}, false)
	mk := func(name, schedule string) int64 {
		in := map[string]any{"machineId": local, "name": name, "title": name, "kind": "task",
			"schedule": schedule, "enabled": true, "script": "#!/bin/bash\ntrue\n"}
		st, out := c.bearer(admin, "POST", "/api/v1/tasks", in)
		if st != 201 {
			t.Fatalf("create %s: %d %v", name, st, out)
		}
		return int64(out["id"].(float64))
	}
	sched, manual := mk("backup-prune", "*-*-* 04:00:00"), mk("remedy-dpkg", "every 1min")
	// This test agent doesn't announce the newer triggers: set manual in place.
	c.srv.Store.DB.Exec(`UPDATE tasks SET def=json_set(def,'$.schedule','manual') WHERE id=?`, manual)
	tok := c.newKey("hermes", []string{"read", "restart"}, false)
	if st, out := c.bearer(tok, "POST", fmt.Sprintf("/api/v1/tasks/%d/run", sched), map[string]any{}); st != 403 || out["error"] != "forbidden" || out["required"] != "admin" {
		t.Fatalf("restart key ran a scheduled task: %d %v", st, out)
	}
	if st, out := c.bearer(tok, "POST", fmt.Sprintf("/api/v1/tasks/%d/run", manual), map[string]any{}); st == 403 {
		t.Fatalf("restart key refused a manual task: %d %v", st, out)
	}
	if st, out := c.bearer(admin, "POST", fmt.Sprintf("/api/v1/tasks/%d/run", sched), map[string]any{}); st == 403 {
		t.Fatalf("admin key refused: %d %v", st, out)
	}
}

// The script of a hand-made unit carries its Environment= values: a person on
// the web needs it to adopt the task, a key and the AI chat don't get it.
func TestAdoptHidesTheScriptFromKeysAndChat(t *testing.T) {
	c, _, local := newFleetServer(t)
	c.setup()
	ctx := context.Background()
	c.srv.Fleet.AttachPeer(ctx, local, &tasksPeer{})
	c.srv.Fleet.IngestJobs(ctx, local, agentproto.JobsReport{At: 1, Jobs: []agentproto.Job{{ID: "systemd:nightly.timer", Source: "systemd", Unit: "nightly.service", Kind: "backup", Title: "nightly"}}})
	_, jobs := c.doList("GET", "/api/v1/jobs")
	if len(jobs) != 1 {
		t.Fatalf("jobs %v", jobs)
	}
	path := fmt.Sprintf("/api/v1/jobs/%v/adopt", jobs[0]["id"])
	if resp, out := c.do("GET", path, nil, false); resp.StatusCode != 200 || !strings.Contains(fmt.Sprint(out["script"]), "hunter2") || out["scriptHidden"] != nil {
		t.Errorf("a person: %d %v", resp.StatusCode, out)
	}
	st, out := c.bearer(c.newKey("ops", []string{"read", "admin"}, false), "GET", path, nil)
	if st != 200 || strings.Contains(fmt.Sprint(out), "hunter2") || out["scriptHidden"] != true || out["schedule"] != "*-*-* 05:00:00" || out["replaces"] != "nightly.service" {
		t.Errorf("a key: %d %v", st, out)
	}
	st, body, err := c.srv.Do(ctx, caller.Caller{Kind: "user", UserID: 1, Via: "chat"}, "GET", path, nil, nil)
	if err != nil || st != 200 || strings.Contains(string(body), "hunter2") || !strings.Contains(string(body), `"scriptHidden":true`) {
		t.Errorf("the chat: %d %s %v", st, body, err)
	}
}

// Once adopted, the script stays hidden from keys and the chat on every route
// that returns the task, also after a key clears "replaces".
func TestAdoptedTaskHidesItsScript(t *testing.T) {
	c, _, local := newFleetServer(t)
	c.setup()
	ctx := context.Background()
	c.srv.Fleet.AttachPeer(ctx, local, &tasksPeer{})
	def := agentproto.TaskDef{Name: "nightly", Title: "Nightly", Kind: "backup", Schedule: "*-*-* 05:00:00", Enabled: true,
		Script: "#!/bin/bash\nPASS=hunter2\n", Replaces: "nightly.service"}
	tk, err := c.srv.Fleet.CreateTask(ctx, local, def, "sam")
	if err != nil {
		t.Fatal(err)
	}
	def.Name, def.Replaces = "plain", ""
	plain, err := c.srv.Fleet.CreateTask(ctx, local, def, "sam")
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.srv.Store.DB.ExecContext(ctx, `INSERT INTO backup_repos(machine_id,name,url,password_file,options,lock,created_by,created_at) VALUES(?,?,?,?,?,?,?,?)`,
		local, "a", "sftp:u@192.0.2.10:/repo", "/root/.restic/p", "[]", "", "t", 1)
	if err != nil {
		t.Fatal(err)
	}
	repo, _ := res.LastInsertId()

	key, reader := c.newKey("ops", []string{"read", "admin"}, false), c.newKey("viewer", []string{"read"}, false)
	chat := func(method, path string, body any) (int, string) {
		var b []byte
		if body != nil {
			b, _ = json.Marshal(body)
		}
		st, out, err := c.srv.Do(ctx, caller.Caller{Kind: "user", UserID: 1, Via: "chat"}, method, path, b, nil)
		if err != nil {
			t.Fatal(err)
		}
		return st, string(out)
	}
	base := fmt.Sprintf("/api/v1/tasks/%d", tk.ID)
	hidden := func(what string, st int, out string) {
		t.Helper()
		if st != 200 || strings.Contains(out, "hunter2") || !strings.Contains(out, "scriptHidden") {
			t.Errorf("%s: %d %s", what, st, out)
		}
	}
	for _, r := range []struct {
		method, path string
		body         map[string]any
	}{
		{"GET", base, nil},
		{"GET", base + "/versions/1", nil},
		{"PUT", base, map[string]any{"title": "Renamed", "replaces": ""}},
		{"GET", base, nil}, // "replaces" cleared
		{"PUT", base + "/script", map[string]any{"title": "Again"}},
		{"POST", base + "/versions/1/restore", map[string]any{}},
	} {
		var body any
		if r.body != nil {
			body = r.body
		}
		st, out := c.bearer(key, r.method, r.path, body)
		hidden("key "+r.method+" "+r.path, st, fmt.Sprint(out))
		st, s := chat(r.method, r.path, body)
		hidden("chat "+r.method+" "+r.path, st, s)
	}

	// The approval of a change shows a diff against the script.
	st, out := c.bearer(key, "PUT", base+"/script", map[string]any{"plan": agentproto.BackupPlan{Repo: repo, Tag: "etc", Paths: []string{"/etc"}, Keep: agentproto.BackupKeep{Daily: 1}}})
	if st != 202 {
		t.Fatalf("the plan did not wait for a person: %d %v", st, out)
	}
	one := fmt.Sprintf("/api/v1/approvals/%v", out["approval"].(map[string]any)["id"])
	if _, a := c.do("GET", one, nil, false); !strings.Contains(fmt.Sprint(a["detail"]), "hunter2") {
		t.Errorf("a person must see the diff: %v", a)
	}
	// Its result is the saved task: as if it had been approved.
	c.srv.Store.DB.ExecContext(ctx, `UPDATE approvals SET status='approved',result_status=200,result_body='{"script":"hunter2"}'`)
	for _, path := range []string{one, "/api/v1/approvals"} {
		st, s := chat("GET", path, nil)
		if st != 200 || strings.Contains(s, "hunter2") || !strings.Contains(s, "approved") {
			t.Errorf("chat %s: %d %s", path, st, s)
		}
		req, _ := http.NewRequest("GET", c.base+path, nil)
		req.Header.Set("Authorization", "Bearer "+reader)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || strings.Contains(string(b), "hunter2") || !strings.Contains(string(b), "approved") {
			t.Errorf("key %s: %d %s", path, resp.StatusCode, b)
		}
	}

	// A person, and a task that was never adopted, keep the script.
	if _, out := c.do("GET", base, nil, false); !strings.Contains(fmt.Sprint(out), "hunter2") {
		t.Errorf("a person lost the script: %v", out)
	}
	if _, out := c.bearer(key, "GET", fmt.Sprintf("/api/v1/tasks/%d", plain.ID), nil); !strings.Contains(fmt.Sprint(out), "hunter2") {
		t.Errorf("a key lost the script of a task that was not adopted: %v", out)
	}
}
