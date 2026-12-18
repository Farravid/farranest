package fleet

import (
	"context"
	"encoding/json"
	"errors"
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
	return agentproto.TaskDef{Name: name, Title: "Copias 1080p para el móvil", Kind: "task", Schedule: "after 30m", Enabled: true,
		Timeout: "infinity", Requires: []string{"docker.service"}, Script: "#!/bin/bash\necho hola\n"}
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
		{"bad interval", func(d *agentproto.TaskDef) { d.Schedule = "every cinco" }, false},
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
		t.Fatalf("una tarea de siempre vale con cualquier agente: %v", err)
	}
	mounts := okTask("backup-photos")
	mounts.Schedule, mounts.RequiresMounts = "*-*-* 01:50:00", []string{"/mnt/storage"}
	boot := okTask("app-recreate")
	boot.Schedule = "boot"
	for _, d := range []agentproto.TaskDef{mounts, boot} {
		var inv ErrTaskInvalid
		if _, err := f.CreateTask(ctx, id, d, "sam"); !errors.As(err, &inv) || !strings.Contains(inv.Msg, "actualízalo") {
			t.Errorf("%s con un agente antiguo: %v", d.Name, err)
		}
	}
	d := old.TaskDef
	d.Schedule = "manual"
	if _, err := f.UpdateTask(ctx, old.ID, d, true, "sam"); err == nil {
		t.Error("cambiar a «manual» con un agente antiguo")
	}

	f.applyInventoryLocked(f.ms[id], agentproto.Inventory{OS: "linux", Features: []string{agentproto.FeatureTaskTriggers}})
	for _, d := range []agentproto.TaskDef{mounts, boot} {
		if _, err := f.CreateTask(ctx, id, d, "sam"); err != nil {
			t.Errorf("%s con un agente nuevo: %v", d.Name, err)
		}
	}
	if got := p.last(); len(got) != 3 || got[1].RequiresMounts[0] != "/mnt/storage" {
		t.Fatalf("el agente recibe los montajes: %+v", got)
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
	tk, err = f.UpdateTask(ctx, tk.ID, d, true, "key:hermes")
	if err != nil || tk.Version != 2 || tk.Name != "beets-import" || tk.Schedule != "every 10m" || !strings.Contains(tk.Script, "echo hola") {
		t.Fatalf("update keeps name and script: %+v %v", tk, err)
	}
	// Saving the same thing again is not a new version.
	if tk2, _ := f.UpdateTask(ctx, tk.ID, tk.TaskDef, true, "sam"); tk2.Version != 2 {
		t.Fatalf("no-op saved a version: %d", tk2.Version)
	}
	d = tk.TaskDef
	d.Script = "#!/bin/bash\necho adiós\n"
	if tk, err = f.UpdateTask(ctx, tk.ID, d, false, "sam"); err != nil || tk.Version != 3 {
		t.Fatalf("script: %+v %v", tk, err)
	}
	_, vs, _ := f.Task(ctx, tk.ID)
	if len(vs) != 3 || vs[0].Version != 3 {
		t.Fatalf("versions newest first: %+v", vs)
	}
	if v1, err := f.TaskVersionDef(ctx, tk.ID, 1); err != nil || !strings.Contains(v1.Def.Script, "echo hola") {
		t.Fatalf("version 1: %+v %v", v1, err)
	}

	// What the agent refuses stays visible and the version counts as not applied.
	p.refuse = map[string]string{"beets-import": "calendario no válido"}
	d.Title = "Otro título"
	tk, _ = f.UpdateTask(ctx, tk.ID, d, true, "sam")
	if tk.Applied || tk.ApplyError != "calendario no válido" {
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
