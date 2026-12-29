package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// taskPeer is an agent that records what the hub asks of it.
type taskPeer struct {
	mu      sync.Mutex
	applied [][]agentproto.TaskDef
	ran     []string
	refuse  map[string]string // task name → error the agent gives
}

func (p *taskPeer) Call(ctx context.Context, name string, args any) (json.RawMessage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch name {
	case "tasks.apply":
		a := args.(agentproto.TasksApplyArgs)
		p.applied = append(p.applied, a.Tasks)
		return json.Marshal(agentproto.TasksApplyResult{Errors: p.refuse})
	case "jobs.run":
		p.ran = append(p.ran, args.(agentproto.JobArgs).ID)
		return nil, nil
	}
	return nil, errors.New("unknown_command")
}

func (p *taskPeer) Stream(ctx context.Context, name string, args any, fn func(agentproto.LogLine)) error {
	return nil
}

func (p *taskPeer) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.applied)
}

func (p *taskPeer) last() []agentproto.TaskDef {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.applied) == 0 {
		return nil
	}
	return p.applied[len(p.applied)-1]
}

func okTask(name string) agentproto.TaskDef {
	return agentproto.TaskDef{Name: name, Title: "1080p copies for the phone", Kind: "task", Schedule: "after 30m", Enabled: true,
		Timeout: "infinity", Requires: []string{"docker.service"}, Script: "#!/bin/bash\necho hello\n"}
}

func TestValidateTask(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*agentproto.TaskDef)
		ok   bool
	}{
		{"valid", func(d *agentproto.TaskDef) {}, true},
		{"calendar", func(d *agentproto.TaskDef) { d.Schedule = "Sun *-*-* 05:10:00" }, true},
		{"every", func(d *agentproto.TaskDef) { d.Schedule = "every 5m" }, true},
		{"bad interval", func(d *agentproto.TaskDef) { d.Schedule = "every five" }, false},
		{"upper name", func(d *agentproto.TaskDef) { d.Name = "Phone" }, false},
		{"path in name", func(d *agentproto.TaskDef) { d.Name = "../x" }, false},
		// The title is the unit's Description: a newline would inject directives.
		{"newline in title", func(d *agentproto.TaskDef) { d.Title = "x\nExecStartPre=/bin/sh" }, false},
		{"newline in schedule", func(d *agentproto.TaskDef) { d.Schedule = "*-*-* 05:00\nOnBootSec=1" }, false},
		{"bad kind", func(d *agentproto.TaskDef) { d.Kind = "other" }, false},
		{"bad timeout", func(d *agentproto.TaskDef) { d.Timeout = "mucho" }, false},
		{"bad unit", func(d *agentproto.TaskDef) { d.Requires = []string{"docker; rm -rf /"} }, false},
		{"empty script", func(d *agentproto.TaskDef) { d.Script = "  " }, false},
		{"boot", func(d *agentproto.TaskDef) { d.Schedule = "boot" }, true},
		{"manual", func(d *agentproto.TaskDef) { d.Schedule = "manual" }, true},
		{"path", func(d *agentproto.TaskDef) { d.Schedule = "path /srv/drop/incoming" }, true},
		{"path relative", func(d *agentproto.TaskDef) { d.Schedule = "path alertas" }, false},
		{"path root", func(d *agentproto.TaskDef) { d.Schedule = "path /" }, false},
		{"path space", func(d *agentproto.TaskDef) { d.Schedule = "path /a b" }, false},
		{"mounts", func(d *agentproto.TaskDef) { d.RequiresMounts = []string{"/mnt/storage"} }, true},
		{"mount with a space", func(d *agentproto.TaskDef) { d.RequiresMounts = []string{"/mnt/films, old"} }, false},
		{"mount with a comma", func(d *agentproto.TaskDef) { d.RequiresMounts = []string{"/mnt/films,old"} }, true},
		{"mount relative", func(d *agentproto.TaskDef) { d.RequiresMounts = []string{"mnt"} }, false},
		{"mount specifier", func(d *agentproto.TaskDef) { d.RequiresMounts = []string{"/mnt/%i"} }, false},
	} {
		d := okTask("beets-import")
		c.edit(&d)
		if err := ValidateTask(d); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// An agent that doesn't say it knows the new schedules and mounts would
// apply a task without its mounts: Farranest doesn't send it one.
func TestTasksNeedAgentWithTriggers(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "pve", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "t", LastSeen: c.now()})
	p := &taskPeer{}
	f.AttachPeer(ctx, id, p)
	f.mu.Lock()
	f.ms[id].features = nil
	f.mu.Unlock()

	old, err := f.CreateTask(ctx, id, okTask("vieja"), "sam")
	if err != nil {
		t.Fatalf("an old-style task works with any agent: %v", err)
	}
	mounts := okTask("backup-photos")
	mounts.Schedule, mounts.RequiresMounts = "*-*-* 01:50:00", []string{"/mnt/storage"}
	boot := okTask("app-recreate")
	boot.Schedule = "boot"
	for _, d := range []agentproto.TaskDef{mounts, boot} {
		var inv ErrTaskInvalid
		if _, err := f.CreateTask(ctx, id, d, "sam"); !errors.As(err, &inv) || !strings.Contains(inv.Msg, "update it") {
			t.Errorf("%s with an old agent: %v", d.Name, err)
		}
	}
	d := old.TaskDef
	d.Schedule = "manual"
	if _, err := f.UpdateTask(ctx, old.ID, 0, d, true, "sam"); err == nil {
		t.Error("switching to «manual» with an old agent")
	}

	f.applyInventoryLocked(f.ms[id], agentproto.Inventory{OS: "linux", Features: []string{agentproto.FeatureTaskTriggers}})
	for _, d := range []agentproto.TaskDef{mounts, boot} {
		if _, err := f.CreateTask(ctx, id, d, "sam"); err != nil {
			t.Errorf("%s with a new agent: %v", d.Name, err)
		}
	}
	if got := p.last(); len(got) != 3 || got[1].RequiresMounts[0] != "/mnt/storage" {
		t.Fatalf("the agent receives the mounts: %+v", got)
	}
}

