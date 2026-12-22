package agent

import (
	"context"
	"encoding/hex"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

// jobsPlatform wires the Linux readers: systemd over D-Bus and statfs.
func jobsPlatform(j *Jobs) {
	b := &jobsBus{}
	j.Timers = b.timers
	j.StartUnit = b.start
	j.UnitState = b.state
	j.Statfs = func(p string) (uint64, uint64, error) {
		var s unix.Statfs_t
		if err := unix.Statfs(p, &s); err != nil {
			return 0, 0, err
		}
		total := s.Blocks * uint64(s.Bsize)
		return total, total - s.Bfree*uint64(s.Bsize), nil
	}
}

type jobsBus struct {
	mu   sync.Mutex
	conn *dbus.Conn
}

func (b *jobsBus) bus() (*dbus.Conn, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn != nil && b.conn.Connected() {
		return b.conn, nil
	}
	c, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, err
	}
	b.conn = c
	return c, nil
}

const sd = "org.freedesktop.systemd1"

// timers lists what starts a service on its own: the active timers and
// .path units, and the oneshot services written by hand that are enabled
// to run at boot; each with what its service says of itself. An inactive
// timer or .path starts nothing: it is left out.
func (b *jobsBus) timers(ctx context.Context) ([]timerInfo, error) {
	c, err := b.bus()
	if err != nil {
		return nil, err
	}
	var all []unitStatus
	if err := c.Object(sd, "/org/freedesktop/systemd1").CallWithContext(ctx, sd+".Manager.ListUnits", 0).Store(&all); err != nil {
		return nil, err
	}
	var out []timerInfo
	for _, u := range all {
		if strings.HasSuffix(u.Name, ".path") && u.Load == "loaded" && u.Active == "active" {
			if t, ok := b.pathUnit(ctx, c, u); ok {
				out = append(out, t)
			}
			continue
		}
		if !strings.HasSuffix(u.Name, ".timer") || u.Load != "loaded" || u.Active != "active" {
			continue
		}
		to := c.Object(sd, u.Path)
		t := timerInfo{Timer: u.Name}
		if v, err := to.GetProperty(sd + ".Timer.Unit"); err == nil {
			t.Service, _ = v.Value().(string)
		}
		if !strings.HasSuffix(t.Service, ".service") {
			continue
		}
		if v, err := to.GetProperty(sd + ".Unit.FragmentPath"); err == nil {
			t.Fragment, _ = v.Value().(string)
		}
		if v, err := to.GetProperty(sd + ".Timer.NextElapseUSecRealtime"); err == nil {
			if us, ok := v.Value().(uint64); ok && us > 0 && us < 1<<62 {
				t.Next = time.UnixMicro(int64(us)).UnixMilli()
			}
		}
		if v, err := to.GetProperty(sd + ".Timer.TimersCalendar"); err == nil {
			// a(sst): (base, spec, next elapse)
			var specs []string
			if rows, ok := v.Value().([][]any); ok {
				for _, r := range rows {
					if len(r) >= 2 {
						if s, ok := r[1].(string); ok {
							specs = append(specs, s)
						}
					}
				}
			}
			t.Schedule = strings.Join(specs, "; ")
		}
		// Interval timers (OnUnitActiveSec, OnUnitInactiveSec) keep their
		// next run on the monotonic clock and their schedule apart.
		if t.Next == 0 {
			if v, err := to.GetProperty(sd + ".Timer.NextElapseUSecMonotonic"); err == nil {
				if us, ok := v.Value().(uint64); ok && us > 0 && us < 1<<62 {
					t.Next = monotonicToWall(us)
				}
			}
		}
		if t.Schedule == "" {
			if v, err := to.GetProperty(sd + ".Timer.TimersMonotonic"); err == nil {
				if rows, ok := v.Value().([][]any); ok {
					t.Schedule = intervalSchedule(rows)
				}
			}
		}
		if b.service(ctx, c, &t) != nil {
			out = append(out, t)
		}
	}
	return append(out, b.bootServices(ctx, c)...), nil
}

// service loads t.Service and reads its description and state.
func (b *jobsBus) service(ctx context.Context, c *dbus.Conn, t *timerInfo) dbus.BusObject {
	var svc dbus.ObjectPath
	if err := c.Object(sd, "/org/freedesktop/systemd1").CallWithContext(ctx, sd+".Manager.LoadUnit", 0, t.Service).Store(&svc); err != nil {
		return nil
	}
	so := c.Object(sd, svc)
	if v, err := so.GetProperty(sd + ".Unit.Description"); err == nil {
		t.Description, _ = v.Value().(string)
	}
	if v, err := so.GetProperty(sd + ".Unit.ActiveState"); err == nil {
		t.ActiveState, _ = v.Value().(string)
	}
	if v, err := so.GetProperty(sd + ".Unit.InvocationID"); err == nil {
		if id, ok := v.Value().([]byte); ok && len(id) > 0 {
			t.Invocation = hex.EncodeToString(id)
		}
	}
	return so
}

