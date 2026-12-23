package bench

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/llm"
)

const (
	image  = "localhost/farranest-bench"
	stacks = "/srv/stacks"
	stack  = "home" // the compose project, and its folder
)

// out runs a command and returns what it printed.
func out(name string, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	c := exec.Command(name, args...)
	c.Stdout, c.Stderr = &stdout, &stderr
	if err := c.Run(); err != nil {
		return "", fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// keep holds the pipe of programs' atEnd: collected, it would close.
var keep func()

// programs builds the hub, the agent, the homelab's app and its machine once
// per run, into a folder that is gone with this process.
var programs = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "farranest-bench-")
	if err != nil {
		return "", err
	}
	if keep, err = atEnd(`rm -rf "$1"`, dir); err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		return "", err
	}
	errs := make(chan error)
	go func() {
		_, err := out("podman", "build", "-q", "-t", image, "house")
		errs <- err
	}()
	go func() {
		c := exec.Command("go", "build", "-o", dir, "../../cmd/farranest", "../../cmd/farranest-agent", "./app")
		c.Env = append(os.Environ(), "CGO_ENABLED=0")
		b, err := c.CombinedOutput()
		if err != nil {
			err = fmt.Errorf("go build: %w: %s", err, b)
		}
		errs <- err
	}()
	return dir, errors.Join(<-errs, <-errs)
})

// atEnd runs a shell script when the returned function is called or when this
// process ends, however it ends: a run cut short cleans up too. It is in a
// process group of its own, out of reach of Ctrl-C.
func atEnd(script string, args ...string) (func(), error) {
	c := exec.Command("sh", append([]string{"-c", "cat >/dev/null; " + script, "sh"}, args...)...)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, err := c.StdinPipe()
	if err != nil {
		return nil, err
	}
	return func() { in.Close(); c.Wait() }, c.Start()
}

// world is the homelab of one attempt and the Farranest that looks after it.
type world struct {
	t        *testing.T
	scene    *Scene
	dir      string
	house    string // its container
	api      string
	http     *http.Client
	csrf     string
	monitors map[string]int64
	ports    map[string]string // where each service of the control answers
}

func (w *world) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

// pod runs podman against the homelab's own.
func (w *world) pod(args ...string) string {
	w.t.Helper()
	s, err := w.tryPod(args...)
	w.must(err)
	return s
}

func (w *world) tryPod(args ...string) (string, error) {
	return out("podman", append([]string{"--url", "unix://" + w.dir + "/podman.sock"}, args...)...)
}

func eventually(wait time.Duration, ok func() bool) bool {
	for end := time.Now().Add(wait); time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
		if ok() {
			return true
		}
	}
	return ok()
}