func TestTasksVersionsSyncAndRun(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "atlas", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "t", LastSeen: c.now()})
	p := &taskPeer{}
	f.AttachPeer(ctx, id, p)
	// The sync on connect runs on its own; landing late it was taken for a
	// sync caused by a jobs report.
	f.connectSyncs.Wait()

	tk, err := f.CreateTask(ctx, id, okTask("beets-import"), "sam")
	if err != nil || tk.Version != 1 || !tk.Applied || tk.MachineName != "atlas" {
		t.Fatalf("create: %+v %v", tk, err)
	}
	if got := p.last(); len(got) != 1 || got[0].Name != "beets-import" {
		t.Fatalf("the agent gets the whole set: %+v", got)
	}
	if _, err := f.CreateTask(ctx, id, okTask("beets-import"), "sam"); !errors.Is(err, ErrTaskExists) {
		t.Fatalf("same name twice: %v", err)
	}

	// Without the script route, a new script is ignored: only the schedule changes.
	d := okTask("other-name")
	d.Schedule, d.Script = "every 10m", "rm -rf /"
	tk, err = f.UpdateTask(ctx, tk.ID, 0, d, true, "key:hermes")
	if err != nil || tk.Version != 2 || tk.Name != "beets-import" || tk.Schedule != "every 10m" || !strings.Contains(tk.Script, "echo hello") {
		t.Fatalf("update keeps name and script: %+v %v", tk, err)
	}
	// Saving the same thing again is not a new version.
	if tk2, _ := f.UpdateTask(ctx, tk.ID, 0, tk.TaskDef, true, "sam"); tk2.Version != 2 {
		t.Fatalf("no-op saved a version: %d", tk2.Version)
	}
	d = tk.TaskDef
	d.Script = "#!/bin/bash\necho goodbye\n"
	if tk, err = f.UpdateTask(ctx, tk.ID, 0, d, false, "sam"); err != nil || tk.Version != 3 {
		t.Fatalf("script: %+v %v", tk, err)
	}
	_, vs, _ := f.Task(ctx, tk.ID)
	if len(vs) != 3 || vs[0].Version != 3 {
		t.Fatalf("versions newest first: %+v", vs)
	}
	if v1, err := f.TaskVersionDef(ctx, tk.ID, 1); err != nil || !strings.Contains(v1.Def.Script, "echo hello") {
		t.Fatalf("version 1: %+v %v", v1, err)
	}

	// What the agent refuses stays visible and the version counts as not applied.
	p.refuse = map[string]string{"beets-import": "invalid calendar"}
	d.Title = "Another title"
	tk, _ = f.UpdateTask(ctx, tk.ID, 0, d, true, "sam")
	if tk.Applied || tk.ApplyError != "invalid calendar" {
		t.Fatalf("refused: %+v", tk)
	}
	p.refuse = nil

	if err := f.RunTask(ctx, tk.ID, "sam"); err != nil || len(p.ran) != 1 || p.ran[0] != "task:beets-import" {
		t.Fatalf("run: %v %v", p.ran, err)
	}

	// A jobs report with a Farranest task Farranest no longer has makes the hub resend the set.
	n := p.count()
	f.syncTasksIfNeeded(ctx, id, agentproto.JobsReport{Jobs: []agentproto.Job{{ID: "task:beets-import", Task: "beets-import"}, {ID: "task:vieja", Task: "vieja"}}})
	if p.count() != n+1 {
		t.Fatal("an unknown task on the agent should trigger a sync")
	}
	n = p.count()
	f.syncTasksIfNeeded(ctx, id, agentproto.JobsReport{Jobs: []agentproto.Job{{ID: "task:beets-import", Task: "beets-import"}}})
	if p.count() != n {
		t.Fatal("nothing to fix, no sync")
	}

	if err := f.DeleteTask(ctx, tk.ID, "sam"); err != nil {
		t.Fatal(err)
	}
	if got := p.last(); len(got) != 0 {
		t.Fatalf("after deleting, the agent gets an empty set: %+v", got)
	}
	if _, _, err := f.Task(ctx, tk.ID); err == nil {
		t.Fatal("deleted task still there")
	}
}

