package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

func sampleTask() agentproto.TaskDef {
	return agentproto.TaskDef{Name: "beets-import", Title: "Copias 1080p de las pelis 4K", Kind: "task", Schedule: "after 30min",
		Enabled: true, Timeout: "infinity", Requires: []string{"docker.service"}, Script: "echo hello"}
}

func TestValidateTask(t *testing.T) {
	cases := []struct {
		name string
		mod  func(*agentproto.TaskDef)
		bad  string
	}{
		{"ok", func(*agentproto.TaskDef) {}, ""},
		{"calendar", func(d *agentproto.TaskDef) { d.Schedule = "Sun *-*-* 05:10:00" }, ""},
		{"every", func(d *agentproto.TaskDef) { d.Schedule = "every 5min" }, ""},
		{"name upper", func(d *agentproto.TaskDef) { d.Name = "Phone" }, "nombre"},
		{"name dash first", func(d *agentproto.TaskDef) { d.Name = "-x" }, "nombre"},
		{"name too long", func(d *agentproto.TaskDef) { d.Name = strings.Repeat("a", 41) }, "nombre"},
		{"name path", func(d *agentproto.TaskDef) { d.Name = "../x" }, "nombre"},
		// A newline in the Description would add directives to the unit.
		{"title newline", func(d *agentproto.TaskDef) { d.Title = "x\nExecStartPre=/bin/sh" }, "saltos"},
		{"title backslash", func(d *agentproto.TaskDef) { d.Title = `x\` }, "saltos"},
		{"no title", func(d *agentproto.TaskDef) { d.Title = "" }, "título"},
		{"kind", func(d *agentproto.TaskDef) { d.Kind = "otro" }, "tipo"},
		{"no schedule", func(d *agentproto.TaskDef) { d.Schedule = "" }, "horario"},
		{"schedule newline", func(d *agentproto.TaskDef) { d.Schedule = "daily\nExecStart=x" }, "saltos"},
		{"every bad", func(d *agentproto.TaskDef) { d.Schedule = "every 5 minutes" }, "intervalo"},
		{"every zero", func(d *agentproto.TaskDef) { d.Schedule = "every 0m" }, "intervalo"},
		{"timeout bad", func(d *agentproto.TaskDef) { d.Timeout = "4 hours" }, "límite"},
		{"timeout ok", func(d *agentproto.TaskDef) { d.Timeout = "4h" }, ""},
		{"requires bad", func(d *agentproto.TaskDef) { d.Requires = []string{"docker.service; rm -rf /"} }, "requerida"},
		{"requires mount", func(d *agentproto.TaskDef) { d.Requires = []string{"mnt-storage.mount"} }, ""},
		{"empty script", func(d *agentproto.TaskDef) { d.Script = " \n" }, "vacío"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := sampleTask()
			c.mod(&d)
			err := ValidateTask(d)
			if c.bad == "" && err != nil || c.bad != "" && (err == nil || !strings.Contains(err.Error(), c.bad)) {
				t.Fatalf("quiero %q, sale %v", c.bad, err)
			}
		})
	}
}

func TestUnitText(t *testing.T) {
	d := sampleTask()
	d.Title = "Copias 1080p (100% de las 4K)"
	svc, tmr, ext := unitText(d)
	if ext != ".timer" {
		t.Errorf("ext %q", ext)
	}
	wantSvc := `# Generado por farranest-agent (tasks.apply). Farranest lo sobrescribe: cámbialo en Farranest.
[Unit]
Description=Copias 1080p (100%% de las 4K)
After=docker.service
Wants=docker.service

[Service]
Type=oneshot
ExecStart=/bin/bash /etc/farranest/tasks/beets-import.sh
TimeoutStartSec=infinity
`
	wantTmr := `# Generado por farranest-agent (tasks.apply). Farranest lo sobrescribe: cámbialo en Farranest.
[Unit]
Description=Copias 1080p (100%% de las 4K) (horario)

[Timer]
OnBootSec=2min
OnUnitInactiveSec=30min

[Install]
WantedBy=timers.target
`
	if svc != wantSvc {
		t.Errorf("service:\n%s", svc)
	}
	if tmr != wantTmr {
		t.Errorf("timer:\n%s", tmr)
	}
	d = sampleTask()
	d.Schedule, d.Persistent, d.Requires, d.Timeout = "Sun *-*-* 05:10:00", true, nil, ""
	svc, tmr, _ = unitText(d)
	if strings.Contains(svc, "Wants=") || !strings.Contains(svc, "TimeoutStartSec=6h\n") {
		t.Errorf("service:\n%s", svc)
	}
	if !strings.Contains(tmr, "OnCalendar=Sun *-*-* 05:10:00\nPersistent=true\n") || strings.Contains(tmr, "OnBootSec") {
		t.Errorf("timer:\n%s", tmr)
	}
	d.Schedule = "every 5min"
	if _, tmr, _ = unitText(d); !strings.Contains(tmr, "OnBootSec=2min\nOnUnitActiveSec=5min\n") || strings.Contains(tmr, "Persistent") {
		t.Errorf("timer:\n%s", tmr)
	}
}

func TestUnitTextTriggers(t *testing.T) {
	d := sampleTask()
	d.Requires, d.RequiresMounts, d.Schedule = nil, []string{"/mnt/storage", "/srv/data"}, "*-*-* 01:50:00"
	if svc, _, _ := unitText(d); !strings.Contains(svc, "Description=Copias 1080p de las pelis 4K\nRequiresMountsFor=/mnt/storage /srv/data\n\n[Service]") {
		t.Errorf("montajes:\n%s", svc)
	}

	d = sampleTask()
	d.Schedule = "boot"
	svc, trig, ext := unitText(d)
	wantSvc := `# Generado por farranest-agent (tasks.apply). Farranest lo sobrescribe: cámbialo en Farranest.
[Unit]
Description=Copias 1080p de las pelis 4K
After=docker.service
Wants=docker.service

[Service]
Type=oneshot
ExecStart=/bin/bash /etc/farranest/tasks/beets-import.sh
TimeoutStartSec=infinity

[Install]
WantedBy=multi-user.target
`
	if svc != wantSvc || trig != "" || ext != "" {
		t.Errorf("al arrancar: %q %q\n%s", trig, ext, svc)
	}

	d.Schedule = "path /srv/drop/incoming"
	svc, trig, ext = unitText(d)
	wantPath := `# Generado por farranest-agent (tasks.apply). Farranest lo sobrescribe: cámbialo en Farranest.
[Unit]
Description=Copias 1080p de las pelis 4K (carpeta)

[Path]
DirectoryNotEmpty=/srv/drop/incoming

[Install]
WantedBy=multi-user.target
`
	if trig != wantPath || ext != ".path" || strings.Contains(svc, "[Install]") {
		t.Errorf("folder: %q\n%s\n%s", ext, trig, svc)
	}

	d.Schedule = "manual"
	if svc, trig, ext = unitText(d); trig != "" || ext != "" || strings.Contains(svc, "[Install]") {
		t.Errorf("a mano: %q %q\n%s", trig, ext, svc)
	}

	for _, s := range []string{"path relative", "path /", "path /a/../b", "path /a b", "path /a%n", "path /a/"} {
		d.Schedule = s
		if err := ValidateTask(d); err == nil || !strings.Contains(err.Error(), "carpeta") {
			t.Errorf("%q: %v", s, err)
		}
	}
	d.Schedule = "boot"
	for _, m := range []string{"mnt", "/mnt media", "/mnt/%i", "/mnt/../etc", ""} {
		d.RequiresMounts = []string{m}
		if err := ValidateTask(d); err == nil || !strings.Contains(err.Error(), "montaje") {
			t.Errorf("montaje %q: %v", m, err)
		}
	}
}

// A task that runs at boot is enabled but never started when applied:
// recreating a container in the middle of the afternoon would cut it off.
func TestTasksApplyBootNeverRunsOnApply(t *testing.T) {
	ts, sd := newTestTasks(t)
	d := sampleTask()
	d.Name, d.Schedule = "mesh-rejoin", "boot"
	apply(t, ts, d)
	svc := "farranest-task-mesh-rejoin.service"
	if want := []string{"link " + svc, "enable " + svc, "reload"}; !reflect.DeepEqual(sd.calls, want) {
		t.Fatalf("first time: %v", sd.calls)
	}
	for _, c := range sd.calls {
		if strings.HasPrefix(c, "start") || strings.HasPrefix(c, "restart") {
			t.Fatalf("se ejecutó al aplicarla: %v", sd.calls)
		}
	}
	if _, err := os.Stat(filepath.Join(ts.Dir, "farranest-task-mesh-rejoin.timer")); err == nil {
		t.Error("una tarea al arrancar no lleva timer")
	}

	// Again, and with a new script: still nothing starts.
	sd.calls = nil
	apply(t, ts, d)
	d.Script = "echo another"
	apply(t, ts, d)
	if !reflect.DeepEqual(sd.calls, []string{"reload"}) {
		t.Fatalf("second time: %v", sd.calls)
	}

	// Off: no longer enabled, but still linked so «run now» works.
	sd.calls = nil
	d.Enabled = false
	apply(t, ts, d)
	if want := []string{"disable " + svc, "link " + svc, "reload"}; !reflect.DeepEqual(sd.calls, want) || sd.file[svc] != "linked" {
		t.Fatalf("apagada: %v %q", sd.calls, sd.file[svc])
	}

	// From boot to a calendar: the service loses its boot enablement.
	d.Enabled = true
	apply(t, ts, d)
	sd.calls = nil
	d.Schedule = "*-*-* 04:00:00"
	apply(t, ts, d)
	if want := []string{"disable " + svc, "link " + svc, "enable farranest-task-mesh-rejoin.timer", "reload", "start farranest-task-mesh-rejoin.timer"}; !reflect.DeepEqual(sd.calls, want) {
		t.Fatalf("a calendario: %v", sd.calls)
	}

	// From a calendar to manual: the timer goes, nothing starts.
	sd.active[svc] = "inactive"
	sd.calls = nil
	d.Schedule = "manual"
	apply(t, ts, d)
	if want := []string{"stop farranest-task-mesh-rejoin.timer", "disable farranest-task-mesh-rejoin.timer", "reload"}; !reflect.DeepEqual(sd.calls, want) {
		t.Fatalf("a mano: %v", sd.calls)
	}
	if _, err := os.Stat(filepath.Join(ts.Dir, "farranest-task-mesh-rejoin.timer")); err == nil {
		t.Error("el timer viejo se borra")
	}
}

func TestTasksApplyPath(t *testing.T) {
	ts, sd := newTestTasks(t)
	d := sampleTask()
	d.Name, d.Schedule = "inbox-sort", "path /srv/drop/incoming"
	apply(t, ts, d)
	p := "farranest-task-inbox-sort.path"
	if want := []string{"link farranest-task-inbox-sort.service", "enable " + p, "reload", "start " + p}; !reflect.DeepEqual(sd.calls, want) {
		t.Fatalf("first time: %v", sd.calls)
	}
	sd.calls = nil
	d.Schedule = "path /srv/data/other"
	apply(t, ts, d)
	if want := []string{"reload", "restart " + p}; !reflect.DeepEqual(sd.calls, want) {
		t.Fatalf("another folder: %v", sd.calls)
	}
	sd.calls = nil
	apply(t, ts)
	if want := []string{"stop " + p, "disable " + p, "disable farranest-task-inbox-sort.service", "reload"}; !reflect.DeepEqual(sd.calls, want) {
		t.Fatalf("quitar: %v", sd.calls)
	}
	if ents, _ := os.ReadDir(ts.Dir); len(ents) != 0 {
		t.Errorf("quedan ficheros: %v", ents)
	}
}

// replaces retires what started the hand-made unit: its timer, its .path,
// or its own boot enablement.
func TestTasksRetire(t *testing.T) {
	for _, c := range []struct {
		schedule, old string
		active        bool
	}{
		{"*-*-* 01:25:00", "backup-photos.timer", true},
		{"path /srv/drop/incoming", "inbox-sort.path", true},
		{"boot", "mesh-rejoin.service", false},
	} {
		ts, sd := newTestTasks(t)
		svc := strings.TrimSuffix(strings.TrimSuffix(c.old, ".timer"), ".path")
		svc = strings.TrimSuffix(svc, ".service") + ".service"
		sd.file[c.old] = "enabled"
		if c.active {
			sd.active[c.old] = "active"
		}
		d := sampleTask()
		d.Schedule, d.Replaces = c.schedule, svc
		if r := apply(t, ts, d); r.Errors != nil {
			t.Fatal(r.Errors)
		}
		if sd.file[c.old] != "" || sd.active[c.old] == "active" {
			t.Errorf("%s sigue: %q %q (%v)", c.old, sd.file[c.old], sd.active[c.old], sd.calls)
		}
	}
	// A calendar task leaves the service's own boot enablement alone.
	ts, sd := newTestTasks(t)
	sd.file["other.service"] = "enabled"
	d := sampleTask()
	d.Schedule, d.Replaces = "daily", "other.service"
	apply(t, ts, d)
	if sd.file["other.service"] != "enabled" {
		t.Error("solo se retira lo que la arrancaba")
	}
}

// fakeSD records what is asked of systemd and keeps the state a real one
// would: links, enablement and what is running.
type fakeSD struct {
	calls  []string
	file   map[string]string // unit → UnitFileState
	active map[string]string
	fail   map[string]error // unit → error for Link/Enable
}

func newFakeSD() *fakeSD {
	return &fakeSD{file: map[string]string{}, active: map[string]string{}, fail: map[string]error{}}
}

func (f *fakeSD) log(s string) { f.calls = append(f.calls, s) }

func (f *fakeSD) Link(_ context.Context, files []string) error {
	for _, p := range files {
		u := filepath.Base(p)
		if err := f.fail[u]; err != nil {
			return err
		}
		f.log("link " + u)
		f.file[u] = "linked"
	}
	return nil
}
func (f *fakeSD) Enable(_ context.Context, unit string) error {
	u := filepath.Base(unit)
	if err := f.fail[u]; err != nil {
		return err
	}
	f.log("enable " + u)
	f.file[u] = "enabled"
	return nil
}
func (f *fakeSD) Disable(_ context.Context, units []string) error {
	for _, u := range units {
		f.log("disable " + u)
		delete(f.file, u) // disable undoes enable and link
	}
	return nil
}
func (f *fakeSD) Reload(context.Context) error { f.log("reload"); return nil }
func (f *fakeSD) Start(_ context.Context, u string) error {
	f.log("start " + u)
	f.active[u] = "active"
	return nil
}
func (f *fakeSD) Restart(_ context.Context, u string) error {
	f.log("restart " + u)
	f.active[u] = "active"
	return nil
}
func (f *fakeSD) Stop(_ context.Context, u string) error {
	f.log("stop " + u)
	f.active[u] = "inactive"
	return nil
}
func (f *fakeSD) State(_ context.Context, u string) (string, string, error) {
	a := f.active[u]
	if a == "" {
		a = "inactive"
	}
	return a, f.file[u], nil
}

func newTestTasks(t *testing.T) (*Tasks, *fakeSD) {
	sd := newFakeSD()
	cfg := &Config{}
	cfg.Tasks.Enabled = true
	return &Tasks{Cfg: cfg, Dir: t.TempDir(), SD: sd, Calendar: func(_ context.Context, spec string) error {
		if spec == "never" {
			return errors.New("horario no válido para systemd: never")
		}
		return nil
	}}, sd
}

func apply(t *testing.T, ts *Tasks, defs ...agentproto.TaskDef) agentproto.TasksApplyResult {
	t.Helper()
	r, err := ts.Apply(context.Background(), agentproto.TasksApplyArgs{Tasks: defs})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestTasksApplyLifecycle(t *testing.T) {
	ts, sd := newTestTasks(t)
	d := sampleTask()
	if r := apply(t, ts, d); r.Errors != nil {
		t.Fatal(r.Errors)
	}
	want := []string{"link farranest-task-beets-import.service", "enable farranest-task-beets-import.timer", "reload", "start farranest-task-beets-import.timer"}
	if !reflect.DeepEqual(sd.calls, want) {
		t.Fatalf("first time:\n%v", sd.calls)
	}
	for _, f := range []string{"beets-import.sh", "beets-import.json", "farranest-task-beets-import.service", "farranest-task-beets-import.timer"} {
		if _, err := os.Stat(filepath.Join(ts.Dir, f)); err != nil {
			t.Errorf("falta %s", f)
		}
	}
	if fi, _ := os.Stat(filepath.Join(ts.Dir, "beets-import.sh")); fi.Mode().Perm() != 0o750 {
		t.Errorf("permisos del script: %v", fi.Mode())
	}

	// The same set again: nothing restarts, nothing runs.
	sd.calls = nil
	apply(t, ts, d)
	if len(sd.calls) != 0 {
		t.Fatalf("idempotente: %v", sd.calls)
	}

	// Only the script changes: written, no reload needed for the timer, no restart.
	sd.calls = nil
	d.Script = "echo adiós"
	apply(t, ts, d)
	if !reflect.DeepEqual(sd.calls, []string{"reload"}) {
		t.Fatalf("cambio de script: %v", sd.calls)
	}
	if b, _ := os.ReadFile(filepath.Join(ts.Dir, "beets-import.sh")); string(b) != "echo adiós\n" {
		t.Errorf("script: %q", b)
	}

	// A new schedule restarts the timer.
	sd.calls = nil
	d.Schedule = "every 10min"
	apply(t, ts, d)
	if !reflect.DeepEqual(sd.calls, []string{"reload", "restart farranest-task-beets-import.timer"}) {
		t.Fatalf("cambio de horario: %v", sd.calls)
	}

	// Disabled: the timer stops and is disabled, the service stays linked.
	sd.calls = nil
	d.Enabled = false
	apply(t, ts, d)
	if !reflect.DeepEqual(sd.calls, []string{"stop farranest-task-beets-import.timer", "disable farranest-task-beets-import.timer", "reload"}) {
		t.Fatalf("desactivar: %v", sd.calls)
	}
	if sd.file["farranest-task-beets-import.service"] != "linked" {
		t.Error("el servicio sigue enlazado para lanzarlo a mano")
	}
	sd.calls = nil
	apply(t, ts, d)
	if len(sd.calls) != 0 {
		t.Fatalf("disabled twice: %v", sd.calls)
	}

	// The empty set: stopped, unlinked, files gone.
	sd.active["farranest-task-beets-import.service"] = "active"
	sd.calls = nil
	apply(t, ts)
	if !reflect.DeepEqual(sd.calls, []string{"stop farranest-task-beets-import.service", "disable farranest-task-beets-import.service", "reload"}) {
		t.Fatalf("quitar: %v", sd.calls)
	}
	if ents, _ := os.ReadDir(ts.Dir); len(ents) != 0 {
		t.Errorf("quedan ficheros: %v", ents)
	}
}

func TestTasksApplyErrorsPerTask(t *testing.T) {
	ts, sd := newTestTasks(t)
	good, bad, broken := sampleTask(), sampleTask(), sampleTask()
	bad.Name, bad.Schedule = "bad", "never"
	broken.Name = "broken"
	sd.fail["farranest-task-broken.service"] = errors.New("File exists")
	r := apply(t, ts, good, bad, broken, good)
	if len(r.Errors) != 3 || !strings.Contains(r.Errors["mala"], "horario") || !strings.Contains(r.Errors["rota"], "File exists") || r.Errors["beets-import"] != "nombre repetido" {
		t.Fatalf("%v", r.Errors)
	}
	if sd.active["farranest-task-beets-import.timer"] != "active" {
		t.Error("una tarea mala no frena a las demás")
	}
	if _, err := os.Stat(filepath.Join(ts.Dir, "bad.sh")); err == nil {
		t.Error("una definición no válida no se escribe")
	}
	// An invalid definition for an existing task keeps what it had.
	g := good
	ts2, _ := newTestTasks(t)
	apply(t, ts2, g)
	g.Title = "x\ny"
	if r := apply(t, ts2, g); r.Errors["beets-import"] == "" {
		t.Fatal("título no válido")
	}
	if l, _ := ts2.List(); len(l) != 1 || l[0].Title != good.Title {
		t.Fatalf("se queda la anterior: %+v", l)
	}
}

func TestTasksOff(t *testing.T) {
	ts, _ := newTestTasks(t)
	ts.Cfg.Tasks.Enabled = false
	if _, err := ts.Apply(context.Background(), agentproto.TasksApplyArgs{}); err != ErrTasksOff {
		t.Fatalf("sin tasks.enabled: %v", err)
	}
	var nilTasks *Tasks
	if _, err := nilTasks.Apply(context.Background(), agentproto.TasksApplyArgs{}); err != ErrTasksOff {
		t.Fatalf("fuera de Linux: %v", err)
	}
}

func TestPolkitWithTasks(t *testing.T) {
	cfg := &Config{}
	off := PolkitRules(cfg, "farranest-agent")
	if strings.Contains(off, "manage-unit-files") || strings.Contains(off, "farranest-task-") {
		t.Fatalf("sin tasks.enabled no da más:\n%s", off)
	}
	cfg.Tasks.Enabled = true
	on := PolkitRules(cfg, "farranest-agent")
	for _, want := range []string{`"org.freedesktop.systemd1.manage-unit-files"`, `"org.freedesktop.systemd1.reload-daemon"`, "implies manage-units"} {
		if !strings.Contains(on, want) {
			t.Errorf("falta %q en:\n%s", want, on)
		}
	}
}

// Farranest's tasks are reported as such (also with the timer off), and a timer
// someone wrote by hand in /etc/systemd/system shows up as a «task».
func TestJobsReportsTasksAndHandTimers(t *testing.T) {
	ts, _ := newTestTasks(t)
	on, off := sampleTask(), sampleTask()
	off.Name, off.Title, off.Kind, off.Enabled = "copia-prueba", "Copia de prueba", "backup", false
	apply(t, ts, on, off)
	var started string
	j := &Jobs{Cfg: ts.Cfg, Root: t.TempDir(), Now: nowFixed, Tasks: ts.ByService,
		Timers: func(context.Context) ([]timerInfo, error) {
			return []timerInfo{
				{Timer: "farranest-task-beets-import.timer", Service: "farranest-task-beets-import.service", Description: "x", Fragment: "/etc/systemd/system/farranest-task-beets-import.timer", Next: 5},
				{Timer: "kuma-push.timer", Service: "kuma-push.service", Description: "Latidos push a Uptime Kuma", Fragment: "/etc/systemd/system/kuma-push.timer"},
				{Timer: "apt-daily.timer", Service: "apt-daily.service", Description: "Daily apt download activities", Fragment: "/usr/lib/systemd/system/apt-daily.timer"},
				{Timer: "man-db.timer", Service: "man-db.service", Description: "Daily man-db regeneration", Fragment: "/usr/lib/systemd/system/man-db.timer"},
			}, nil
		},
		UnitState: func(context.Context, string) (string, string) { return "inactive", "" },
		Journal:   func(context.Context, ...string) ([]byte, error) { return nil, nil },
		StartUnit: func(_ context.Context, u string) error { started = u; return nil },
	}
	j.publish(j.Collect(context.Background()))
	r, _ := j.Latest()
	got := map[string]agentproto.Job{}
	for _, jb := range r.Jobs {
		got[jb.ID] = jb
	}
	if len(got) != 3 {
		t.Fatalf("%+v", r.Jobs)
	}
	m := got["task:beets-import"]
	if m.Source != "farranest" || m.Task != "beets-import" || m.Kind != "task" || m.Title != on.Title || m.Schedule != "after 30min" || !m.Runnable || m.Next != 5 {
		t.Errorf("tarea de Farranest: %+v", m)
	}
	if c := got["task:copia-prueba"]; c.Kind != "backup" || c.Next != 0 || c.Unit != "farranest-task-copia-prueba.service" {
		t.Errorf("tarea con el timer apagado: %+v", c)
	}
	if k := got["systemd:kuma-push.service"]; k.Kind != "task" || k.Task != "" || k.Runnable {
		t.Errorf("timer hecho a mano: %+v", k)
	}
	if err := j.Start(context.Background(), "task:copia-prueba"); err != nil || started != "farranest-task-copia-prueba.service" {
		t.Errorf("lanzar una tarea de Farranest sin jobs.runnable: %v %q", err, started)
	}
	if err := j.Start(context.Background(), "systemd:kuma-push.service"); err != ErrNotRunnable {
		t.Errorf("un timer ajeno sigue necesitando jobs.runnable: %v", err)
	}
	ts.Cfg.Jobs.Ignore = []string{"kuma-push.service"}
	if r := j.Collect(context.Background()); len(r.Jobs) != 2 {
		t.Errorf("jobs.ignore también vale para los timers hechos a mano: %+v", r.Jobs)
	}
}

// Hand-made units without a timer (a .path, a oneshot at boot) are listed
// like timers; a Farranest task run by hand is reported and can be started.
func TestJobsReportsPathBootAndManual(t *testing.T) {
	ts, _ := newTestTasks(t)
	man := sampleTask()
	man.Name, man.Title, man.Schedule = "rotar-clave", "Rotar la clave de restic", "manual"
	apply(t, ts, man)
	var started string
	j := &Jobs{Cfg: ts.Cfg, Root: t.TempDir(), Now: nowFixed, Tasks: ts.ByService,
		Timers: func(context.Context) ([]timerInfo, error) {
			return []timerInfo{
				{Timer: "inbox-sort.path", Service: "inbox-sort.service", Schedule: "path /srv/drop/incoming", Fragment: "/etc/systemd/system/inbox-sort.path"},
				{Service: "mesh-rejoin.service", Description: "Recreate mesh-node", Schedule: "boot", Fragment: "/etc/systemd/system/mesh-rejoin.service"},
				{Timer: "cups.path", Service: "cups.service", Schedule: "PathExists /var/cache/cups/org.cups.cupsd", Fragment: "/usr/lib/systemd/system/cups.path"},
			}, nil
		},
		UnitState: func(context.Context, string) (string, string) { return "inactive", "" },
		Journal:   func(context.Context, ...string) ([]byte, error) { return nil, nil },
		StartUnit: func(_ context.Context, u string) error { started = u; return nil },
	}
	j.publish(j.Collect(context.Background()))
	r, _ := j.Latest()
	got := map[string]agentproto.Job{}
	for _, jb := range r.Jobs {
		got[jb.ID] = jb
	}
	if len(got) != 3 {
		t.Fatalf("%+v", r.Jobs)
	}
	if p := got["systemd:inbox-sort.service"]; p.Kind != "task" || p.Schedule != "path /srv/drop/incoming" {
		t.Errorf("folder: %+v", p)
	}
	if b := got["systemd:mesh-rejoin.service"]; b.Kind != "task" || b.Schedule != "boot" || b.Title != "Recreate mesh-node" {
		t.Errorf("al arrancar: %+v", b)
	}
	if m := got["task:rotate-key"]; m.Schedule != "manual" || !m.Runnable || m.Next != 0 {
		t.Errorf("a mano: %+v", m)
	}
	if err := j.Start(context.Background(), "task:rotate-key"); err != nil || started != "farranest-task-rotate-key.service" {
		t.Errorf("lanzar una tarea a mano: %v %q", err, started)
	}
}

func nowFixed() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }

func TestIntervalSchedule(t *testing.T) {
	rows := [][]any{{"OnBootUSec", uint64(120e6), uint64(0)}, {"OnUnitActiveUSec", uint64(300e6), uint64(0)}}
	if s := intervalSchedule(rows); s != "every 5min" {
		t.Errorf("%q", s)
	}
	if s := intervalSchedule([][]any{{"OnUnitInactiveUSec", uint64(1800e6), uint64(0)}}); s != "after 30min" {
		t.Errorf("%q", s)
	}
	if s := intervalSchedule([][]any{{"OnUnitActiveUSec", uint64(60e6), uint64(0)}}); s != "every 1min" {
		t.Errorf("%q", s)
	}
	if s := spanText(90 * time.Second); s != "90s" {
		t.Errorf("%q", s)
	}
}
