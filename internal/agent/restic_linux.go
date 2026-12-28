package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

func resticPlatform(r *Restic) bool {
	r.Run = runTransient
	return true
}

type unitProp struct {
	Name  string
	Value dbus.Variant
}

type execCmd struct {
	Path          string
	Argv          []string
	IgnoreFailure bool
}

// transientName matches the units runTransient creates: farranest-<kind>-<12 hex>.
// Task units (farranest-task-<name>) are persistent and their failed state must
// stay visible, so they are excluded even if a task name ends in 12 hex.
var transientName = regexp.MustCompile(`^farranest-[a-z0-9-]+-[0-9a-f]{12}\.service$`)

// orphanCopy: the unit of a data copy (snapshot.go), not the ones that delete a
// copy or put it back, which must end.
var orphanCopy = regexp.MustCompile(`^farranest-copy-[0-9a-f]{12}\.service$`)

func isTransient(name string) bool {
	return transientName.MatchString(name) && !strings.HasPrefix(name, taskPrefix)
}

// failureError builds the error for a failed unit from the tail of what it
// printed (stderr first; some tools report on stdout).
func failureError(kind string, stderr, stdout []byte) error {
	t := lastLines(string(stderr), 20)
	if t == "" {
		t = lastLines(string(stdout), 20)
	}
	if t == "" {
		t = "no output"
	}
	return fmt.Errorf("%s failed: %s", kind, t)
}

// exitStatus is how the main process of a failed unit exited, or -1 when it
// didn't: ExecMainStatus of a killed process is the signal number, which
// would read as an exit status.
func exitStatus(unit dbus.BusObject) int {
	const cldExited = 1
	code, err := unit.GetProperty(sd + ".Service.ExecMainCode")
	if err != nil {
		return -1
	}
	status, err := unit.GetProperty(sd + ".Service.ExecMainStatus")
	if err != nil {
		return -1
	}
	c, _ := code.Value().(int32)
	s, ok := status.Value().(int32)
	if !ok || c != cldExited {
		return -1
	}
	return int(s)
}

// sweepTransient resets the failed transient units a previous agent run left
// behind (killed or restarted before it could read and reset them).
func sweepTransient(ctx context.Context, log *slog.Logger) {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return
	}
	defer conn.Close()
	mgr := conn.Object(sd, "/org/freedesktop/systemd1")
	var all []unitStatus
	if err := mgr.CallWithContext(ctx, sd+".Manager.ListUnits", 0).Store(&all); err != nil {
		return
	}
	for _, u := range all {
		if u.Active == "activating" && orphanCopy.MatchString(u.Name) {
			// Nobody waits for this copy any more, and its app starts now.
			if err := stopTransient(ctx, sdUnits{conn}, u.Name); err != nil {
				log.Warn("a copy from a previous run was not stopped", "unit", u.Name, "err", err)
			}
		}
		if u.Active == "failed" && isTransient(u.Name) {
			if err := mgr.CallWithContext(ctx, sd+".Manager.ResetFailedUnit", 0, u.Name).Err; err == nil {
				log.Info("failed transient unit from a previous run, reset", "unit", u.Name)
			}
		}
	}
}

// units is what stopping a transient unit needs of systemd.
type units interface {
	Stop(ctx context.Context, name string) error
	Active(ctx context.Context, name string) string // "" when it is not loaded
	Reset(ctx context.Context, name string) error
}

type sdUnits struct{ conn *dbus.Conn }

func (s sdUnits) mgr() dbus.BusObject { return s.conn.Object(sd, "/org/freedesktop/systemd1") }

func (s sdUnits) Stop(ctx context.Context, name string) error {
	return s.mgr().CallWithContext(ctx, sd+".Manager.StopUnit", 0, name, "replace").Err
}

func (s sdUnits) Reset(ctx context.Context, name string) error {
	return s.mgr().CallWithContext(ctx, sd+".Manager.ResetFailedUnit", 0, name).Err
}

func (s sdUnits) Active(ctx context.Context, name string) string {
	var p dbus.ObjectPath
	if s.mgr().CallWithContext(ctx, sd+".Manager.GetUnit", 0, name).Store(&p) != nil {
		return ""
	}
	v, err := s.conn.Object(sd, p).GetProperty(sd + ".Unit.ActiveState")
	if err != nil {
		return ""
	}
	st, _ := v.Value().(string)
	return st
}

// stopWait: systemd kills a unit that ignores the stop after 90 s.
const stopWait = 100 * time.Second