func TestFrequentJobNeedsFailuresInARow(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var runs []agentproto.JobRun
	for i := 0; i < 30; i++ { // every minute, the last one failed
		s := now.Add(-time.Duration(30-i) * time.Minute)
		runs = append(runs, agentproto.JobRun{ID: string(rune('a' + i)), Start: s.UnixMilli(), End: s.UnixMilli() + 1000, Result: "ok"})
	}
	runs[29].Result = "failed"
	j := agentproto.Job{Runs: runs}
	if o := JobObservation(j, now, time.Time{}); o.Kind != "" {
		t.Fatalf("one failure of a job that runs every minute: %s %s", o.Outcome, o.Message)
	}
	runs[27].Result, runs[28].Result = "failed", "failed"
	if o := JobObservation(agentproto.Job{Runs: runs}, now, time.Time{}); o.Kind != "job_failed" {
		t.Fatalf("three in a row: %s %s", o.Outcome, o.Message)
	}
}

// S46: two saves at once must not leave a version in the history that differs
// from what was saved under its number; the one that lost the race is told.
func TestConcurrentTaskSavesKeepEveryVersion(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "atlas", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "t", LastSeen: c.now()})
	tk, err := f.CreateTask(ctx, id, okTask("beets-import"), "sam")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	gate := make(chan struct{})
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := tk.TaskDef
			d.Script = fmt.Sprintf("#!/bin/bash\necho %d\n", i)
			<-gate
			_, errs[i] = f.UpdateTask(ctx, tk.ID, 0, d, false, "sam")
		}()
	}
	close(gate)
	wg.Wait()
	cur, vs, _ := f.Task(ctx, tk.ID)
	history := map[string]int{}
	for _, v := range vs {
		d, err := f.TaskVersionDef(ctx, tk.ID, v.Version)
		if err != nil {
			t.Fatal(err)
		}
		history[d.Def.Script]++
	}
	ok := 0
	for i, err := range errs {
		switch {
		case err == nil:
			ok++
			if s := fmt.Sprintf("#!/bin/bash\necho %d\n", i); history[s] != 1 {
				t.Errorf("save %d was accepted and is %d times in the history", i, history[s])
			}
		case !errors.Is(err, ErrTaskChanged):
			t.Errorf("save %d: %v", i, err)
		}
	}
	if ok == 0 || len(vs) != 1+ok || vs[0].Version != cur.Version {
		t.Fatalf("%d saves, %d versions, current %d", ok, len(vs), cur.Version)
	}
	if v, _ := f.TaskVersionDef(ctx, tk.ID, cur.Version); v.Def.Script != cur.Script {
		t.Fatalf("the agent runs %q, the history says %q", cur.Script, v.Def.Script)
	}
}