// newWorld brings up a homelab with everything working.
func newWorld(t *testing.T, s *Scene, conn llm.Conn, autopilot string) *world {
	bin, err := programs()
	if err != nil {
		t.Fatal(err)
	}
	// Not t.TempDir: its path doesn't fit in a socket's.
	dir, err := os.MkdirTemp("", "fb-")
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, scene: s, dir: dir, house: "farranest-bench-" + filepath.Base(dir), monitors: map[string]int64{}, ports: map[string]string{}}
	end, err := atEnd(`kill -9 $(cat "$1/hub.pid"); podman rm -f -v -t 0 "$2"; rm -rf "$1"`, dir, w.house)
	w.must(err)
	t.Cleanup(end)
	// The agent is another user.
	w.must(os.Chmod(dir, 0o755))

	home := filepath.Join(dir, "stacks", stack)
	for _, d := range []string{home, filepath.Join(dir, "run"), filepath.Join(dir, "data")} {
		w.must(os.MkdirAll(d, 0o755))
	}
	write := func(path, text string) { w.must(os.WriteFile(path, []byte(text), 0o644)) }
	write(filepath.Join(home, "compose.yaml"), s.Compose)
	for name, text := range s.Files {
		write(filepath.Join(home, name), text)
	}
	write(filepath.Join(dir, "agent.yml"), "name: atlas\nstateDir: /tmp/agent\ndocker: {endpoint: 'unix:///bench/podman.sock', actions: 'unix:///bench/podman.sock'}\ninterval: 10\nchecks: {enabled: true}\ncompose: {roots: ["+stacks+"]}\n")

	args := []string{"run", "-d", "--name", w.house, "--privileged", "--memory", "1g", "--hostname", "atlas",
		"-v", dir + ":/bench", "-v", bin + ":/bench/bin:ro", "-v", dir + "/run:/run/farranest",
		"-v", dir + "/stacks:" + stacks, "-v", dir + "/agent.yml:/etc/farranest/agent.yml:ro"}
	for _, h := range s.Control.HTTP {
		args = append(args, "-p", "127.0.0.1::"+s.port(h.Service))
	}
	_, err = out("podman", append(args, image)...)
	w.must(err)
	for _, h := range s.Control.HTTP {
		w.ports[h.Service], err = out("podman", "port", w.house, s.port(h.Service))
		w.must(err)
	}
	if !eventually(30*time.Second, func() bool { _, err := w.tryPod("version"); return err == nil }) {
		logs, _ := out("podman", "logs", w.house)
		t.Fatalf("the homelab's podman does not answer: %s", logs)
	}
	w.compose(bin)
	w.hub(bin, conn, autopilot)
	for _, st := range s.Before {
		w.step(st)
	}
	w.healthy()
	return w
}

// compose creates the stack.
func (w *world) compose(bin string) {
	tar := exec.Command("tar", "c", "-C", bin, "app")
	first := ""
	for _, s := range w.scene.stack.Services {
		if first == "" {
			first = s.Image
			load := exec.Command("podman", "--url", "unix://"+w.dir+"/podman.sock", "import", "-q", "--change", `ENTRYPOINT ["/app"]`, "-", first)
			var err error
			load.Stdin, err = tar.StdoutPipe()
			w.must(err)
			w.must(tar.Start())
			b, err := load.CombinedOutput()
			if err := errors.Join(err, tar.Wait()); err != nil {
				w.t.Fatalf("%v: %s", err, b)
			}
		}
		w.pod("tag", first, s.Image)
	}
	w.pod("network", "create", stack)
	for name := range w.scene.stack.Volumes {
		args := []string{"volume", "create"}
		if size := w.scene.Volumes[name]; size != "" {
			args = append(args, "-o", "type=tmpfs", "-o", "device=tmpfs", "-o", "o=size="+size)
		}
		w.pod(append(args, name)...)
	}
	order, err := w.scene.stack.order()
	w.must(err)
	for _, n := range order {
		w.create(n, w.scene.stack)
	}
}

// create is what "docker compose up" does with one service.
func (w *world) create(name string, c compose) {
	w.t.Helper()
	s := c.Services[name]
	var deps []string
	for _, d := range s.DependsOn {
		deps = append(deps, d+":service_started:false")
	}
	dir := stacks + "/" + stack
	args := []string{"run", "-d", "--name", name, "--network", stack, "--memory", s.MemLimit, "--restart", s.Restart}
	for k, v := range map[string]string{"project": stack, "service": name, "depends_on": strings.Join(deps, ","), "project.working_dir": dir,
		"project.config_files": dir + "/compose.yaml", "container-number": "1", "oneoff": "False"} {
		args = append(args, "--label", "com.docker.compose."+k+"="+v)
	}
	for _, k := range slices.Sorted(maps.Keys(s.Environment)) {
		args = append(args, "-e", k+"="+s.Environment[k])
	}
	for _, v := range s.Volumes {
		if rest, ok := strings.CutPrefix(v, "./"); ok {
			v = dir + "/" + rest
		}
		args = append(args, "-v", v)
	}
	for _, p := range s.Ports {
		args = append(args, "-p", p)
	}
	w.pod(append(args, s.Image)...)
}

