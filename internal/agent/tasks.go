package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/farravid/farranest/internal/agentproto"
)

// Farranest's own tasks (tasks.apply): bash scripts run as root by systemd on a
// schedule. The agent only writes files under TasksDir and asks systemd over
// D-Bus to link, enable, start and stop the units; systemd schedules and runs
// them, so a task keeps running on time even if the agent is down.
//
// With tasks.enabled the agent can make root run any script it writes:
// that is the point of the feature, and why it is off by default and
// needs install.sh --tasks (ARCHITECTURE.md, "Farranest tasks").

// TasksDir holds each task's script, its applied definition and its units.
const TasksDir = "/etc/farranest/tasks"

const taskPrefix = "farranest-task-"

// TaskUnit is the systemd unit of a task without suffix: farranest-task-<name>.
func TaskUnit(name string) string { return taskPrefix + name }

var (
	taskName    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	taskSpan    = regexp.MustCompile(`^[1-9][0-9]{0,5}(s|sec|m|min|h|d|w)$`)
	taskTimeout = regexp.MustCompile(`^(infinity|[1-9][0-9]{0,5}(ms|s|min|m|h|d))$`)
	taskRequire = regexp.MustCompile(`^[A-Za-z0-9@._:\\-]{1,200}\.(service|mount|target|socket|path)$`)
	// No spaces (RequiresMountsFor= is a list) and no «%» (specifiers).
	taskPath = regexp.MustCompile(`^/[A-Za-z0-9._@+:/-]{0,250}$`)
)

// validPath: an absolute, clean path a unit can hold as it is.
func validPath(p string) bool { return taskPath.MatchString(p) && path.Clean(p) == p }

// TaskSystemd is what applying tasks needs from systemd (D-Bus on Linux).
type TaskSystemd interface {
	Link(ctx context.Context, files []string) error
	Enable(ctx context.Context, unit string) error
	// Disable removes the enablement and the link of each unit.
	Disable(ctx context.Context, units []string) error
	Reload(ctx context.Context) error
	Start(ctx context.Context, unit string) error
	Restart(ctx context.Context, unit string) error
	Stop(ctx context.Context, unit string) error
	// State: the unit's ActiveState and UnitFileState ("" when unknown).
	State(ctx context.Context, unit string) (active, file string, err error)
}

// Tasks applies and lists Farranest's tasks.
type Tasks struct {
	Cfg *Config
	Dir string
	SD  TaskSystemd
	// Calendar checks a systemd calendar expression (systemd-analyze).
	Calendar func(ctx context.Context, spec string) error

	mu sync.Mutex
}

// ErrTasksOff: tasks.enabled is not set in agent.yml.
var ErrTasksOff = errors.New("this machine does not accept Farranest tasks (tasks.enabled in agent.yml; enable it with install.sh --tasks)")

// NewTasks returns nil off Linux.
func NewTasks(cfg *Config) *Tasks {
	t := &Tasks{Cfg: cfg, Dir: TasksDir, Calendar: checkCalendar}
	if !tasksPlatform(t) {
		return nil
	}
	return t
}

func checkCalendar(ctx context.Context, spec string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "systemd-analyze", "calendar", "--iterations=1", "--", spec)
	cmd.Env = []string{"LANG=C.UTF-8", "SYSTEMD_COLORS=0", "PATH=/usr/bin:/bin"}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("invalid schedule for systemd: %s", strings.TrimSpace(firstLine(string(out))))
	}
	return nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// ValidateTask checks a definition without asking systemd (calendar