// slowPeer is an agent whose first tasks.apply answers late; what it keeps is
// the set of the call that ends last.
type slowPeer struct {
	during func() // runs inside every tasks.apply, before it answers
	mu     sync.Mutex
	calls  int
	hold   chan struct{}
	agent  []agentproto.TaskDef
	failed error // every tasks.apply fails with this
}

func (p *slowPeer) Call(ctx context.Context, name string, args any) (json.RawMessage, error) {
	if name != "tasks.apply" {
		return nil, errors.New("unknown_command")
	}
	p.mu.Lock()
	p.calls++
	first, failed := p.calls == 1, p.failed
	p.mu.Unlock()
	if failed != nil {
		return nil, failed
	}
	if first && p.hold != nil {
		<-p.hold
	}
	if p.during != nil {
		p.during()
	}
	p.mu.Lock()
	p.agent = args.(agentproto.TasksApplyArgs).Tasks
	p.mu.Unlock()
	return json.Marshal(agentproto.TasksApplyResult{})
}

func (p *slowPeer) Stream(context.Context, string, any, func(agentproto.LogLine)) error { return nil }

// S47: a sync that answers late must not leave the agent with an old script
// while the panel says the new one is applied.
func TestSyncTasksLastWins(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "atlas", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "t", LastSeen: c.now()})
	tk, err := f.CreateTask(ctx, id, okTask("beets-import"), "sam")
	if err != nil {
		t.Fatal(err)
	}
	p := &slowPeer{hold: make(chan struct{})}
	f.AttachPeer(ctx, id, p)
	for { // the sync on connect is the slow one: wait until it reached the agent
		p.mu.Lock()
		n := p.calls
		p.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	d := tk.TaskDef
	d.Script = "#!/bin/bash\necho new\n"
	time.AfterFunc(50*time.Millisecond, func() { close(p.hold) })
	tk, err = f.UpdateTask(ctx, tk.ID, 0, d, false, "sam")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // the slow call ends, if it is still out
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.agent) != 1 || p.agent[0].Script != d.Script {
		t.Fatalf("the agent kept %+v; the panel says applied=%v", p.agent, tk.Applied)
	}
}

// S47: a sync that never reached the agent is not a refusal: the task stays
// pending, so the next jobs report sends it again.
func TestSyncTransportErrorIsNotARefusal(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "atlas", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "t", LastSeen: c.now()})
	tk, err := f.CreateTask(ctx, id, okTask("beets-import"), "sam")
	if err != nil {
		t.Fatal(err)
	}
	p := &slowPeer{failed: context.DeadlineExceeded}
	f.AttachPeer(ctx, id, p)
	f.connectSyncs.Wait()
	if tk, _, _ = f.Task(ctx, tk.ID); tk.ApplyError != "" || tk.Applied {
		t.Fatalf("timeout taken as a refusal: %+v", tk)
	}
	p.mu.Lock()
	p.failed = &RemoteError{Msg: "Farranest tasks only exist on Linux"}
	p.mu.Unlock()
	f.SyncTasks(ctx, id)
	if tk, _, _ = f.Task(ctx, tk.ID); tk.ApplyError == "" {
		t.Fatalf("the agent's refusal is lost: %+v", tk)
	}
}

// S51: deleting a task keeps its history in the audit log, and «Undo» brings
// it back with every version, on the agent too.
func TestDeletedTaskCanBeUndone(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "atlas", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "t", LastSeen: c.now()})
	p := &taskPeer{}
	f.AttachPeer(ctx, id, p)
	f.connectSyncs.Wait()
	tk, _ := f.CreateTask(ctx, id, okTask("beets-import"), "sam")
	d := tk.TaskDef
	d.Script = "#!/bin/bash\necho v2\n"
	if _, err := f.UpdateTask(ctx, tk.ID, 0, d, false, "sam"); err != nil {
		t.Fatal(err)
	}
	if err := f.DeleteTask(ctx, tk.ID, "sam"); err != nil {
		t.Fatal(err)
	}
	var entry int64
	f.DB.QueryRow(`SELECT id FROM audit WHERE action='task.delete' ORDER BY id DESC LIMIT 1`).Scan(&entry)
	if err := f.Audit.Undo(ctx, entry, "sam"); err != nil {
		t.Fatal(err)
	}
	ts, _ := f.Tasks(ctx, id)
	if len(ts) != 1 || ts[0].Name != "beets-import" || ts[0].Version != 2 || ts[0].Script != d.Script {
		t.Fatalf("restored: %+v", ts)
	}
	if _, vs, _ := f.Task(ctx, ts[0].ID); len(vs) != 2 {
		t.Fatalf("history: %+v", vs)
	}
	if got := p.last(); len(got) != 1 || got[0].Script != d.Script {
		t.Fatalf("the agent gets it back: %+v", got)
	}
}

