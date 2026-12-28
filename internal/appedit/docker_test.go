package appedit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agent"
	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/store"
)

// real is a machine with the agent itself and a Docker that is running.
type real struct{ a *agent.Agent }

func call[T any](ctx context.Context, m real, name string, args any) (out T, err error) {
	msg := agentproto.Msg("cmd", args)
	msg.Name = name
	answer := make(chan agentproto.Message, 1)
	m.a.Handle(ctx, msg, func(x agentproto.Message) { answer <- x })
	select {
	case r := <-answer:
		if r.Error != "" {
			return out, &fleet.LookError{Msg: r.Error}
		}
		if len(r.Data) > 0 {
			err = json.Unmarshal(r.Data, &out)
		}
		return out, err
	case <-ctx.Done():
		return out, ctx.Err()
	}
}

func (m real) Container(id string) (fleet.ContainerView, error) {
	return fleet.ContainerView{ID: id, MachineID: 1, Name: strings.TrimPrefix(id, "1:")}, nil
}

func (m real) LookContainer(ctx context.Context, id string) (agentproto.LookContainer, error) {
	return call[agentproto.LookContainer](ctx, m, "look.container", agentproto.LookContainerArgs{Container: strings.TrimPrefix(id, "1:")})
}

func (m real) LookFile(context.Context, string, string) (agentproto.LookFile, error) {
	return agentproto.LookFile{}, errors.New("only for a file in git")
}

func (m real) EditPreview(ctx context.Context, id string, q agentproto.EditArgs) (agentproto.EditPreview, error) {
	q.Container = strings.TrimPrefix(id, "1:")
	return call[agentproto.EditPreview](ctx, m, "edit.preview", q)
}

func (m real) EditApply(ctx context.Context, id string, q agentproto.EditArgs) (agentproto.EditPreview, error) {
	q.Container = strings.TrimPrefix(id, "1:")
	return call[agentproto.EditPreview](ctx, m, "edit.apply", q)
}

func (m real) EditUp(ctx context.Context, _ int64, id string) error {
	_, err := call[struct{}](ctx, m, "edit.up", agentproto.EditIDArgs{ID: id})
	return err
}

func (m real) EditEnd(ctx context.Context, _ int64, id string) error {
	_, err := call[struct{}](ctx, m, "edit.end", agentproto.EditIDArgs{ID: id})
	return err
}

func (m real) EditRestore(ctx context.Context, _ int64, id string) error {
	_, err := call[agentproto.EditRestored](ctx, m, "edit.restore", agentproto.EditIDArgs{ID: id})
	return err
}

const dockerCompose = `services:
  web:
    image: mirror.gcr.io/library/busybox:1.37
    command: [sh, -c, "trap 'exit 0' TERM; while :; do sleep 1; done"]
    stop_grace_period: 2s
    mem_limit: 64m
  side:
    image: mirror.gcr.io/library/busybox:1.37
    command: [sh, -c, "trap 'exit 0' TERM; while :; do sleep 1; done"]
    stop_grace_period: 2s
    network_mode: service:web
  alone:
    image: mirror.gcr.io/library/busybox:1.37
    command: [sh, -c, "trap 'exit 0' TERM; while :; do sleep 1; done"]
    stop_grace_period: 2s
    mem_limit: 32m
    volumes: ["./data:/data:ro"]
`

