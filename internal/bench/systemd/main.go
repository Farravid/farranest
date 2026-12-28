// Command systemd stands in for systemd in the bench's homelab, a container
// without one: it runs as root what farranest-agent, which is not root, asks
// for over the system bus. It has the methods an approved command needs, and
// no permissions of its own: what a real machine allows is for the E2E tests.
package main

import (
	"log"
	"os"
	"os/exec"
	"sync"

	"github.com/godbus/dbus/v5"
)

const (
	sd   = "org.freedesktop.systemd1"
	root = dbus.ObjectPath("/org/freedesktop/systemd1")
	unit = root + "/unit/command"
)

// manager holds the one unit there can be: the agent runs one command at a time.
type manager struct {
	sync.Mutex
	name, state string
	exit        int32
	cmd         *exec.Cmd
}

type prop struct {
	Name  string
	Value dbus.Variant
}

func (m *manager) StartTransientUnit(name, _ string, props []prop, _ []struct {
	Name  string
	Props []prop
}) (dbus.ObjectPath, *dbus.Error) {
	m.Lock()
	defer m.Unlock()
	c := &exec.Cmd{Dir: "/"}
	for _, p := range props {
		switch v := p.Value.Value().(type) {
		case [][]any:
			if p.Name == "ExecStartEx" {
				c.Path, _ = v[0][0].(string)
				c.Args, _ = v[0][1].([]string)
			}
		case []string:
			if p.Name == "Environment" {
				c.Env = v
			}
		case dbus.UnixFD:
			f := os.NewFile(uintptr(v), p.Name)
			defer f.Close()
			if p.Name == "StandardOutputFileDescriptor" {
				c.Stdout = f
			} else {
				c.Stderr = f
			}
		}
	}
	if err := c.Start(); err != nil {
		return "", dbus.MakeFailedError(err)
	}
	m.name, m.state, m.cmd = name, "activating", c
	go func() {
		c.Wait()
		m.Lock()
		defer m.Unlock()
		m.exit, m.state = int32(c.ProcessState.ExitCode()), "failed"
		if m.exit == 0 {
			m.name = ""
		}
	}()
	return root + "/job/1", nil
}

func (m *manager) GetUnit(name string) (dbus.ObjectPath, *dbus.Error) {
	m.Lock()
	defer m.Unlock()
	if m.name != name {
		return "", dbus.NewError(sd+".NoSuchUnit", nil)
	}
	return unit, nil
}

func (m *manager) StopUnit(name, _ string) (dbus.ObjectPath, *dbus.Error) {
	m.Lock()
	defer m.Unlock()
	if m.name == name && m.state != "failed" {
		m.cmd.Process.Kill()
	}
	return root + "/job/2", nil
}

func (m *manager) ResetFailedUnit(name string) *dbus.Error {
	m.Lock()
	defer m.Unlock()
	if m.name == name && m.state == "failed" {
		m.name = ""
	}
	return nil
}

type properties struct{ *manager }

func (p properties) Get(_, name string) (dbus.Variant, *dbus.Error) {
	p.Lock()
	defer p.Unlock()
	switch name {
	case "ActiveState":
		return dbus.MakeVariant(p.state), nil
	case "ExecMainCode":
		return dbus.MakeVariant(int32(1)), nil // it exited
	case "ExecMainStatus":
		return dbus.MakeVariant(p.exit), nil
	}
	return dbus.Variant{}, dbus.NewError("org.freedesktop.DBus.Error.UnknownProperty", nil)
}

func main() {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		log.Fatal(err)
	}
	m := &manager{}
	if err := conn.Export(m, root, sd+".Manager"); err != nil {
		log.Fatal(err)
	}
	if err := conn.Export(properties{m}, unit, "org.freedesktop.DBus.Properties"); err != nil {
		log.Fatal(err)
	}
	if r, err := conn.RequestName(sd, dbus.NameFlagDoNotQueue); err != nil || r != dbus.RequestNameReplyPrimaryOwner {
		log.Fatal("the name is taken: ", err)
	}
	<-conn.Context().Done()
}
