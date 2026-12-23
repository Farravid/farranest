package agent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/redact"
)

// unitBus is what look reads from systemd (tests replace it).
type unitBus interface {
	Units(ctx context.Context) ([]unitStatus, error)
	// Enabled maps unit files to their state (enabled, static…).
	Enabled(ctx context.Context) (map[string]string, error)
	// Properties are those of a unit and of its type; the unit need not be loaded.
	Properties(ctx context.Context, unit string) (map[string]any, error)
}

type systemBus struct{ s *Systemd }

const sd1 = "org.freedesktop.systemd1"

func (b systemBus) manager(ctx context.Context, method string, out any, args ...any) error {
	c, err := b.s.bus()
	if err != nil {
		return err
	}
	return c.Object(sd1, "/org/freedesktop/systemd1").CallWithContext(ctx, sd1+".Manager."+method, 0, args...).Store(out)
}

func (b systemBus) Units(ctx context.Context) (all []unitStatus, err error) {
	return all, b.manager(ctx, "ListUnits", &all)
}

func (b systemBus) Enabled(ctx context.Context) (map[string]string, error) {
	var files []struct{ Path, State string }
	if err := b.manager(ctx, "ListUnitFiles", &files); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, f := range files {
		out[filepath.Base(f.Path)] = f.State
	}
	return out, nil
}

func (b systemBus) Properties(ctx context.Context, unit string) (map[string]any, error) {
	var path dbus.ObjectPath
	if err := b.manager(ctx, "LoadUnit", &path, unit); err != nil {
		return nil, err
	}
	c, err := b.s.bus()
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	kind := unit[strings.LastIndexByte(unit, '.')+1:]
	for _, iface := range []string{"Unit", strings.ToUpper(kind[:1]) + kind[1:]} {
		var props map[string]dbus.Variant
		if err := c.Object(sd1, path).CallWithContext(ctx, "org.freedesktop.DBus.Properties.GetAll", 0, sd1+"."+iface).Store(&props); err != nil {
			return nil, err
		}
		for k, v := range props {
			out[k] = v.Value()
		}
	}
	return out, nil
}

// systemdError says what to do about systemd not answering.
func systemdError(err error) error {
	name := ""
	var e dbus.Error
	var p *dbus.Error
	if errors.As(err, &e) {
		name = e.Name
	} else if errors.As(err, &p) {
		name = p.Name
	}
	switch name = strings.TrimPrefix(name, "org.freedesktop.DBus.Error."); {
	case name == "ServiceUnknown", name == "NameHasNoOwner", strings.HasPrefix(name, "Spawn."), errors.Is(err, fs.ErrNotExist), errors.Is(err, unix.ECONNREFUSED):
		return errors.New("systemd does not answer: this machine does not use systemd, or the agent cannot reach its D-Bus socket (/run/dbus/system_bus_socket)")
	case name == "AccessDenied", name == "AuthFailed", errors.Is(err, fs.ErrPermission):
		return errors.New("D-Bus does not let the agent read systemd: check the policies in /etc/dbus-1/system.d and that the agent runs from its own systemd unit")
	}
	return fmt.Errorf("systemd: %w", err)
}

func (l *Look) bus() unitBus {
	l.gate.mu.Lock()
	defer l.gate.mu.Unlock()
	if l.sys.bus == nil {
		l.sys.bus = systemBus{&Systemd{}}
	}
	return l.sys.bus
}

var usualTypes = []string{"service", "timer", "socket", "mount", "automount", "path"}

func (l *Look) units(ctx context.Context, q agentproto.LookUnitsArgs) (*agentproto.LookUnits, error) {
	bus := l.bus()
	all, err := bus.Units(ctx)
	if err != nil {
		return nil, systemdError(err)
	}
	enabled, err := bus.Enabled(ctx)
	if err != nil {
		return nil, systemdError(err)
	}
	out := &agentproto.LookUnits{Units: []agentproto.LookUnitRow{}}
	for _, u := range all {
		kind := u.Name[strings.LastIndexByte(u.Name, '.')+1:]
		if q.Type != "" && kind != q.Type || q.Type == "" && !slices.Contains(usualTypes, kind) || q.State != "" && u.Active != q.State {
			continue
		}
		// Named by another unit but not installed: nothing to see unless asked by name.
		if u.Load == "not-found" && u.Active == "inactive" {
			continue
		}
		r := unitRow(u, enabled)
		if kind == "timer" {
			if p, err := bus.Properties(ctx, u.Name); err == nil {
				timerTimes(&r, p)
			}
		}
		out.Units = append(out.Units, r)
	}
	sort.Slice(out.Units, func(i, j int) bool { return out.Units[i].Name < out.Units[j].Name })
	out.Truncated = len(out.Units) > maxLookTotal
	out.Units = out.Units[:min(len(out.Units), maxLookTotal)]
	return out, nil
}

func unitRow(u unitStatus, enabled map[string]string) agentproto.LookUnitRow {
	r := agentproto.LookUnitRow{Name: u.Name, Description: u.Description, Load: u.Load, Active: u.Active, Sub: u.Sub, Enabled: enabled[u.Name]}
	if i := strings.IndexByte(u.Name, '@'); r.Enabled == "" && i > 0 { // foo@bar.service comes from foo@.service
		r.Enabled = enabled[u.Name[:i+1]+u.Name[strings.LastIndexByte(u.Name, '.'):]]
	}
	return r
}