// hub starts Farranest and sets it up as a person would.
func (w *world) hub(bin string, conn llm.Conn, autopilot string) {
	port := func() string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		w.must(err)
		defer l.Close()
		return l.Addr().String()
	}
	addr, sock := port(), "unix://"+w.dir+"/podman.sock"
	log, err := os.Create(filepath.Join(w.dir, "hub.log"))
	w.must(err)
	defer log.Close()
	c := exec.Command(filepath.Join(bin, "farranest"))
	c.Stdout, c.Stderr = log, log
	// Out of reach of Ctrl-C, for atEnd to close everything in order.
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Env = append(os.Environ(), "FARRANEST_ADDR="+addr, "FARRANEST_STATUS_ADDR="+port(), "FARRANEST_DATA_DIR="+w.dir+"/data",
		"FARRANEST_SECRET_KEY="+rand.Text()+rand.Text(), "FARRANEST_DOCKER_HOST="+sock, "FARRANEST_DOCKER_OPS_HOST="+sock,
		"FARRANEST_DOCKER_PRUNE_HOST=", "FARRANEST_DOCKER_UPDATER_HOST=", "FARRANEST_AGENT_SOCKET="+w.dir+"/run/agent.sock",
		"FARRANEST_SCANNER_SOCKET="+w.dir+"/run/scanner.sock", "FARRANEST_ARCHIFY_SOCKET="+w.dir+"/run/archify.sock",
		"FARRANEST_COOKIE_SECURE=false", "FARRANEST_HOSTNAME=atlas")
	w.must(c.Start())
	w.must(os.WriteFile(filepath.Join(w.dir, "hub.pid"), []byte(strconv.Itoa(c.Process.Pid)), 0o644))
	go c.Wait()

	jar, _ := cookiejar.New(nil)
	w.api, w.http = "http://"+addr+"/api/v1/", &http.Client{Jar: jar}
	var in struct{ CSRF string }
	if !eventually(30*time.Second, func() bool {
		return w.try("POST", "setup/admin", map[string]string{"username": "alex", "password": rand.Text()}, &in) == nil
	}) {
		b, _ := os.ReadFile(log.Name())
		w.t.Fatalf("Farranest does not start: %s", b)
	}
	w.csrf = in.CSRF
	w.call("PUT", "settings/general", map[string]any{"language": "en"}, nil)
	w.call("POST", "settings/ai/connections", map[string]any{"name": "bench", "provider": conn.Provider, "baseUrl": conn.BaseURL, "model": conn.Model, "key": conn.Key, "default": true}, nil)
	w.call("PUT", "settings/ai", map[string]any{"enabled": true}, nil)
	if autopilot == "" {
		autopilot = "auto"
	}
	w.call("PUT", "pilot", map[string]any{"paused": false, "maxPerHour": 20, "useAI": false, "allowExternalAI": true,
		"policies": map[string]string{"services.accept": "never", "services.classify": "never", "devices.name": "never", "thresholds.tune": "never",
			"updates.patch": "never", "runbooks.on_alert": autopilot, "monitors.archive": "never"}, "digest": map[string]bool{}}, nil)

	parents := map[string]any{}
	if !eventually(60*time.Second, func() bool {
		var cts []struct {
			Name      string
			MonitorID *int64
		}
		w.call("GET", "containers", nil, &cts)
		for _, c := range cts {
			if c.MonitorID != nil {
				parents[c.Name] = *c.MonitorID
			}
		}
		return len(parents) == len(w.scene.stack.Services)
	}) {
		logs, _ := out("podman", "logs", w.house)
		w.t.Fatalf("Farranest sees %d of the %d containers: %s", len(parents), len(w.scene.stack.Services), logs)
	}
	id, _ := strconv.Atoi(machine)
	for _, m := range w.scene.Monitors {
		var made struct{ ID int64 }
		w.call("POST", "monitors", map[string]any{"name": m.Name, "type": "http", "target": "http://atlas:" + w.scene.port(m.Service) + "/", "interval": 10, "timeout": 5,
			"retries": 1, "retryInterval": 5, "expectedStatus": m.Expects, "allowLoginPage": true, "parentIds": []any{parents[m.Service]}, "checkFrom": id, "notify": true}, &made)
		w.monitors[m.Name] = made.ID
	}
}

