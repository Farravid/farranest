package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/godbus/dbus/v5"
)

func TestGroupCommandEndsAllItStarted(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "mark")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	var out capped
	exit, err := groupCommand(ctx, "", fmt.Sprintf("echo in; (sleep 2; touch %s) & sleep 60", mark), &out)
	if s, _ := out.result(); err != nil || exit != -1 || s != "in\n" {
		t.Errorf("%d %v %q", exit, err, s)
	}
	time.Sleep(2500 * time.Millisecond)
	if _, err := os.Stat(mark); err == nil {
		t.Error("what it left in the background went on")
	}
}

type stopUnits struct {
	stopped int
	err     error
}

func (f *stopUnits) Stop(context.Context, string) error    { f.stopped++; return f.err }
func (f *stopUnits) Active(context.Context, string) string { return "" }
func (f *stopUnits) Reset(context.Context, string) error   { return nil }

func TestStopWhileTheCommandStarts(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var u stopUnits
	err := startCommand(ctx, &u, "x.service", func(ctx context.Context) error {
		cancel()
		return ctx.Err()
	})
	if err != nil || u.stopped != 0 {
		t.Errorf("the answer of systemd was not waited for: %v, stopped %d", err, u.stopped)
	}
}

func TestCommandThatMayHaveStartedIsLost(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		lost bool
	}{
		"no answer":         {context.DeadlineExceeded, true},
		"closed connection": {dbus.ErrClosed, true},
		"no reply":          {dbus.Error{Name: "org.freedesktop.DBus.Error.NoReply"}, true},
		"refused":           {dbus.Error{Name: "org.freedesktop.DBus.Error.AccessDenied"}, false},
	} {
		var u stopUnits
		err := startCommand(context.Background(), &u, "x.service", func(context.Context) error { return c.err })
		if err == nil || strings.HasPrefix(err.Error(), agentproto.CommandLost) != c.lost || (u.stopped == 1) != c.lost {
			t.Errorf("%s: %v, stopped %d", name, err, u.stopped)
		}
	}
	if _, err := endCommand(context.Background(), &stopUnits{err: errors.New("no")}, "x.service"); err == nil || !strings.HasPrefix(err.Error(), agentproto.CommandLost) {
		t.Errorf("not stopped: %v", err)
	}
	cmd := exec.Command("/bin/true")
	if _, err := groupExit(context.Background(), cmd, errors.New("no")); err == nil || strings.HasPrefix(err.Error(), agentproto.CommandLost) {
		t.Errorf("never started: %v", err)
	}
	cmd.Run()
	if _, err := groupExit(context.Background(), cmd, errors.New("no")); err == nil || !strings.HasPrefix(err.Error(), agentproto.CommandLost) {
		t.Errorf("started and lost: %v", err)
	}
}

func TestGroupCommandExit(t *testing.T) {
	var out capped
	exit, err := groupCommand(context.Background(), "", `echo "$HOME"; echo err >&2; exit 7`, &out)
	if s, _ := out.result(); err != nil || exit != 7 || s != "/root\nerr\n" {
		t.Errorf("%d %v %q", exit, err, s)
	}
}

// The real path. .github/e2e/commands.sh runs it as the agent's user, through
// polkit, with FARRANEST_TEST_SYSTEMD.
func TestUnitCommand(t *testing.T) {
	if os.Getenv("FARRANEST_TEST_SYSTEMD") == "" {
		t.Skip("needs systemd and to be allowed to start units: set FARRANEST_TEST_SYSTEMD")
	}
	id := func(n int) string { return fmt.Sprintf("%012x%020x", time.Now().UnixNano()&0xffffffffff+int64(n), 0) }
	var out capped
	exit, err := unitCommand(context.Background(), id(1), `x=50%; echo "$x %n $$HOME" | tr -d 0-9; echo err >&2; exit 7`, &out)
	if s, _ := out.result(); err != nil || exit != 7 || !strings.HasSuffix(s, "HOME\nerr\n") || !strings.HasPrefix(s, "% %n ") {
		t.Errorf("%d %v %q", exit, err, s)
	}
	if exit, err := unitCommand(context.Background(), id(2), "true", &out); exit != 0 || err != nil {
		t.Errorf("true: %d %v", exit, err)
	}
	mark := filepath.Join(t.TempDir(), "mark")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if exit, err := unitCommand(ctx, id(3), fmt.Sprintf("(setsid sh -c 'sleep 4; touch %s') & sleep 60", mark), &out); exit != -1 || err != nil {
		t.Errorf("cut: %d %v", exit, err)
	}
	time.Sleep(5 * time.Second)
	if _, err := os.Stat(mark); err == nil {
		t.Error("what it left in the background went on")
	}
}
