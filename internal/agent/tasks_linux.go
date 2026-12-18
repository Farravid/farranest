package agent

import (
	"context"
	"sync"

	"github.com/godbus/dbus/v5"
)

// tasksPlatform wires systemd over D-Bus. The calls need polkitd and the
// rule install.sh --tasks writes (farranest-agent polkit): manage-unit-files,
// which implies manage-units, and reload-daemon.
func tasksPlatform(t *Tasks) bool {
	t.SD = &tasksBus{}
	return true
}

type tasksBus struct {
	mu   sync.Mutex
	conn *dbus.Conn
}

func (b *tasksBus) mgr() (dbus.BusObject, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn == nil || !b.conn.Connected() {
		c, err := dbus.ConnectSystemBus()
		if err != nil {
			return nil, err
		}
		b.conn = c
	}
	return b.conn.Object(sd, "/org/freedesktop/systemd1"), nil
}

func (b *tasksBus) call(ctx context.Context, method string, out []any, args ...any) error {
	m, err := b.mgr()
	if err != nil {
		return err
	}
	c := m.CallWithContext(ctx, sd+".Manager."+method, 0, args...)
	if c.Err != nil || len(out) == 0 {
		return c.Err
	}
	return c.Store(out...)
}

type unitChange struct{ Type, File, Dest string }

func (b *tasksBus) Link(ctx context.Context, files []string) error {
	var ch []unitChange
	return b.call(ctx, "LinkUnitFiles", []any{&ch}, files, false, false)
}

func (b *tasksBus) Enable(ctx context.Context, unit string) error {
	var info bool
	var ch []unitChange
	return b.call(ctx, "EnableUnitFiles", []any{&info, &ch}, []string{unit}, false, false)
}

func (b *tasksBus) Disable(ctx context.Context, units []string) error {
	var ch []unitChange
	return b.call(ctx, "DisableUnitFiles", []any{&ch}, units, false)
}

func (b *tasksBus) Reload(ctx context.Context) error { return b.call(ctx, "Reload", nil) }

func (b *tasksBus) job(ctx context.Context, method, unit string) error {
	var job dbus.ObjectPath
	return b.call(ctx, method, []any{&job}, unit, "replace")
}

func (b *tasksBus) Start(ctx context.Context, unit string) error {
	return b.job(ctx, "StartUnit", unit)
}
func (b *tasksBus) Restart(ctx context.Context, unit string) error {
	return b.job(ctx, "RestartUnit", unit)
}
func (b *tasksBus) Stop(ctx context.Context, unit string) error { return b.job(ctx, "StopUnit", unit) }

// State reads ActiveState of the unit if systemd has it loaded, and its
// UnitFileState (GetUnitFileState errors for a file systemd doesn't know).
func (b *tasksBus) State(ctx context.Context, unit string) (active, file string, err error) {
	var st string
	if err := b.call(ctx, "GetUnitFileState", []any{&st}, unit); err == nil {
		file = st
	}
	m, err := b.mgr()
	if err != nil {
		return "", file, err
	}
	var p dbus.ObjectPath
	// GetUnit (not LoadUnit): asking about a unit must not load it.
	if err := m.CallWithContext(ctx, sd+".Manager.GetUnit", 0, unit).Store(&p); err != nil {
		return "inactive", file, nil
	}
	b.mu.Lock()
	o := b.conn.Object(sd, p)
	b.mu.Unlock()
	if v, err := o.GetProperty(sd + ".Unit.ActiveState"); err == nil {
		active, _ = v.Value().(string)
	}
	return active, file, nil
}
