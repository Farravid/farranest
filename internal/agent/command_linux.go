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
	return groupExit(ctx, cmd, err)
}

func groupExit(ctx context.Context, cmd *exec.Cmd, err error) (int, error) {
	var exit *exec.ExitError
	switch {
	case cmd.Process == nil:
		return -1, fmt.Errorf("the command was not run: %w", err)
	case err == nil || errors.As(err, &exit) || errors.Is(err, exec.ErrWaitDelay):
		return cmd.ProcessState.ExitCode(), nil
	case ctx.Err() != nil:
		return -1, nil
	}
	return -1, fmt.Errorf("%s: %w", agentproto.CommandLost, err)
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
	err = startCommand(ctx, sdUnits{conn}, name, func(ctx context.Context) error {
		var job dbus.ObjectPath
		return mgr.CallWithContext(ctx, sd+".Manager.StartTransientUnit", 0, name, "fail", props, []struct {
			Name  string
			Props []unitProp
		}{}).Store(&job)
	})
	w.Close()
	if err != nil {
		return -1, err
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

// startWait is how long systemd has to answer that it takes the command.
const startWait = 25 * time.Second

// startCommand waits for systemd's answer even if the command is stopped
// meanwhile: without it, nobody knows whether it started. If the answer does
// not come, it stops the unit and says that the end is not known.
func startCommand(ctx context.Context, u units, name string, start func(context.Context) error) error {
	call, cancel := context.WithTimeout(context.WithoutCancel(ctx), startWait)
	defer cancel()
	err := start(call)
	if err == nil {
		return nil
	}
	if refused(err) {
		return fmt.Errorf("systemd did not run the command (is the polkit rule up to date? see the installation page): %w", err)
	}
	stopTransient(context.WithoutCancel(ctx), u, name)
	return fmt.Errorf("%s: %w", agentproto.CommandLost, err)
}

// refused says whether err is systemd's own no. The bus also answers with an
// error when it does not know what became of the call.
func refused(err error) bool {
	var de dbus.Error
	if !errors.As(err, &de) {
		return false
	}
	switch strings.TrimPrefix(de.Name, "org.freedesktop.DBus.Error.") {
	case "NoReply", "Timeout", "TimedOut", "Disconnected":
		return false
	}
	return true
}

// endCommand stops a command that ran out of time or that somebody stopped.
func endCommand(ctx context.Context, u units, name string) (int, error) {
	if err := stopTransient(context.WithoutCancel(ctx), u, name); err != nil {
		return -1, fmt.Errorf("%s: it could not be stopped: %w", agentproto.CommandLost, err)
	}
	return -1, nil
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
			return endCommand(ctx, sdUnits{conn}, name)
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