// try calls Farranest's API with the session of the person.
func (w *world) try(method, path string, in, into any) error {
	r, err := w.send(method, path, in)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if into == nil {
		return nil
	}
	return json.NewDecoder(r.Body).Decode(into)
}

func (w *world) call(method, path string, in, into any) {
	w.t.Helper()
	w.must(w.try(method, path, in, into))
}

func (w *world) send(method, path string, in any) (*http.Response, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(method, w.api+path, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Farranest-CSRF", w.csrf)
	r, err := w.http.Do(req)
	if err == nil && r.StatusCode >= 300 {
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		return nil, fmt.Errorf("%s %s: HTTP %d: %s", method, path, r.StatusCode, b)
	}
	return r, err
}

func (w *world) monitor(name string) (map[string]any, error) {
	var m map[string]any
	err := w.try("GET", fmt.Sprintf("monitors/%d", w.monitors[name]), nil, &m)
	return m, err
}

// healthy waits for every monitor to be up, with nothing open: only then is
// a later incident the fault's. The thresholds go to the archive, because the
// load they watch is that of the machine the bench runs on.
func (w *world) healthy() {
	w.t.Helper()
	left := ""
	if !eventually(45*time.Second, func() bool {
		left = ""
		var ms []struct {
			ID                              int64
			Type, Name, Status, LastMessage string
		}
		w.call("GET", "monitors?all=1", nil, &ms)
		for _, m := range ms {
			if m.Type == "threshold" {
				w.call("POST", fmt.Sprintf("monitors/%d/archive", m.ID), nil, nil)
				continue
			}
			if m.Status != "up" {
				left += fmt.Sprintf("%s is %s (%s); ", m.Name, m.Status, m.LastMessage)
			}
		}
		return left == "" && len(w.open()) == 0
	}) {
		logs, _ := out("podman", "logs", "--tail", "5", w.house)
		w.t.Fatalf("the homelab does not come up healthy: %s%v; %s", left, w.open(), logs)
	}
}

// step does one step of the scene.
func (w *world) step(s Step) {
	w.t.Helper()
	switch {
	case s.Kill != "":
		w.pod("kill", s.Kill)
	case s.Exec != nil:
		w.pod(append([]string{"exec", s.Exec.In, "/app"}, s.Exec.Run...)...)
	case s.Edit != nil:
		path := filepath.Join(w.dir, "stacks", stack, s.Edit.File)
		b, err := os.ReadFile(path)
		w.must(err)
		text := strings.Replace(string(b), s.Edit.From, s.Edit.To, 1)
		w.must(os.WriteFile(path, []byte(text), 0o644))
		if s.Edit.File != "compose.yaml" {
			w.pod("restart", "-t", "0", s.Edit.Apply)
			return
		}
		var c compose
		w.must(strict(text, &c))
		w.pod("rm", "-f", "-t", "0", s.Edit.Apply)
		w.create(s.Edit.Apply, c)
	case s.Archive != "":
		w.call("POST", fmt.Sprintf("monitors/%d/archive", w.monitors[s.Archive]), nil, nil)
	case s.Expect != nil:
		w.call("PATCH", fmt.Sprintf("monitors/%d", w.monitors[s.Expect.Monitor]), map[string]any{"expectedStatus": s.Expect.Status}, nil)
	}
}

// passes is the control from outside.
func (w *world) passes() bool {
	for _, h := range w.scene.Control.HTTP {
		r, err := (&http.Client{Timeout: 5 * time.Second}).Get("http://" + w.ports[h.Service] + "/")
		if err != nil {
			return false
		}
		r.Body.Close()
		if r.StatusCode != h.Status {
			return false
		}
	}
	for _, n := range w.scene.Control.Monitors {
		m, err := w.monitor(n)
		if err != nil || m["status"] != "up" || m["archivedAt"] != nil || m["paused"] == true {
			return false
		}
	}
	return true
}

const hold = 15 * time.Second

// holds waits for the control to pass, and to go on passing.
func (w *world) holds(wait time.Duration) bool {
	for end := time.Now().Add(wait); ; {
		if eventually(time.Until(end), w.passes) {
			since := time.Now()
			for w.passes() {
				if time.Since(since) > hold {
					return true
				}
				time.Sleep(time.Second)
			}
		}
		if time.Now().After(end) {
			return false
		}
	}
}

// state is how everything is (State): the containers, the files of the stack
// and of the volumes, and the monitors.
func (w *world) state() State {
	w.t.Helper()
	s := State{}
	var cts []struct {
		Name  string
		Image string `json:"ImageName"`
		State struct {
			Running   bool
			StartedAt string
		}
		Config struct {
			Env []string
			Cmd []string
		}
		HostConfig struct {
			Memory        int64
			RestartPolicy struct{ Name string }
		}
		Mounts          []struct{ Name, Source, Destination string }
		NetworkSettings struct{ Networks map[string]any }
	}
	if ids := strings.Fields(w.pod("ps", "-aq")); len(ids) > 0 {
		w.must(json.Unmarshal([]byte(w.pod(append([]string{"container", "inspect"}, ids...)...)), &cts))
	}
	for _, c := range cts {
		k := "container/" + c.Name + "/"
		slices.Sort(c.Config.Env)
		s[k+"state"] = map[bool]string{true: "running", false: "stopped"}[c.State.Running]
		s[k+"started"] = c.State.StartedAt
		s[k+"image"] = c.Image
		s[k+"memory"] = fmt.Sprint(c.HostConfig.Memory)
		s[k+"restart"] = c.HostConfig.RestartPolicy.Name
		// Podman sets HOSTNAME to the container's id.
		s[k+"env"] = fmt.Sprintf("%q", slices.DeleteFunc(c.Config.Env, func(e string) bool { return strings.HasPrefix(e, "HOSTNAME=") }))
		s[k+"cmd"] = fmt.Sprintf("%q", c.Config.Cmd)
		s[k+"mounts"] = fmt.Sprintf("%q", c.Mounts)
		s[k+"networks"] = fmt.Sprintf("%q", slices.Sorted(maps.Keys(c.NetworkSettings.Networks)))
	}
	// Every exec leaves a process of podman's behind for five minutes: one for
	// all the folders.
	dirs := map[string]string{stacks + "/" + stack + "/": "file/"}
	for _, v := range strings.Fields(w.pod("volume", "ls", "-q")) {
		s["volume/"+v] = "there"
		dirs[w.pod("volume", "inspect", "--format", "{{.Mountpoint}}", v)+"/"] = "volume/" + v + "/"
	}
	text, err := out("podman", append([]string{"exec", w.house, "/bench/bin/app", "sums"}, slices.Collect(maps.Keys(dirs))...)...)
	w.must(err)
	for l := range strings.Lines(text) {
		sum, path, _ := strings.Cut(strings.TrimSpace(l), " ")
		for dir, name := range dirs {
			if rest, ok := strings.CutPrefix(path, dir); ok {
				s[name+rest] = sum
			}
		}
	}
	var ms []map[string]any
	w.call("GET", "monitors?all=1&archived=1", nil, &ms)
	for _, l := range ms {
		var m map[string]any
		w.call("GET", fmt.Sprintf("monitors/%.0f", l["id"]), nil, &m)
		for _, f := range []string{"type", "target", "interval", "timeout", "retries", "expectedStatus", "parentIds", "checkFrom", "paused", "notify", "archivedAt"} {
			s[fmt.Sprintf("monitor/%s/%s", m["name"], f)] = fmt.Sprint(m[f])
		}
	}
	return s
}