var stopPoll = 200 * time.Millisecond

// stopTransient stops a oneshot unit and resets it: stopped halfway it ends
// «failed», which the units monitor would report as an outage. The reset only
// works once it has stopped.
func stopTransient(ctx context.Context, s units, name string) error {
	ctx, cancel := context.WithTimeout(ctx, stopWait)
	defer cancel()
	if err := s.Stop(ctx, name); err != nil {
		return err
	}
	for {
		switch s.Active(ctx, name) {
		case "failed":
			return s.Reset(ctx, name)
		case "", "inactive":
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(stopPoll):
		}
	}
}

// runTransient starts r as a one-off root unit (StartTransientUnit: polkit's
// manage-units, which tasks.enabled grants) and waits for it. A unit that
// ends well is collected at once (CollectMode=inactive); one that fails
// stays «failed» so its result can be read, and is reset on every way out.
// CollectMode=inactive-or-failed would also collect the failed unit, but the
// 2 s poll could then miss it and report success: the result would be lost.
func runTransient(ctx context.Context, r resticRun) (bool, error) {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return false, err
	}
	defer conn.Close()
	var rnd [6]byte
	rand.Read(rnd[:])
	kind, what := "restic", "restic "+firstArg(r.Args)
	if r.Kind != "" {
		kind, what = r.Kind, r.Kind
	}
	name := "farranest-" + kind + "-" + hex.EncodeToString(rnd[:]) + ".service"
	argv := unitArgv(r)
	props := []unitProp{
		{"Description", dbus.MakeVariant("Farranest: " + what)},
		{"Type", dbus.MakeVariant("oneshot")},
		{"ExecStart", dbus.MakeVariant([]execCmd{{argv[0], argv, false}})},
		{"Environment", dbus.MakeVariant(r.Env)},
		{"StandardOutputFileToTruncate", dbus.MakeVariant(r.Out)},
		{"StandardErrorFileToTruncate", dbus.MakeVariant(r.Err)},
		{"TimeoutStartUSec", dbus.MakeVariant(uint64(r.Timeout / time.Microsecond))},
	}
	mgr := conn.Object(sd, "/org/freedesktop/systemd1")
	var job dbus.ObjectPath
	if err := mgr.CallWithContext(ctx, sd+".Manager.StartTransientUnit", 0, name, "fail", props, []struct {
		Name  string
		Props []unitProp
	}{}).Store(&job); err != nil {
		return false, fmt.Errorf("could not start %s as root: %w", kind, err)
	}
	// Not tied to ctx: a cancelled context must not leave the unit failed.
	defer mgr.Call(sd+".Manager.ResetFailedUnit", 0, name)
	deadline := time.Now().Add(r.Timeout + time.Minute)
	for {
		select {
		case <-ctx.Done():
			stopTransient(context.WithoutCancel(ctx), sdUnits{conn}, name)
			return false, ctx.Err()
		case <-time.After(2 * time.Second):
		}
		var p dbus.ObjectPath
		if err := mgr.CallWithContext(ctx, sd+".Manager.GetUnit", 0, name).Store(&p); err != nil {
			var de dbus.Error
			if errors.As(err, &de) && strings.HasSuffix(de.Name, "NoSuchUnit") {
				return true, nil // ended well and was collected
			}
			return false, err
		}
		v, err := conn.Object(sd, p).GetProperty(sd + ".Unit.ActiveState")
		if err != nil {
			continue
		}
		switch st, _ := v.Value().(string); st {
		case "failed":
			stderr, _ := os.ReadFile(r.Err)
			stdout, _ := os.ReadFile(r.Out)
			err := &unitError{Err: failureError(kind, stderr, stdout), Exit: exitStatus(conn.Object(sd, p))}
			// Stderr goes to a file, not the journal, so the journal only says
			// «status=1/FAILURE»; log the cause where the agent's logs are read.
			slog.Warn("unidad transitoria fallida", "unit", name, "error", err.Error())
			return false, err
		case "inactive":
			return true, nil
		}
		if time.Now().After(deadline) {
			stopTransient(context.WithoutCancel(ctx), sdUnits{conn}, name)
			return false, fmt.Errorf("%s ran out of time (%s)", kind, r.Timeout)
		}
	}
}

func firstArg(a []string) string {
	for _, s := range a {
		if !strings.HasPrefix(s, "-") && !strings.Contains(s, "=") {
			return s
		}
	}
	return ""
}
