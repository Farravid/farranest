package agent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

type fakeUnits struct {
	mu                    sync.Mutex
	lists, restarts, logs int
	restarted, logged     []string
}

func (f *fakeUnits) List(context.Context) ([]agentproto.Unit, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	return []agentproto.Unit{{Name: "ollama.service", ActiveState: "active"}}, nil
}
func (f *fakeUnits) Restart(_ context.Context, u string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restarts++
	f.restarted = append(f.restarted, u)
	return nil
}
func (f *fakeUnits) Logs(_ context.Context, u string, _ int, _ bool, fn func(agentproto.LogLine)) error {
	f.mu.Lock()
	f.logs++
	f.logged = append(f.logged, u)
	f.mu.Unlock()
	fn(agentproto.LogLine{T: 1, Line: "listening", Stream: "journal"})
	return nil
}

func testAgent(t *testing.T) (*Agent, *fakeUnits) {
	t.Helper()
	cfg := &Config{}
	cfg.Units.Match = []string{"ollama.service", "*-backup.service"}
	cfg.Units.Restartable = []string{"ollama.service"}
	cfg.applyDefaults()
	u := &fakeUnits{}
	return &Agent{Cfg: cfg, Units: u, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, u
}

func call(a *Agent, name string, data any) agentproto.Message {
	m := agentproto.Msg("cmd", data)
	m.ID, m.Name = "7", name
	var got []agentproto.Message
	a.Handle(context.Background(), m, func(r agentproto.Message) { got = append(got, r) })
	if len(got) == 0 {
		return agentproto.Message{}
	}
	return got[len(got)-1]
}

func TestUnknownCommandRefused(t *testing.T) {
	a, u := testAgent(t)
	for _, name := range []string{"shell.exec", "exec", "units.stop", "containers.exec", "containers.remove", ""} {
		r := call(a, name, map[string]string{"cmd": "rm -rf /"})
		if r.Type != "result" || r.ID != "7" || !strings.Contains(r.Error, "unknown_command") {
			t.Fatalf("%q: want an unknown_command result, got %+v", name, r)
		}
	}
	if u.lists+u.restarts+u.logs != 0 {
		t.Fatalf("an unknown command reached systemd: %+v", u)
	}
}

func TestUnitRestartOnlyFromClosedList(t *testing.T) {
	a, u := testAgent(t)
	for _, unit := range []string{"sshd.service", "nightly-backup.service", "ollama.service; reboot", "-ollama.service", ""} {
		r := call(a, "units.restart", agentproto.UnitArgs{Unit: unit})
		if r.Error == "" {
			t.Fatalf("%q: restart allowed although it is not in units.restartable", unit)
		}
	}
	if u.restarts != 0 {
		t.Fatalf("Restart was called for a unit outside the list: %v", u.restarted)
	}
	if r := call(a, "units.restart", agentproto.UnitArgs{Unit: "ollama.service"}); r.Error != "" {
		t.Fatalf("listed unit refused: %v", r.Error)
	}
	if u.restarts != 1 || u.restarted[0] != "ollama.service" {
		t.Fatalf("restarted %v", u.restarted)
	}
}

func TestUnitLogsOnlyForWatchedUnits(t *testing.T) {
	a, u := testAgent(t)
	for _, unit := range []string{"sshd.service", "../../etc/shadow", "-x.service", "ollama.service --since=yesterday"} {
		r := call(a, "units.logs", agentproto.UnitArgs{Unit: unit, Lines: 10})
		if r.Error == "" {
			t.Fatalf("%q: journal read allowed for a unit outside units.match", unit)
		}
	}
	if u.logs != 0 {
		t.Fatalf("journal read for %v", u.logged)
	}
	for _, unit := range []string{"ollama.service", "restic-backup.service"} {
		if r := call(a, "units.logs", agentproto.UnitArgs{Unit: unit, Lines: 10}); r.Error != "" {
			t.Fatalf("%q refused: %v", unit, r.Error)
		}
	}
	if u.logs != 2 {
		t.Fatalf("logs calls: %d", u.logs)
	}
}

func TestUnitStatusListsWatched(t *testing.T) {
	a, u := testAgent(t)
	r := call(a, "units.status", nil)
	if r.Error != "" || u.lists != 1 || !strings.Contains(string(r.Data), "ollama.service") {
		t.Fatalf("status: %+v (lists=%d)", r, u.lists)
	}
}

func TestContainerActionsNeedOpsAndValidName(t *testing.T) {
	a, _ := testAgent(t)
	if r := call(a, "containers.restart", agentproto.ContainerArgs{Container: "jellyfin"}); r.Error == "" {
		t.Fatal("restart allowed without docker.actions in agent.yml")
	}
	for _, name := range []string{"../x", "-rf", "a b", ""} {
		if r := call(a, "containers.stop", agentproto.ContainerArgs{Container: name}); r.Error == "" {
			t.Fatalf("container %q accepted", name)
		}
	}
	if r := call(a, "containers.logs", agentproto.ContainerArgs{Container: "jellyfin"}); r.Error == "" {
		t.Fatal("logs without Docker access should be refused")
	}
}

func TestCancelEndsStream(t *testing.T) {
	a, _ := testAgent(t)
	ctx := a.stream(context.Background(), "s1")
	a.Handle(context.Background(), agentproto.Message{Type: "cancel", ID: "s1"}, func(agentproto.Message) {})
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("cancel did not stop the stream")
	}
}