// A whole change on a real Docker: written, brought up, checked, put back when
// the app does not work, and undone. It makes containers, so it is asked for.
func TestWithDocker(t *testing.T) {
	if os.Getenv("FARRANEST_TEST_DOCKER") == "" {
		t.Skip("needs FARRANEST_TEST_DOCKER=1 and a Docker that is running")
	}
	const project = "farranest-edit-test"
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "app")
	file := filepath.Join(dir, "compose.yaml")
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "data", "app.conf"), []byte("level = low\n"), 0o644)
	if err := os.WriteFile(file, []byte(dockerCompose), 0o640); err != nil {
		t.Fatal(err)
	}
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	compose := func(args ...string) string {
		t.Helper()
		return docker(append([]string{"compose", "-p", project, "--project-directory", dir, "-f", file}, args...)...)
	}
	compose("up", "-d", "--quiet-pull")
	t.Cleanup(func() {
		exec.Command("docker", "compose", "-p", project, "-f", file, "down", "-v", "-t", "1").Run()
	})
	about := func(service, format string) string {
		t.Helper()
		return docker("inspect", "--format", format, project+"-"+service+"-1")
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := &agent.Config{StateDir: filepath.Join(root, "state")}
	cfg.Docker.Endpoint = "unix:///var/run/docker.sock"
	cfg.Compose.Roots, cfg.Compose.Docker, cfg.Allow.Edit = []string{root}, "docker", true
	id, err := agent.LoadState(cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	m := &Manager{DB: st.DB, Fleet: real{agent.New(cfg, id, log, "test")}, Turns: &turns{held: map[string]bool{}}, Log: log,
		Audit:    audit.New(st.DB, events.NewHub()),
		Monitors: func(string) []int64 { return nil },
		Times:    Times{Poll: 200 * time.Millisecond, Settle: 2 * time.Second, Start: 15 * time.Second, Health: 15 * time.Second, Monitor: time.Second, Up: time.Minute}}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	change := func(service, path, old, new string, person bool) (Edit, Preview, error) {
		t.Helper()
		in := Input{Path: path, Old: old, New: new}
		p, err := m.Preview(ctx, "1:"+project+"-"+service+"-1", in)
		if err != nil {
			t.Fatal(err)
		}
		in.Version, in.State = p.Version, p.State
		e, err := m.Apply(ctx, "1:"+project+"-"+service+"-1", in, "sam", person)
		return e, p, err
	}
	is := func(want string) {
		t.Helper()
		if b, _ := os.ReadFile(file); string(b) != want {
			t.Errorf("the file is\n%s\nwant\n%s", b, want)
		}
		if s, _ := os.Stat(file); s.Mode().Perm() != 0o640 {
			t.Errorf("mode %v", s.Mode())
		}
	}

	// A limit, with nobody asked. Its neighbours are left alone.
	web := about("web", "{{.Id}}")
	e, p, err := change("alone", file, "32m", "48m", false)
	if err != nil || !p.Free || e.Status != Done {
		t.Fatalf("a limit: %+v %v %v", e, p.Why, err)
	}
	after := strings.Replace(dockerCompose, "32m", "48m", 1)
	is(after)
	if got := about("alone", "{{.HostConfig.Memory}} {{.State.Status}}"); got != "50331648 running" {
		t.Errorf("alone: %s", got)
	}
	if about("web", "{{.Id}}") != web {
		t.Error("web was created again")
	}

	// It does not start: everything back as it was.
	e, p, err = change("alone", file, "48m", "48m\n    entrypoint: [/not/there]", true)
	if p.Free || e.Status != Reverted {
		t.Errorf("a wrong entrypoint: %+v %v", e, err)
	}
	is(after)
	// It starts and ends.
	if e, _, err = change("alone", file, "48m", "48m\n    entrypoint: [sh, -c, exit 3]", true); e.Status != Reverted {
		t.Errorf("it ends: %+v %v", e, err)
	}
	is(after)
	if got := about("alone", "{{.HostConfig.Memory}} {{.State.Status}}"); got != "50331648 running" {
		t.Errorf("alone, put back: %s", got)
	}

	// Whoever shares its network goes with it.
	e, p, err = change("web", file, "64m", "80m", true)
	if err != nil || p.Free || e.Status != Done {
		t.Fatalf("a shared network: %+v %v %v", e, p, err)
	}
	joined := func() {
		t.Helper()
		if got := about("side", "{{.HostConfig.NetworkMode}} {{.State.Status}}"); got != "container:"+about("web", "{{.Id}}")+" running" {
			t.Errorf("side: %s", got)
		}
	}
	joined()
	if err := m.Audit.Undo(ctx, e.AuditID, "sam"); err != nil {
		t.Fatal(err)
	}
	is(after)
	joined()
	if got := about("web", "{{.HostConfig.Memory}}"); got != "67108864" {
		t.Errorf("web, undone: %s", got)
	}

	// A file of the app's own: the same container, started again.
	conf, same, started := filepath.Join(dir, "data", "app.conf"), about("alone", "{{.Id}}"), about("alone", "{{.State.StartedAt}}")
	if e, _, err = change("alone", conf, "low", "high", true); err != nil || e.Status != Done {
		t.Fatalf("its own file: %+v %v", e, err)
	}
	if about("alone", "{{.Id}}") != same || about("alone", "{{.State.StartedAt}}") == started {
		t.Error("the app was not restarted")
	}
	if got := docker("exec", project+"-alone-1", "cat", "/data/app.conf"); got != "level = high" {
		t.Errorf("the app reads %q", got)
	}
}