// pathUnit reads an active .path: «path <dir>» when it watches one folder
// with DirectoryNotEmpty= (what Farranest writes), else its conditions as they are.
func (b *jobsBus) pathUnit(ctx context.Context, c *dbus.Conn, u unitStatus) (timerInfo, bool) {
	po := c.Object(sd, u.Path)
	t := timerInfo{Timer: u.Name}
	if v, err := po.GetProperty(sd + ".Path.Unit"); err == nil {
		t.Service, _ = v.Value().(string)
	}
	if !strings.HasSuffix(t.Service, ".service") {
		return t, false
	}
	if v, err := po.GetProperty(sd + ".Unit.FragmentPath"); err == nil {
		t.Fragment, _ = v.Value().(string)
	}
	if v, err := po.GetProperty(sd + ".Path.Paths"); err == nil {
		// a(ss): (condition, path)
		var conds []string
		if rows, ok := v.Value().([][]any); ok {
			for _, r := range rows {
				if len(r) < 2 {
					continue
				}
				k, _ := r[0].(string)
				p, _ := r[1].(string)
				conds = append(conds, k+" "+p)
			}
		}
		t.Schedule = strings.Join(conds, "; ")
		if len(conds) == 1 && strings.HasPrefix(conds[0], "DirectoryNotEmpty ") {
			t.Schedule = "path " + strings.TrimPrefix(conds[0], "DirectoryNotEmpty ")
		}
	}
	return t, b.service(ctx, c, &t) != nil
}

// bootServices: the oneshot services written by hand in /etc/systemd/system
// that multi-user.target starts at boot and no timer or .path starts.
func (b *jobsBus) bootServices(ctx context.Context, c *dbus.Conn) []timerInfo {
	var files []struct{ Path, State string }
	if err := c.Object(sd, "/org/freedesktop/systemd1").CallWithContext(ctx, sd+".Manager.ListUnitFilesByPatterns", 0,
		[]string{"enabled"}, []string{"*.service"}).Store(&files); err != nil {
		return nil
	}
	var out []timerInfo
	for _, f := range files {
		name := path.Base(f.Path)
		if path.Dir(f.Path) != handUnitDir || strings.HasPrefix(name, "farranest-") || strings.Contains(name, "@") {
			continue
		}
		t := timerInfo{Service: name, Fragment: f.Path, Schedule: schedBoot}
		so := b.service(ctx, c, &t)
		if so == nil {
			continue
		}
		var typ string
		var wantedBy, triggeredBy []string
		if v, err := so.GetProperty(sd + ".Service.Type"); err == nil {
			typ, _ = v.Value().(string)
		}
		if v, err := so.GetProperty(sd + ".Unit.WantedBy"); err == nil {
			wantedBy, _ = v.Value().([]string)
		}
		if v, err := so.GetProperty(sd + ".Unit.TriggeredBy"); err == nil {
			triggeredBy, _ = v.Value().([]string)
		}
		if typ == "oneshot" && len(triggeredBy) == 0 && slices.Contains(wantedBy, "multi-user.target") {
			out = append(out, t)
		}
	}
	return out
}

func (b *jobsBus) start(ctx context.Context, unit string) error {
	c, err := b.bus()
	if err != nil {
		return err
	}
	var job dbus.ObjectPath
	return c.Object(sd, "/org/freedesktop/systemd1").CallWithContext(ctx, sd+".Manager.StartUnit", 0, unit, "replace").Store(&job)
}

// state reads a loaded service's ActiveState and InvocationID; a unit
// systemd hasn't loaded is inactive.
func (b *jobsBus) state(ctx context.Context, unit string) (active, invocation string) {
	c, err := b.bus()
	if err != nil {
		return "", ""
	}
	var p dbus.ObjectPath
	if err := c.Object(sd, "/org/freedesktop/systemd1").CallWithContext(ctx, sd+".Manager.GetUnit", 0, unit).Store(&p); err != nil {
		return "inactive", ""
	}
	o := c.Object(sd, p)
	if v, err := o.GetProperty(sd + ".Unit.ActiveState"); err == nil {
		active, _ = v.Value().(string)
	}
	if v, err := o.GetProperty(sd + ".Unit.InvocationID"); err == nil {
		if id, ok := v.Value().([]byte); ok && len(id) > 0 {
			invocation = hex.EncodeToString(id)
		}
	}
	return active, invocation
}

// monotonicToWall turns a CLOCK_MONOTONIC time (µs) into unix ms.
func monotonicToWall(us uint64) int64 {
	var ts unix.Timespec
	if unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts) != nil {
		return 0
	}
	now := uint64(ts.Sec)*1e6 + uint64(ts.Nsec)/1e3
	return time.Now().Add(time.Duration(int64(us)-int64(now)) * time.Microsecond).UnixMilli()
}