// expressions are checked by Apply).
func ValidateTask(d agentproto.TaskDef) error {
	if !taskName.MatchString(d.Name) {
		return errors.New("invalid name: lowercase letters, digits and hyphens only, up to 40, starting with a letter or digit")
	}
	if d.Title == "" {
		return errors.New("the title is missing")
	}
	if len(d.Title) > 200 {
		return errors.New("title too long (200 at most)")
	}
	for _, r := range d.Title {
		// A newline would add directives to the unit; a backslash at the end
		// would join the next line.
		if unicode.IsControl(r) || r == '\\' {
			return errors.New("the title cannot contain line breaks, control characters or '\\'")
		}
	}
	switch d.Kind {
	case "backup", "update", "task":
	default:
		return errors.New("invalid type: backup, update or task")
	}
	if _, _, err := scheduleParts(d.Schedule); err != nil {
		return err
	}
	if d.Timeout != "" && !taskTimeout.MatchString(d.Timeout) {
		return errors.New("invalid time limit: 'infinity' or a number with ms, s, min, m, h or d")
	}
	for _, u := range d.Requires {
		if !taskRequire.MatchString(u) || strings.HasPrefix(u, "-") {
			return fmt.Errorf("invalid required unit: %q", u)
		}
	}
	for _, p := range d.RequiresMounts {
		if !validPath(p) {
			return fmt.Errorf("invalid required mount: %q (an absolute path, without spaces or '%%')", p)
		}
	}
	if strings.TrimSpace(d.Script) == "" {
		return errors.New("the script is empty")
	}
	if d.Replaces != "" && (!ValidUnit(d.Replaces) || strings.HasPrefix(d.Replaces, "farranest-")) {
		return fmt.Errorf("replaces: %q is not a hand-written .service unit", d.Replaces)
	}
	return nil
}

// Schedules that start the task without a timer.
const (
	schedBoot   = "boot"
	schedManual = "manual"
	schedPath   = "DirectoryNotEmpty"
)

// scheduleParts splits a schedule into its directive and value: «every 5m»
// → OnUnitActiveSec, «after 30m» → OnUnitInactiveSec, «path /dir» →
// DirectoryNotEmpty, «boot» and «manual» → themselves; anything else is an
// OnCalendar expression (checked by systemd).
func scheduleParts(s string) (directive, value string, err error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", "", errors.New("the schedule is missing")
	}
	if strings.ContainsAny(s, "\n\r\\") {
		return "", "", errors.New("the schedule cannot contain line breaks or '\\'")
	}
	if s == schedBoot || s == schedManual {
		return s, "", nil
	}
	if v, ok := strings.CutPrefix(s, "path "); ok {
		v = strings.TrimSpace(v)
		if !validPath(v) || v == "/" {
			return "", "", fmt.Errorf("invalid folder %q: an absolute path, without spaces or '%%' (e.g. 'path /srv/alerts')", v)
		}
		return schedPath, v, nil
	}
	for prefix, dir := range map[string]string{"every ": "OnUnitActiveSec", "after ": "OnUnitInactiveSec"} {
		if v, ok := strings.CutPrefix(s, prefix); ok {
			v = strings.TrimSpace(v)
			if !taskSpan.MatchString(v) {
				return "", "", fmt.Errorf("invalid interval %q: a number with s, min, h, d or w (e.g. '%s5min')", v, prefix)
			}
			return dir, v, nil
		}
	}
	return "OnCalendar", s, nil
}

// unitText returns the service of a valid definition and the unit that
// starts it: its text and suffix (".timer", ".path"), or "" for «boot»,
// where the service itself is enabled, and for «manual».
func unitText(d agentproto.TaskDef) (service, trigger, ext string) {
	title := strings.ReplaceAll(d.Title, "%", "%%") // systemd expands %-specifiers
	timeout := d.Timeout
	if timeout == "" {
		timeout = "6h"
	}
	dir, val, _ := scheduleParts(d.Schedule)
	var b strings.Builder
	b.WriteString("# Generated by farranest-agent (tasks.apply). Farranest overwrites it: change it in Farranest.\n[Unit]\n")
	fmt.Fprintf(&b, "Description=%s\n", title)
	if len(d.Requires) > 0 {
		r := strings.Join(d.Requires, " ")
		// Wants=, not Requires=: with Requires=, restarting docker.service
		// (apt upgrading docker-ce) stops and restarts the task, which can kill
		// an update task in the middle of its own dpkg run.
		fmt.Fprintf(&b, "After=%s\nWants=%s\n", r, r)
	}
	if len(d.RequiresMounts) > 0 {
		fmt.Fprintf(&b, "RequiresMountsFor=%s\n", strings.Join(d.RequiresMounts, " "))
	}
	b.WriteString("\n[Service]\nType=oneshot\n")
	fmt.Fprintf(&b, "ExecStart=/bin/bash %s/%s.sh\n", TasksDir, d.Name)
	fmt.Fprintf(&b, "TimeoutStartSec=%s\n", timeout)
	if dir == schedBoot {
		// Enabling a service never starts it; a timer with OnBootSec= does
		// fire at once when started after boot, so applying would run it.
		b.WriteString("\n[Install]\nWantedBy=multi-user.target\n")
	}
	service = b.String()

	b.Reset()
	b.WriteString("# Generated by farranest-agent (tasks.apply). Farranest overwrites it: change it in Farranest.\n[Unit]\n")
	switch dir {
	case schedBoot, schedManual:
		return service, "", ""
	case schedPath:
		fmt.Fprintf(&b, "Description=%s (folder)\n\n[Path]\n%s=%s\n", title, dir, val)
		b.WriteString("\n[Install]\nWantedBy=multi-user.target\n")
		return service, b.String(), ".path"
	}
	fmt.Fprintf(&b, "Description=%s (schedule)\n\n[Timer]\n", title)
	if dir == "OnCalendar" {
		fmt.Fprintf(&b, "OnCalendar=%s\n", strings.ReplaceAll(val, "%", "%%"))
		if d.Persistent {
			b.WriteString("Persistent=true\n")
		}
	} else {
		fmt.Fprintf(&b, "OnBootSec=2min\n%s=%s\n", dir, val)
	}
	b.WriteString("\n[Install]\nWantedBy=timers.target\n")
	return service, b.String(), ".timer"
}

