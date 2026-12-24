package agent

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/farravid/farranest/internal/agentproto"
)

// These read the project with the real docker compose, which needs no Docker
// running for that. They skip themselves without it.

const composeApp = `services:
  app:
    image: example/app:1
    mem_limit: 24m
    restart: always
    stop_grace_period: 10s
    pids_limit: 100
    environment:
      TITLE: App
    healthcheck:
      test: [CMD, "true"]
      interval: 30s
  db:
    image: example/db:1
`

// withCompose is newEditing with «docker compose config» as the agent runs it.
func withCompose(t *testing.T, compose, env string) *editing {
	t.Helper()
	if exec.Command("docker", "compose", "version").Run() != nil {
		t.Skip("no docker compose")
	}
	e := newEditing(t)
	write(t, e.file, compose)
	write(t, e.dir+"/.env", env)
	real := &Agent{Cfg: &Config{}}
	real.Cfg.Compose.Docker = "docker"
	e.a.runDocker = func(ctx context.Context, stdin []byte, args ...string) ([]byte, []byte, error) {
		if args[0] == "compose" && slices.Contains(args, "config") {
			return real.docker(ctx, stdin, args...)
		}
		return e.d.run(ctx, stdin, args...)
	}
	out, msg, err := real.docker(t.Context(), nil, "compose", "-p", "home", "--project-directory", e.dir, "-f", e.file, "config", "--hash", "app")
	if f := strings.Fields(string(out)); err == nil && len(f) == 2 {
		e.d.hash = f[1]
		e.d.inspect["Config"].(map[string]any)["Labels"].(map[string]string)["com.docker.compose.config-hash"] = f[1]
	} else {
		t.Logf("as it is now: %s", msg)
	}
	return e
}

func (e *editing) allows(old, new string) agentproto.EditPreview {
	e.Helper()
	p, err := e.preview(e.file, old, new)
	if err != nil {
		e.Fatalf("%q: %v", new, err)
	}
	return p
}

func TestComposeValuesWithoutAPerson(t *testing.T) {
	e := withCompose(t, composeApp, "")
	for _, c := range [][2]string{
		{"mem_limit: 24m", "mem_limit: 96m"},
		{"mem_limit: 24m", "mem_limit: 96m\n    cpus: 0.5"},
		{"restart: always", "restart: unless-stopped"},
		{"interval: 30s", "interval: 1m\n      retries: 5\n      start_period: 20s"},
		{"stop_grace_period: 10s", "stop_grace_period: 1m30s"},
	} {
		if p := e.allows(c[0], c[1]); !p.Free {
			t.Errorf("%s asks: %v", c[1], p.Why)
		}
	}
	for _, c := range [][2]string{
		{"mem_limit: 24m", "mem_limit: 0"},
		{"    mem_limit: 24m\n", ""},
		{"mem_limit: 24m", "mem_limit: 900000g"},
		{"pids_limit: 100", "pids_limit: -1"},
		{"stop_grace_period: 10s", "stop_grace_period: 0s"},
		{"stop_grace_period: 10s", "stop_grace_period: 9999h"},
		{"interval: 30s", "interval: 1ms"},
		{"restart: always", `restart: "no"`},
		{"restart: always", "restart: on-failure:1"},
		{"interval: 30s", "disable: true"},
		{"image: example/app:1", "image: example/app:1\n    privileged: true"},
	} {
		if p := e.allows(c[0], c[1]); p.Free {
			t.Errorf("%q does not ask", c[1])
		}
	}
	if p := e.allows("mem_limit: 24m", "mem_limit: 96m\n    ports: [\"8080:80\"]"); !strings.Contains(strings.Join(p.Says(), "\n"), "services.app.ports") {
		t.Errorf("it does not say what changes: %v", p.Says())
	}
}

