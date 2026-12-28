package agent

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// fakeSystemd answers over a real D-Bus connection as systemd would: units
// by object path, with their properties.
type fakeSystemd struct {
	units []unitStatus
	props map[dbus.ObjectPath]map[string]any
}

func (f *fakeSystemd) reply(m *dbus.Message) []any {
	obj, _ := m.Headers[dbus.FieldPath].Value().(dbus.ObjectPath)
	member, _ := m.Headers[dbus.FieldMember].Value().(string)
	switch member {
	case "ListUnits":
		return []any{f.units}
	case "ListUnitFilesByPatterns":
		return []any{[]struct{ Path, State string }{}}
	case "LoadUnit":
		p := unitPath(m.Body[0].(string))
		if f.props[p] != nil {
			return []any{p}
		}
	case "Get":
		if v, ok := f.props[obj][m.Body[0].(string)+"."+m.Body[1].(string)]; ok {
			return []any{dbus.MakeVariant(v)}
		}
	}
	return nil
}

func (f *fakeSystemd) serve(c net.Conn) error {
	in := bufio.NewReader(c)
	if _, err := in.ReadByte(); err != nil { // the null byte that opens the handshake
		return err
	}
	for _, answer := range []string{"REJECTED ANONYMOUS\r\n", "OK 0123456789abcdef0123456789abcdef\r\n", ""} {
		if _, err := in.ReadString('\n'); err != nil {
			return err
		}
		if _, err := c.Write([]byte(answer)); err != nil {
			return err
		}
	}
	for {
		m, err := dbus.DecodeMessage(in)
		if err != nil {
			return err
		}
		r := &dbus.Message{Type: dbus.TypeMethodReply, Headers: map[dbus.HeaderField]dbus.Variant{
			dbus.FieldReplySerial: dbus.MakeVariant(m.Serial())}}
		if r.Body = f.reply(m); r.Body == nil {
			r.Type = dbus.TypeError
			r.Headers[dbus.FieldErrorName] = dbus.MakeVariant("org.freedesktop.DBus.Error.Failed")
		} else {
			r.Headers[dbus.FieldSignature] = dbus.MakeVariant(dbus.SignatureOf(r.Body...))
		}
		if err := r.EncodeTo(c, binary.LittleEndian); err != nil {
			return err
		}
	}
}

func unitPath(name string) dbus.ObjectPath {
	return dbus.ObjectPath("/org/freedesktop/systemd1/unit/" + strings.NewReplacer(".", "_2e", "-", "_2d").Replace(name))
}

func (f *fakeSystemd) bus(t *testing.T) *jobsBus {
	t.Helper()
	client, server := net.Pipe()
	served := make(chan error, 1)
	go func() { served <- f.serve(server) }()
	c, err := dbus.NewConn(client)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.Close()
		server.Close()
		if err := <-served; err != nil && !errors.Is(err, net.ErrClosed) && !strings.Contains(err.Error(), "EOF") && !strings.Contains(err.Error(), "closed pipe") {
			t.Errorf("fake systemd: %v", err)
		}
	})
	if err := c.Auth([]dbus.Auth{dbus.AuthAnonymous()}); err != nil {
		t.Fatal(err)
	}
	return &jobsBus{conn: c}
}

func TestTimersAreReported(t *testing.T) {
	type calendar struct {
		Base, Spec string
		Next       uint64
	}
	next := time.Date(2030, 1, 2, 3, 0, 0, 0, time.UTC)
	timer := func(service string) map[string]any {
		return map[string]any{
			sd + ".Timer.Unit":                   service,
			sd + ".Unit.FragmentPath":            "/etc/systemd/system/" + strings.TrimSuffix(service, ".service") + ".timer",
			sd + ".Timer.NextElapseUSecRealtime": uint64(next.UnixMicro()),
			sd + ".Timer.TimersCalendar":         []calendar{{"OnCalendar", "*-*-* 03:00:00", uint64(next.UnixMicro())}},
		}
	}
	f := &fakeSystemd{
		props: map[dbus.ObjectPath]map[string]any{
			unitPath("photos-backup.timer"):   timer("photos-backup.service"),
			unitPath("photos-backup.service"): {sd + ".Unit.Description": "Copy the photos", sd + ".Unit.ActiveState": "inactive", sd + ".Service.Type": "oneshot"},
			// LoadUnit fails for this one's service.
			unitPath("orphan.timer"): timer("orphan.service"),
			unitPath("off.timer"):    timer("photos-backup.service"),
		},
	}
	for name, active := range map[string]string{"photos-backup.timer": "active", "orphan.timer": "active", "off.timer": "inactive"} {
		f.units = append(f.units, unitStatus{Name: name, Load: "loaded", Active: active, Path: unitPath(name), JobPath: "/"})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	got, err := f.bus(t).timers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := timerInfo{Timer: "photos-backup.timer", Service: "photos-backup.service", Description: "Copy the photos", ActiveState: "inactive", Oneshot: true,
		Fragment: "/etc/systemd/system/photos-backup.timer", Schedule: "*-*-* 03:00:00", Next: next.UnixMilli()}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("timers:\n got %+v\nwant only %+v", got, want)
	}
}
