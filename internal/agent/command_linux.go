package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/godbus/dbus/v5"
)

var commandEnv = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root", "LANG=C.UTF-8"}

// systemCommand runs it in a systemd unit of its own: the agent is not root, and
// the unit's cgroup holds everything the command starts. Where there is no
// systemd and the agent is root (a container), it runs in a process group.
func systemCommand(ctx context.Context, id, command string, out io.Writer) (int, error) {
	if _, err := os.Stat("/run/systemd/system"); err != nil && os.Geteuid() == 0 {
		return groupCommand(ctx, id, command, out)
	}
	return unitCommand(ctx, id, command, out)
}

func groupCommand(ctx context.Context, _, command string, out io.Writer) (int, error) {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = "/", commandEnv, out, out
	killWhole(cmd)
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	if cmd.Process != nil {
		cmd.Cancel() // what it left in the background, as systemd does
	}
	var exit *exec.ExitError
	if err == nil || errors.As(err, &exit) || errors.Is(err, exec.ErrWaitDelay) {
		return cmd.ProcessState.ExitCode(), nil
	}
	return -1, err
}

func unitCommand(ctx context.Context, id, command string, out io.Writer) (int, error) {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return -1, fmt.Errorf("the command was not run: %w", err)
	}
	defer conn.Close()
	r, w, err := os.Pipe()
	if err != nil {
		return -1, err
	}
	defer r.Close()
	name := "farranest-command-" + id[:12] + ".service"
	fd := dbus.MakeVariant(dbus.UnixFD(w.Fd()))
	props := []unitProp{
		{"Description", dbus.MakeVariant("Farranest: approved command")},
		{"Type", dbus.MakeVariant("oneshot")},
		// The last field keeps systemd from reading $ and % in the text: it
		// must reach the shell as it was approved.
		{"ExecStartEx", dbus.MakeVariant([]execCmdEx{{"/bin/sh", []string{"/bin/sh", "-c", command}, []string{"no-env-expand"}}})},
		{"Environment", dbus.MakeVariant(commandEnv)},
		{"WorkingDirectory", dbus.MakeVariant("/")},
		{"StandardOutputFileDescriptor", fd},
		{"StandardErrorFileDescriptor", fd},
		// The agent stops it first; this is for when the agent is not there.
		{"TimeoutStartUSec", dbus.MakeVariant(uint64((agentproto.CommandTime + 10*time.Second) / time.Microsecond))},
		{"TimeoutStopUSec", dbus.MakeVariant(uint64(10 * time.Second / time.Microsecond))},
	}
	mgr := conn.Object(sd, "/org/freedesktop/systemd1")
	var job dbus.ObjectPath
	err = mgr.CallWithContext(ctx, sd+".Manager.StartTransientUnit", 0, name, "fail", props, []struct {
		Name  string
		Props []unitProp
	}{}).Store(&job)
	w.Close()
	if err != nil {
		return -1, fmt.Errorf("systemd did not run the command (is the polkit rule up to date? see the installation page): %w", err)
	}
	defer mgr.Call(sd+".Manager.ResetFailedUnit", 0, name)
	read := make(chan struct{})
	go func() {
		defer close(read)
		io.Copy(out, r)
	}()
	exit, err := waitCommand(ctx, conn, name)
	select {
	case <-read:
	case <-time.After(2 * time.Second):
	}
	return exit, err
}

type execCmdEx struct {
	Path  string
	Argv  []string
	Flags []string
}

func waitCommand(ctx context.Context, conn *dbus.Conn, name string) (int, error) {
	mgr := conn.Object(sd, "/org/freedesktop/systemd1")
	for {
		select {
		case <-ctx.Done():
			if err := stopTransient(context.WithoutCancel(ctx), sdUnits{conn}, name); err != nil {
				return -1, fmt.Errorf("the command could not be stopped: %w", err)
			}
			return -1, nil
		case <-time.After(300 * time.Millisecond):
		}
		var p dbus.ObjectPath
		if err := mgr.CallWithContext(ctx, sd+".Manager.GetUnit", 0, name).Store(&p); err != nil {
			var de dbus.Error
			if errors.As(err, &de) && strings.HasSuffix(de.Name, "NoSuchUnit") {
				return 0, nil // a unit that ends well is collected at once
			}
			if ctx.Err() != nil {
				continue
			}
			return -1, fmt.Errorf("%s: %w", agentproto.CommandLost, err)
		}
		unit := conn.Object(sd, p)
		v, err := unit.GetProperty(sd + ".Unit.ActiveState")
		if err != nil {
			continue
		}
		switch st, _ := v.Value().(string); st {
		case "failed":
			return exitStatus(unit), nil
		case "inactive":
			return 0, nil
		}
	}
}