// Whoever proposes a change reads the preview, and can ask for as many as they
// like: two machines whose variables hold different things have to give the
// same one, or the values can be found out.
func TestComposeValuesOfVariablesAreNotTold(t *testing.T) {
	compose := strings.Replace(composeApp, "    environment:\n", "    hostname: ${NAME}\n    cpus: ${CPUS:-1}\n    environment:\n      DB_PASSWORD: ${DB_PASSWORD}\n", 1)
	envs := []string{
		"NAME=web\nPIN=48213\nDB=hunter22xyz\nCPUS=0.5\nDB_PASSWORD=summer2024\nCOMPOSE_PROFILES=night\n",
		"NAME=other\nPIN=7\nDB=nothing\nCPUS=2\nDB_PASSWORD=winter1999\nCOMPOSE_PROFILES=day\n",
		"",
	}
	after := func(s string) [2]string {
		return [2]string{"    mem_limit: 24m\n", "    mem_limit: 24m\n    " + s + "\n"}
	}
	changes := [][2]string{
		after("labels: [\"${DB}\"]\n    # letmein hunter22xyz nothing"),
		after(`labels: ["\x24{DB}"]`),
		after("tmpfs: [\"${DB}\"]"),
		after("ports: [\"${PIN}-48213:80\"]"),
		after("ports: [\"${PIN}:80\"]"),
		after("ports: [\"1${PIN}:80\"]"),
		after("x-any: ${PIN:?}"),
		after("privileged: ${PIN}"),
		after("profiles: [night]"),
		after("profiles: [\"${NAME}\"]"),
		after("network_mode: ${DB}"),
		after("deploy: {resources: {limits: {cpus: \"0.5\"}}}"), // has to be the same as cpus
		{"stop_grace_period: 10s", "stop_grace_period: 551787ms${PIN}ms"},
		{"mem_limit: 24m", "mem_limit: ${PIN}k"},
		{"pids_limit: 100", "pids_limit: ${PIN}"},
		{"restart: always", "restart: ${NAME}"},
		{"cpus: ${CPUS:-1}", "cpus: 0.5"},
		{"hostname: ${NAME}", "hostname: web"},
		{"TITLE: App", "TITLE: ${DB}"},
		{"mem_limit: 24m", "mem_limit: 96m"},
	}
	first := map[[2]string]string{}
	for i, env := range envs {
		e := withCompose(t, compose, env)
		// Whether it runs with its files as they are is not of the change.
		run := e.a.runDocker
		e.a.runDocker = func(ctx context.Context, stdin []byte, args ...string) ([]byte, []byte, error) {
			if slices.Contains(args, "--hash") {
				return e.d.run(ctx, stdin, args...)
			}
			return run(ctx, stdin, args...)
		}
		// Most of them take blindAnswer, so they go several at a time.
		type answer struct {
			p   agentproto.EditPreview
			err error
		}
		answers, some := make([]answer, len(changes)), make(chan struct{}, 10)
		var wg sync.WaitGroup
		for n, c := range changes {
			wg.Go(func() {
				some <- struct{}{}
				defer func() { <-some }()
				answers[n].p, answers[n].err = e.preview(e.file, c[0], c[1])
			})
		}
		wg.Wait()
		for n, c := range changes {
			p, err := answers[n].p, answers[n].err
			got := fmt.Sprintf("%q %q %v %v", p.Keys, p.Why, p.Free, err)
			if i == 0 {
				first[c] = got
			} else if got != first[c] {
				t.Errorf("%s:\n%s\n%s", c[1], first[c], got)
			}
			if strings.Contains(c[1], "$") && p.Free {
				t.Errorf("%s: without a person", c[1])
			}
		}
	}
}

// A new variable names the settings that take it, whatever they had.
func TestComposeValuesOfANewVariable(t *testing.T) {
	e := withCompose(t, strings.Replace(composeApp, "    environment:\n", "    privileged: ${PRIV:-false}\n    env_file: .env\n    environment:\n", 1), "TZ=UTC\n")
	p, err := e.preview(e.dir+"/.env", "TZ=", "PRIV=true\nTZ=")
	if err != nil || !slices.Equal(p.Keys, []string{"services.app.environment", "services.app.privileged"}) {
		t.Errorf("%v %v", p.Keys, err)
	}
}