func timerTimes(r *agentproto.LookUnitRow, p map[string]any) {
	ms := func(k string) int64 {
		us, _ := p[k].(uint64)
		if us == 0 || us == ^uint64(0) {
			return 0
		}
		return int64(us / 1000)
	}
	r.Next, r.Last = ms("NextElapseUSecRealtime"), ms("LastTriggerUSec")
	if m := ms("NextElapseUSecMonotonic"); r.Next == 0 && m > 0 {
		var up unix.Timespec
		if unix.ClockGettime(unix.CLOCK_MONOTONIC, &up) == nil {
			r.Next = time.Now().UnixMilli() - up.Nano()/1e6 + m
		}
	}
	r.Triggers, _ = p["Unit"].(string)
}

// Properties worth telling: how it ended, how often, and what limits it.
var unitProperties = []string{"Result", "LoadError", "Type", "User", "Restart", "RestartUSec", "NRestarts", "MainPID", "ExecMainCode", "ExecMainStatus", "ExecMainStartTimestamp",
	"ExecMainExitTimestamp", "ActiveEnterTimestamp", "InactiveEnterTimestamp", "StateChangeTimestamp", "ConditionResult", "AssertResult", "NeedDaemonReload", "StatusText",
	"MemoryCurrent", "MemoryMax", "TasksCurrent", "WorkingDirectory", "What", "Where", "Listen", "Persistent"}

var unitRelations = []string{"Requires", "Requisite", "BindsTo", "Wants", "PartOf", "After", "RequiredBy", "BoundBy", "WantedBy", "Triggers", "TriggeredBy", "ConflictedBy"}

func (l *Look) unit(ctx context.Context, name string) (*agentproto.LookUnit, error) {
	bus := l.bus()
	p, err := bus.Properties(ctx, name)
	if err != nil {
		return nil, systemdError(err)
	}
	str := func(k string) string { s, _ := p[k].(string); return s }
	if str("LoadState") == "not-found" {
		return nil, fmt.Errorf("this machine has no unit called %s", name)
	}
	out := &agentproto.LookUnit{Properties: map[string]string{}, Links: []agentproto.LookUnitLink{}, Files: []agentproto.LookFile{}}
	out.LookUnitRow = agentproto.LookUnitRow{Name: name, Description: str("Description"), Load: str("LoadState"), Active: str("ActiveState"), Sub: str("SubState"), Enabled: str("UnitFileState")}
	if strings.HasSuffix(name, ".timer") {
		timerTimes(&out.LookUnitRow, p)
	}
	for _, k := range unitProperties {
		if v := propText(k, p[k]); v != "" {
			out.Properties[k] = redact.Text(v)
		}
	}
	states := map[string]unitStatus{}
	if all, err := bus.Units(ctx); err == nil {
		for _, u := range all {
			states[u.Name] = u
		}
	}
	for _, rel := range unitRelations {
		list, _ := p[rel].([]string)
		for _, n := range list {
			if len(out.Links) == 300 {
				out.Truncated = true
				break
			}
			out.Links = append(out.Links, agentproto.LookUnitLink{Relation: rel, Name: n, Load: states[n].Load, Active: states[n].Active})
		}
	}
	paths, _ := p["DropInPaths"].([]string)
	if f := str("FragmentPath"); f != "" {
		paths = append([]string{f}, paths...)
	}
	out.Truncated = out.Truncated || len(paths) > 30
	for _, f := range paths[:min(len(paths), 30)] {
		out.Files = append(out.Files, l.unitFile(f))
	}
	return out, nil
}

var unitDirs = []string{"/etc/systemd", "/run/systemd", "/usr/lib/systemd", "/lib/systemd", "/usr/local/lib/systemd"}

// unitFile reads a file systemd says it loaded a unit from. A link is
// followed (systemctl link), but only to something that is a unit too.
func (l *Look) unitFile(p string) agentproto.LookFile {
	out := agentproto.LookFile{Path: p, Kind: "unit"}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		out.Error = "cannot be opened"
		return out
	}
	dirs := l.sys.dirs
	if dirs == nil {
		dirs = unitDirs
	}
	inDirs := slices.ContainsFunc(dirs, func(d string) bool { return under(real, d) })
	if !anyUnit.MatchString(filepath.Base(real)) && !(inDirs && strings.HasSuffix(real, ".conf")) {
		out.Error = "it does not lead to a unit file"
		return out
	}
	if slices.ContainsFunc(l.networkMounts(), func(m string) bool { return under(real, m) }) {
		out.Error = "on a network mount"
		return out
	}
	f, err := readMasked(real, p, "unit")
	if err != nil {
		out.Error = err.Error()
		return out
	}
	return f
}

func propText(name string, v any) string {
	switch x := v.(type) {
	case string:
		return x
	case bool:
		return fmt.Sprint(x)
	case int32, uint32:
		return fmt.Sprint(x)
	case uint64:
		switch {
		case x == ^uint64(0):
			return ""
		case strings.HasSuffix(name, "Timestamp"):
			if x == 0 {
				return ""
			}
			return time.UnixMicro(int64(x)).UTC().Format(time.RFC3339)
		case strings.HasSuffix(name, "USec"):
			return (time.Duration(x) * time.Microsecond).String()
		}
		return fmt.Sprint(x)
	case [][]any: // Listen: a(ss)
		var out []string
		for _, r := range x {
			out = append(out, strings.TrimSpace(fmt.Sprintln(r...)))
		}
		return strings.Join(out, ", ")
	}
	return ""
}