// S47: a new version starts without the old one's refusal; kept, a transport
// failure of its sync would leave it marked refused and never sent again.
func TestNewVersionClearsTheOldRefusal(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "atlas", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "t", LastSeen: c.now()})
	p := &slowPeer{failed: &RemoteError{Msg: "invalid calendar"}}
	f.AttachPeer(ctx, id, p)
	f.connectSyncs.Wait()
	tk, err := f.CreateTask(ctx, id, okTask("beets-import"), "sam")
	if err != nil || tk.ApplyError == "" {
		t.Fatalf("refused: %+v %v", tk, err)
	}
	p.mu.Lock()
	p.failed = context.DeadlineExceeded
	p.mu.Unlock()
	d := tk.TaskDef
	d.Schedule = "every 10m"
	if tk, err = f.UpdateTask(ctx, tk.ID, 0, d, false, "sam"); err != nil || tk.ApplyError != "" {
		t.Fatalf("the new version shows the old refusal: %+v %v", tk, err)
	}
	p.mu.Lock()
	n := p.calls
	p.failed = nil
	p.mu.Unlock()
	f.syncTasksIfNeeded(ctx, id, agentproto.JobsReport{})
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.calls != n+1 || len(p.agent) != 1 || p.agent[0].Schedule != "every 10m" {
		t.Fatalf("the pending version was not sent again: %d calls, agent %+v", p.calls-n, p.agent)
	}
}

// A save built over an older read of the task is refused (taskSave merges the
// body over what it read).
func TestSaveOverAStaleReadIsRefused(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "atlas", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "t", LastSeen: c.now()})
	tk, _ := f.CreateTask(ctx, id, okTask("beets-import"), "sam")
	d := tk.TaskDef
	d.Schedule = "every 10m"
	if _, err := f.UpdateTask(ctx, tk.ID, tk.Version, d, true, "sam"); err != nil {
		t.Fatal(err)
	}
	d.Schedule = "every 20m"
	if _, err := f.UpdateTask(ctx, tk.ID, tk.Version, d, true, "kim"); !errors.Is(err, ErrTaskChanged) {
		t.Fatalf("stale save: %v", err)
	}
}

// Saving a task while it is deleted says it is gone, not that it changed.
func TestSaveOfADeletedTaskIsNotFound(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "atlas", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "t", LastSeen: c.now()})
	for i := range 100 {
		tk, err := f.CreateTask(ctx, id, okTask(fmt.Sprintf("t%d", i)), "sam")
		if err != nil {
			t.Fatal(err)
		}
		d := tk.TaskDef
		d.Schedule = "every 10m"
		var wg sync.WaitGroup
		var saveErr error
		wg.Add(2)
		go func() { defer wg.Done(); _, saveErr = f.UpdateTask(ctx, tk.ID, 0, d, true, "sam") }()
		go func() { defer wg.Done(); f.DeleteTask(ctx, tk.ID, "kim") }()
		wg.Wait()
		if errors.Is(saveErr, ErrTaskChanged) {
			t.Fatalf("round %d: a deleted task gave %v", i, saveErr)
		}
	}
}

// The agent's answer is recorded even when the request that caused the sync
// is cancelled meanwhile.
func TestSyncRecordsTheAnswerAfterTheCallerLeft(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "atlas", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "t", LastSeen: c.now()})
	tk, _ := f.CreateTask(ctx, id, okTask("beets-import"), "sam")
	req, cancel := context.WithCancel(ctx)
	p := &slowPeer{}
	f.AttachPeer(ctx, id, p)
	f.connectSyncs.Wait()
	f.DB.Exec(`UPDATE tasks SET applied_version=0 WHERE id=?`, tk.ID)
	p.during = cancel
	f.SyncTasks(req, id)
	if tk, _, _ = f.Task(ctx, tk.ID); !tk.Applied {
		t.Fatalf("the agent applied it, the hub didn't record it: %+v", tk)
	}
}