// What the model proposes is read before a person sees it: reading must not
// take anything out.
func TestComposeReadsNothingFromOutside(t *testing.T) {
	var asked atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	e := withCompose(t, composeApp, "DB=hunter22xyz\n")
	outside := write(t, filepath.Join(filepath.Dir(filepath.Dir(e.dir)), "etc/other.conf"), "FAKEcontents1r/ZX/x\n")
	pipe := filepath.Join(e.dir, "pipe")
	if err := unix.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	write(t, e.dir+"/nested.yaml", "include:\n  - "+srv.URL+"/x-${DB}.git\n")
	for _, ref := range []string{srv.URL + "/util.git", srv.URL + "/x-${DB}.git", "oci://" + host + "/x:1", "git@" + host + ":x.git", "nested.yaml", outside} {
		if _, err := e.preview(e.file, "services:\n  app:", "include:\n  - "+ref+"\nservices:\n  app:"); err == nil {
			t.Errorf("include %s is taken", ref)
		} else if strings.Contains(err.Error(), "FAKEcontents") || strings.Contains(err.Error(), "hunter22") {
			t.Errorf("include %s: %v", ref, err)
		}
	}
	for _, f := range []string{outside, pipe, "/dev/zero", "${DB}"} {
		start := time.Now()
		_, err := e.preview(e.file, "    mem_limit: 24m\n", "    mem_limit: 24m\n    env_file: "+f+"\n")
		if err == nil || strings.Contains(err.Error(), "FAKEcontents") || strings.Contains(err.Error(), "hunter22") {
			t.Errorf("env_file %s: %v", f, err)
		}
		if time.Since(start) > 5*time.Second {
			t.Errorf("env_file %s took %s", f, time.Since(start))
		}
	}
	// A project that already had one: Compose itself reads nothing remote,
	// whatever the project's own .env says.
	for _, ref := range []string{srv.URL + "/util.git", "oci://" + host + "/x:1"} {
		e := withCompose(t, "include:\n  - "+ref+"\n"+composeApp, "COMPOSE_EXPERIMENTAL_GIT_REMOTE=true\nCOMPOSE_EXPERIMENTAL_OCI_REMOTE=true\n")
		if _, err := e.preview(e.file, "24m", "96m"); err == nil {
			t.Errorf("%s was read", ref)
		}
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("%d requests to another server", n)
	}
}

func TestComposeErrorWithoutValues(t *testing.T) {
	e := withCompose(t, composeApp, "DB=7kQzTwLm9pXrVv\n")
	// That it does not take it says something of the value, so only whoever
	// has a person's approval is told.
	p := e.allows("stop_grace_period: 10s", "stop_grace_period: ${DB}")
	if p.Free {
		t.Error("a variable does not ask")
	}
	err := e.apply("e1", e.file, "stop_grace_period: 10s", "stop_grace_period: ${DB}", true)
	if err == nil || !strings.Contains(err.Error(), "docker compose does not accept the change") || strings.Contains(err.Error(), "kQz") || e.content(e.file) != composeApp {
		t.Errorf("%v", err)
	}
	if _, err := e.preview(e.file, "mem_limit: 24m", "mem_limit: a lot"); err == nil || !strings.Contains(err.Error(), "docker compose does not accept the change") {
		t.Errorf("%v", err)
	}
}

// A file that the change brings in, inside compose.roots.
func TestComposeLocalFiles(t *testing.T) {
	e := withCompose(t, composeApp, "")
	write(t, e.dir+"/more.env", "TZ=UTC\n")
	write(t, e.dir+"/more.yaml", "services:\n  extra:\n    image: example/extra:1\n    env_file: more.env\n")
	if p := e.allows("    mem_limit: 24m\n", "    mem_limit: 24m\n    env_file: more.env\n"); p.Free {
		t.Error("env_file does not ask")
	}
	if _, err := e.preview(e.file, "services:\n  app:", "include:\n  - more.yaml\nservices:\n  app:"); err != nil && !strings.Contains(err.Error(), "the service extra") {
		t.Error(err)
	}
	// What is there and stays does not count, even outside.
	outside := write(t, filepath.Join(filepath.Dir(filepath.Dir(e.dir)), "etc/ok.env"), "A=1\n")
	e = withCompose(t, strings.Replace(composeApp, "    mem_limit", "    env_file: "+outside+"\n    mem_limit", 1), "")
	if p := e.allows("24m", "96m"); !p.Free {
		t.Errorf("%v", p.Why)
	}
	if err := os.Remove(outside); err != nil {
		t.Fatal(err)
	}
}

// Compose stops at once at a range that is the wrong way round, and writes out
// the others when it is not: how long it takes says which.
func TestComposeValuesNotToldByTheClock(t *testing.T) {
	e := withCompose(t, composeApp, "PIN=48213\n")
	var took [2]time.Duration
	var wg sync.WaitGroup
	for i, top := range []int{1, 65535} {
		wg.Go(func() {
			start := time.Now()
			new := fmt.Sprintf("    mem_limit: 24m\n    ports: [\"${PIN}-%d\", \"127.0.0.1::1-${NONE:-60000}\", \"127.0.0.2::1-${NONE:-60000}\"]\n", top)
			if p, err := e.preview(e.file, "    mem_limit: 24m\n", new); err != nil || p.Free {
				t.Errorf("%+v %v", p, err)
			}
			took[i] = time.Since(start)
		})
	}
	wg.Wait()
	if d := (took[0] - took[1]).Abs(); d > 500*time.Millisecond || took[0] < blindAnswer {
		t.Errorf("%v", took)
	}
}