func TestCommandsSetIsClosed(t *testing.T) {
	want := map[string]bool{"containers.start": true, "containers.stop": true, "containers.restart": true, "containers.logs": true, "containers.stats": true,
		"units.status": true, "units.logs": true, "units.restart": true,
		"compose.read": true, "compose.write": true, "compose.restore": true, "compose.forget": true, "compose.up": true,
		"compose.snapshot": true, "compose.snapshot.restore": true, "compose.snapshot.forget": true,
		"jobs.run": true, "tasks.apply": true, "tasks.inspect": true,
		"restic.snapshots": true, "restic.stats": true, "restic.ls": true, "restic.check": true, "restic.restore": true, "restic.init": true,
		"checks.run": true,
		"look.logs":  true, "look.processes": true, "look.disk": true, "look.usage": true, "look.units": true, "look.unit": true,
		"look.ports": true, "look.container": true, "look.files": true, "look.file": true,
		"edit.preview": true, "edit.apply": true, "edit.up": true, "edit.restore": true, "edit.end": true,
		"command.run": true, "command.stop": true}
	if len(agentproto.Commands) != len(want) {
		t.Fatalf("command set changed: %v", agentproto.Commands)
	}
	for k := range agentproto.Commands {
		if !want[k] {
			t.Fatalf("unexpected command %q", k)
		}
	}
}

func TestInventoryCarriesInterval(t *testing.T) {
	a, _ := testAgent(t)
	a.Cfg.Interval = 120
	a.Sys = NewSystem()
	if got := a.inventory().Interval; got != 120 {
		t.Fatalf("interval %d, want 120", got)
	}
}

// After a session the hub accepted, a drop reconnects in seconds, not after
// the minute a long-ago outage left in the backoff.
func TestRetryResetsAfterAcceptedSession(t *testing.T) {
	drop := errors.New("EOF")
	b := firstBackoff
	for i := 0; i < 6; i++ { // a hub that was down for a while
		_, b = retry(b, false, drop)
	}
	if b != time.Minute {
		t.Fatalf("backoff %v after six failures", b)
	}
	if wait, next := retry(b, true, drop); wait != firstBackoff || next != 2*firstBackoff {
		t.Fatalf("after an accepted session: wait %v, next %v", wait, next)
	}
	if wait, next := retry(b, false, pendingErr{}); wait != time.Minute || next != b {
		t.Fatalf("pending: wait %v, next %v", wait, next)
	}
}

// The hub offers to create repositories only to agents that announce it.
func TestResticInitCommand(t *testing.T) {
	a, _ := testAgent(t)
	a.Sys = NewSystem()
	if slices.Contains(a.inventory().Features, agentproto.FeatureResticInit) {
		t.Fatal("announced without restic")
	}
	a.Restic = &Restic{Cfg: a.Cfg, Dir: t.TempDir(), Run: func(context.Context, resticRun) (bool, error) { return true, nil }}
	if !slices.Contains(a.inventory().Features, agentproto.FeatureResticInit) {
		t.Fatal("not announced")
	}
	r := call(a, "restic.init", agentproto.ResticArgs{Repo: agentproto.ResticRepo{URL: "/srv/repo", PasswordFile: "/root/pw"}})
	if r.Type != "result" || r.Error != ErrResticOff.Error() {
		t.Fatalf("restic.init did not reach Init: %+v", r)
	}
}