// Apply makes the machine's Farranest tasks exactly args.Tasks. A task with an
// invalid definition keeps whatever it had; tasks not in the set are
// stopped and removed. Applying the same set twice changes nothing.
func (t *Tasks) Apply(ctx context.Context, args agentproto.TasksApplyArgs) (agentproto.TasksApplyResult, error) {
	res := agentproto.TasksApplyResult{Errors: map[string]string{}}
	if t == nil || !t.Cfg.Tasks.Enabled {
		return res, ErrTasksOff
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := os.MkdirAll(t.Dir, 0o750); err != nil {
		return res, err
	}
	want := map[string]bool{}
	var valid []agentproto.TaskDef
	for _, d := range args.Tasks {
		if want[d.Name] {
			res.Errors[d.Name] = "duplicate name"
			continue
		}
		want[d.Name] = true
		err := ValidateTask(d)
		if dir, val, _ := scheduleParts(d.Schedule); err == nil && dir == "OnCalendar" && t.Calendar != nil {
			err = t.Calendar(ctx, val)
		}
		if err != nil {
			res.Errors[d.Name] = err.Error()
			continue
		}
		valid = append(valid, d)
	}
	// Remove first: a task renamed frees nothing the new one needs, but the
	// order keeps the reload count down.
	gone, err := t.defs()
	if err != nil {
		return res, err
	}
	removed := false
	for name := range gone {
		if want[name] {
			continue
		}
		if err := t.remove(ctx, name); err != nil {
			res.Errors[name] = err.Error()
		}
		removed = true
	}
	if removed {
		if err := t.SD.Reload(ctx); err != nil {
			return res, err
		}
	}
	for _, d := range valid {
		err := t.apply(ctx, d)
		if err == nil && d.Enabled && d.Replaces != "" {
			err = t.retire(ctx, d)
		}
		if err != nil {
			res.Errors[d.Name] = err.Error()
		}
	}
	if len(res.Errors) == 0 {
		res.Errors = nil
	}
	return res, nil
}

func (t *Tasks) path(name, ext string) string {
	if ext == ".service" || ext == ".timer" || ext == ".path" {
		return filepath.Join(t.Dir, TaskUnit(name)+ext)
	}
	return filepath.Join(t.Dir, name+ext)
}

// apply brings one task to the wanted state. The .pending file outlives an
// attempt cut short: its files may be written already without systemd having
// read them, and the next attempt can't tell by comparing them.
func (t *Tasks) apply(ctx context.Context, d agentproto.TaskDef) error {
	pending := t.path(d.Name, ".pending")
	_, err := os.Stat(pending)
	unfinished := err == nil
	if !unfinished {
		if err := os.WriteFile(pending, nil, 0o640); err != nil {
			return err
		}
	}
	if err := t.write(ctx, d, unfinished); err != nil {
		return err
	}
	return os.Remove(pending)
}

// write writes one task and brings what starts it (its timer, its .path, or
// the service's own enablement at boot) to the wanted state. With changed,
// systemd reads it all again even if the files are already right.
func (t *Tasks) write(ctx context.Context, d agentproto.TaskDef, changed bool) error {
	unfinished := changed
	service, trigger, ext := unitText(d)
	boot := strings.TrimSpace(d.Schedule) == schedBoot
	script := d.Script
	if !strings.HasSuffix(script, "\n") {
		script += "\n"
	}
	def, _ := json.MarshalIndent(d, "", "  ")
	svcUnit := TaskUnit(d.Name) + ".service"

	for _, f := range []struct {
		ext  string
		data string
		mode os.FileMode
	}{{".sh", script, 0o750}, {".json", string(def) + "\n", 0o640}, {".service", service, 0o644}} {
		c, err := writeIfChanged(t.path(d.Name, f.ext), []byte(f.data), f.mode)
		if err != nil {
			return err
		}
		changed = changed || c
	}
	// A trigger the schedule no longer uses (a timer that became a folder…).
	for _, old := range []string{".timer", ".path"} {
		if old == ext {
			continue
		}
		if _, err := os.Stat(t.path(d.Name, old)); err != nil {
			continue
		}
		if err := t.drop(ctx, d.Name, old); err != nil {
			return err
		}
		changed = true
	}

	// The service stays linked even with its trigger off, so «run now»
	// works. Disabling it (it ran at boot) unlinks it too: link it again.
	_, svcFile, _ := t.SD.State(ctx, svcUnit)
	if svcFile == "enabled" && !(boot && d.Enabled) {
		if err := t.SD.Disable(ctx, []string{svcUnit}); err != nil {
			return fmt.Errorf("desactivar %s: %w", svcUnit, err)
		}
		svcFile, changed = "", true
	}
	if svcFile != "linked" && svcFile != "linked-runtime" && svcFile != "enabled" {
		if err := t.SD.Link(ctx, []string{t.path(d.Name, ".service")}); err != nil {
			return fmt.Errorf("link %s: %w", svcUnit, err)
		}
		changed = true
	}
	if boot && d.Enabled && svcFile != "enabled" {
		if err := t.SD.Enable(ctx, t.path(d.Name, ".service")); err != nil {
			return fmt.Errorf("activar %s: %w", svcUnit, err)
		}
		changed = true
	}
	if ext == "" {
		// «boot» and «manual»: nothing to start now.
		if changed {
			return t.SD.Reload(ctx)
		}
		return nil
	}

	trigChanged, err := writeIfChanged(t.path(d.Name, ext), []byte(trigger), 0o644)
	if err != nil {
		return err
	}
	trigChanged = trigChanged || unfinished
	changed = changed || trigChanged
	trigUnit := TaskUnit(d.Name) + ext
	active, file, _ := t.SD.State(ctx, trigUnit)
	if !d.Enabled {
		if active == "active" || active == "activating" {
			if err := t.SD.Stop(ctx, trigUnit); err != nil {
				return fmt.Errorf("parar %s: %w", trigUnit, err)
			}
		}
		if file != "" && file != "disabled" {
			if err := t.SD.Disable(ctx, []string{trigUnit}); err != nil {
				return fmt.Errorf("desactivar %s: %w", trigUnit, err)
			}
			changed = true
		}
		if changed {
			return t.SD.Reload(ctx)
		}
		return nil
	}
	if file != "enabled" {
		// Enabling by path links the file too.
		if err := t.SD.Enable(ctx, t.path(d.Name, ext)); err != nil {
			return fmt.Errorf("activar %s: %w", trigUnit, err)
		}
		changed = true
	}
	if changed {
		if err := t.SD.Reload(ctx); err != nil {
			return err
		}
	}
	switch {
	case active != "active":
		return t.SD.Start(ctx, trigUnit)
	case trigChanged:
		// A new schedule or folder takes effect only when the unit restarts.
		return t.SD.Restart(ctx, trigUnit)
	}
	return nil
}

// drop stops, unlinks and deletes one trigger unit of a task.
func (t *Tasks) drop(ctx context.Context, name, ext string) error {
	u := TaskUnit(name) + ext
	active, file, _ := t.SD.State(ctx, u)
	if active == "active" || active == "activating" {
		if err := t.SD.Stop(ctx, u); err != nil {
			return fmt.Errorf("parar %s: %w", u, err)
		}
	}
	if file != "" && file != "disabled" {
		if err := t.SD.Disable(ctx, []string{u}); err != nil {
			return fmt.Errorf("quitar %s: %w", u, err)
		}
	}
	if err := os.Remove(t.path(name, ext)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// retire stops and disables what started the hand-made unit a task
// replaces, so the two never run side by side: its .timer, its .path and,
// for a task that runs at boot, the service's own enablement. Its files stay
// where they are. Turning the task off or deleting it does not bring the old
// unit back: going back is a person's decision (systemctl enable --now …).
func (t *Tasks) retire(ctx context.Context, d agentproto.TaskDef) error {
	base := strings.TrimSuffix(d.Replaces, ".service")
	units := []string{base + ".timer", base + ".path"}
	if strings.TrimSpace(d.Schedule) == schedBoot {
		units = append(units, d.Replaces)
	}
	for _, u := range units {
		active, file, _ := t.SD.State(ctx, u)
		if active == "active" || active == "activating" {
			if err := t.SD.Stop(ctx, u); err != nil {
				return fmt.Errorf("parar %s: %w", u, err)
			}
		}
		if file == "enabled" {
			if err := t.SD.Disable(ctx, []string{u}); err != nil {
				return fmt.Errorf("desactivar %s: %w", u, err)
			}
		}
	}
	return nil
}

// remove stops a task, unlinks its units and deletes its files.
func (t *Tasks) remove(ctx context.Context, name string) error {
	units := []string{TaskUnit(name) + ".timer", TaskUnit(name) + ".path", TaskUnit(name) + ".service"}
	var errs []string
	for _, u := range units {
		if active, _, _ := t.SD.State(ctx, u); active == "active" || active == "activating" {
			if err := t.SD.Stop(ctx, u); err != nil {
				errs = append(errs, "parar "+u+": "+err.Error())
			}
		}
	}
	var linked []string
	for _, u := range units {
		if _, file, _ := t.SD.State(ctx, u); file != "" && file != "disabled" {
			linked = append(linked, u)
		}
	}
	if len(linked) > 0 {
		if err := t.SD.Disable(ctx, linked); err != nil {
			errs = append(errs, "quitar "+strings.Join(linked, ", ")+": "+err.Error())
		}
	}
	if len(errs) > 0 {
		// Keep the files: they are what is still linked.
		return errors.New(strings.Join(errs, "; "))
	}
	for _, ext := range []string{".timer", ".path", ".service", ".sh", ".json", ".pending"} {
		if err := os.Remove(t.path(name, ext)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// defs reads the applied definitions by name.
func (t *Tasks) defs() (map[string]agentproto.TaskDef, error) {
	out := map[string]agentproto.TaskDef{}
	ents, err := os.ReadDir(t.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !taskName.MatchString(name) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(t.Dir, e.Name()))
		if err != nil {
			continue
		}
		var d agentproto.TaskDef
		if json.Unmarshal(b, &d) == nil && d.Name == name {
			out[name] = d
		}
	}
	return out, nil
}

// List returns the applied tasks sorted by name.
func (t *Tasks) List() ([]agentproto.TaskDef, error) {
	if t == nil {
		return nil, nil
	}
	m, err := t.defs()
	if err != nil {
		return nil, err
	}
	out := make([]agentproto.TaskDef, 0, len(m))
	for _, d := range m {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// ByService maps each task's service unit to its definition (for the jobs
// collector).
func (t *Tasks) ByService() map[string]agentproto.TaskDef {
	out := map[string]agentproto.TaskDef{}
	if t == nil {
		return out
	}
	m, _ := t.defs()
	for name, d := range m {
		out[TaskUnit(name)+".service"] = d
	}
	return out
}

// writeIfChanged writes data atomically when it differs from what is there.
func writeIfChanged(p string, data []byte, mode os.FileMode) (bool, error) {
	if old, err := os.ReadFile(p); err == nil && bytes.Equal(old, data) {
		if fi, err := os.Stat(p); err == nil && fi.Mode().Perm() != mode {
			return false, os.Chmod(p, mode)
		}
		return false, nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	return true, os.Rename(tmp.Name(), p)
}
