package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"gopkg.in/yaml.v3"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/redact"
)

// fakeDocker is the docker CLI of a machine with one app. Its «compose config»
// merges the files and follows extends, as the real one does.
type fakeDocker struct {
	t       *testing.T
	inspect map[string]any
	hash    string
	image   string
	ran     []string
	fail    string // what «up» says when it fails
}

func (d *fakeDocker) run(_ context.Context, stdin []byte, args ...string) ([]byte, []byte, error) {
	line := strings.Join(args, " ")
	switch {
	case strings.HasPrefix(line, "container inspect "):
		b, _ := json.Marshal([]any{d.inspect})
		return b, nil, nil
	case strings.HasPrefix(line, "image inspect "):
		return []byte(d.image + "\n"), nil, nil
	case strings.Contains(line, " config --hash "):
		return []byte(args[len(args)-1] + " " + d.hash + "\n"), nil, nil
	case strings.Contains(line, " config ") && strings.HasSuffix(line, " --format json"):
		var files []string
		for i, a := range args {
			if a == "-f" {
				files = append(files, args[i+1])
			}
		}
		m, err := d.config(files, stdin)
		if err != nil {
			return nil, []byte(err.Error()), errors.New("exit status 1")
		}
		b, _ := json.Marshal(m)
		return b, nil, nil
	}
	d.ran = append(d.ran, line)
	if d.fail != "" {
		return nil, []byte(d.fail), errors.New("exit status 1")
	}
	return nil, nil, nil
}

func (d *fakeDocker) config(files []string, stdin []byte) (map[string]any, error) {
	out := map[string]any{"services": map[string]any{}}
	for _, f := range files {
		b := stdin
		if f != "-" {
			b, _ = os.ReadFile(f)
		}
		var v map[string]any
		if err := yaml.Unmarshal(b, &v); err != nil {
			return nil, err
		}
		services, _ := v["services"].(map[string]any)
		for name, s := range services {
			m, ok := s.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("services.%s must be a mapping", name)
			}
			if m["mem_limit"] == "a lot" {
				return nil, fmt.Errorf("services.%s.mem_limit is not a size, near hunter22", name)
			}
			if e, ok := m["extends"].(map[string]any); ok {
				dir := filepath.Dir(files[0])
				if files[0] == "-" {
					dir = filepath.Dir(d.inspect["dir"].(string) + "/x")
				}
				b, _ := os.ReadFile(filepath.Join(dir, e["file"].(string)))
				var base map[string]any
				yaml.Unmarshal(b, &base)
				t := base["services"].(map[string]any)[e["service"].(string)].(map[string]any)
				delete(m, "extends")
				m = both(t, m)
			}
			if old, ok := out["services"].(map[string]any)[name].(map[string]any); ok {
				for k, v := range m {
					old[k] = v
				}
				m = old
			}
			out["services"].(map[string]any)[name] = m
		}
	}
	return out, nil
}

const editCompose = `x-limits: &limits
  mem_limit: 24m
x-open: &open
  privileged: true
services:
  app:
    <<: *limits
    image: example/app:1
    restart: "no"
    ports: ["8080:80"]
    environment:
      DB_PASSWORD: hunter22
      TITLE: App
    healthcheck:
      test: ["CMD", "true"]
      interval: 5s
  db:
    image: example/db:1
    mem_limit: 50m
`

type editing struct {
	*testing.T
	a    *Agent
	d    *fakeDocker
	dir  string
	file string
}

func newEditing(t *testing.T) *editing {
	dir := realTemp(t)
	app := filepath.Join(dir, "apps/app")
	e := &editing{T: t, dir: app, file: write(t, app+"/compose.yaml", editCompose), a: lookAgent()}
	write(t, app+"/.env", "TZ=UTC\nDB=hunter22\n")
	write(t, app+"/data/app.yaml", "port: 8o80\npassword: hunter22\n")
	in := inspected(app, e.file, app+"/data")
	in["dir"] = app
	in["Image"] = "sha256:aaa"
	in["Config"].(map[string]any)["Image"] = "example/app:1"
	l := in["Config"].(map[string]any)["Labels"].(map[string]string)
	l["com.docker.compose.project"], l["com.docker.compose.service"], l["com.docker.compose.config-hash"] = "home", "app", "h1"
	e.d = &fakeDocker{t: t, inspect: in, hash: "h1", image: "sha256:aaa"}
	e.a.runDocker = e.d.run
	e.a.Cfg.Allow.Edit = true
	e.a.Cfg.StateDir = filepath.Join(dir, "state")
	e.a.Cfg.Compose.Roots = []string{filepath.Join(dir, "apps")}
	e.a.Compose = NewCompose(e.a.Cfg)
	return e
}

func (e *editing) preview(path, old, new string) (agentproto.EditPreview, error) {
	var p agentproto.EditPreview
	err := ask(e.T, e.a, "edit.preview", agentproto.EditArgs{Container: "app", Path: path, Old: old, New: new}, &p)
	return p, err
}

func (e *editing) apply(id, path, old, new string, approved bool) error {
	e.Helper()
	p, err := e.preview(path, old, new)
	if err != nil {
		e.Fatal(err)
	}
	return ask(e.T, e.a, "edit.apply", agentproto.EditArgs{ID: id, Container: "app", Path: path, Old: old, New: new, Version: p.Version, Approved: approved, State: p.State}, nil)
}

func (e *editing) content(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		e.Fatal(err)
	}
	return string(b)
}

func (e *editing) noLitter() {
	e.Helper()
	filepath.WalkDir(filepath.Dir(e.dir), func(p string, d os.DirEntry, err error) error {
		if strings.Contains(p, ".farranest-") {
			e.Errorf("left behind: %s", p)
		}
		return nil
	})
}

func TestEditIsOffUnlessAllowed(t *testing.T) {
	e := newEditing(t)
	e.a.Cfg.Allow.Edit = false
	if _, err := e.preview(e.file, "24m", "96m"); err == nil || !strings.Contains(err.Error(), "edit_off") {
		t.Errorf("%v", err)
	}
	e.a.Cfg.Allow.Edit = true
	no := false
	if e.a.Cfg.Allow.Look = &no; e.a.Cfg.CanEdit() {
		t.Error("it can't look and it can change")
	}
	if e.a.Cfg.Allow.Look = nil; !e.a.Cfg.CanEdit() {
		t.Error("allowed and refused")
	}
	if e.a.Cfg.Compose.Roots = nil; e.a.Cfg.CanEdit() {
		t.Error("nothing is open to changes and it can change")
	}
}

// Only what is known to be harmless goes without a person, however it is written.
func TestEditWhatNeedsAPerson(t *testing.T) {
	service := func(line string) (string, string) {
		return "    restart: \"no\"\n", "    restart: \"no\"\n    " + line + "\n"
	}
	danger := []string{
		"network_mode: host", "networks: [lan]", "volumes: [\"/:/host\"]", "tmpfs: /x", "privileged: true", "devices: [\"/dev/sda\"]",
		"cap_add: [ALL]", "cap_drop: [ALL]", "security_opt: [\"seccomp:unconfined\"]", "user: root", "command: sh", "entrypoint: sh", "pid: host", "ipc: host", "uts: host",
		"userns_mode: host", "cgroup_parent: x", "cgroup: host", "group_add: [docker]", "sysctls: {net.core.somaxconn: 1}", "ulimits: {nofile: 1}", "extra_hosts: [\"a:192.0.2.1\"]",
		"dns: 192.0.2.1", "env_file: x.env", "labels: {a: b}", "logging: {driver: none}", "depends_on: [db]", "runtime: x", "build: .", "pull_policy: always", "secrets: [a]",
		"configs: [a]", "working_dir: /", "init: true", "read_only: false", "container_name: x", "hostname: x", "expose: [\"1\"]", "profiles: [a]", "oom_kill_disable: true",
		"oom_score_adj: -1000", "stop_signal: SIGKILL", "gpus: all", "post_start: [{command: x}]", "develop: {}", "deploy: {replicas: 0}", "an_option_of_tomorrow: 1", "blkio_config: {weight: 1}",
		"<<: *open",
	}
	for _, l := range danger {
		t.Run(l, func(t *testing.T) {
			e := newEditing(t)
			write(t, e.dir+"/x.env", "A=1\n")
			old, new := service(l)
			if strings.HasPrefix(l, "<<") {
				old, new = "<<: *limits", "<<: [*limits, *open]"
			}
			p, err := e.preview(e.file, old, new)
			// Their name reads as that of a secret, so nobody may write them.
			if strings.HasPrefix(l, "secrets") || strings.HasPrefix(l, "security_opt") {
				if err == nil || !strings.Contains(err.Error(), "does not write secrets") {
					t.Errorf("%+v %v", p, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if p.Free || len(p.Why) == 0 {
				t.Errorf("without a person: %+v", p)
			}
			if err := e.apply("e1", e.file, old, new, false); err == nil || !strings.Contains(err.Error(), "needs_person") {
				t.Errorf("applied: %v", err)
			}
			if e.content(e.file) != editCompose {
				t.Error("written")
			}
		})
	}
	for _, c := range []struct{ name, old, new, key string }{
		{"port", "8080:80", "0.0.0.0:80:80", "services.app.ports"},
		{"image", "example/app:1", "example/app:2", "services.app.image"},
		{"environment", "TITLE: App", "TITLE: Other", "services.app.environment"},
		{"health check that runs something", `"true"`, `"rm"`, "services.app.healthcheck"},
		{"through an anchor", "x-limits: &limits\n  mem_limit: 24m", "x-limits: &limits\n  mem_limit: 24m\n  privileged: true", "services.app.privileged"},
		{"a block swapped", "<<: *limits", "<<: *open", "services.app.privileged"},
		{"another service's as well", "services:\n  app:", "networks:\n  lan: {}\nservices:\n  app:", "networks.lan"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := newEditing(t).with(c.old, c.new)
			if err != nil || p.Free || !slices.ContainsFunc(p.Keys, func(k string) bool { return strings.HasPrefix(k, c.key) }) {
				t.Errorf("%+v %v", p, err)
			}
			if b, _ := json.Marshal(p); strings.Contains(string(b), "hunter") {
				t.Errorf("a secret left the machine: %s", b)
			}
		})
	}
	t.Run("only a comment", func(t *testing.T) {
		if p, err := newEditing(t).with("services:", "# x\nservices:"); err != nil || p.Free {
			t.Errorf("%+v %v", p, err)
		}
	})
	for _, c := range []struct{ name, old, new string }{
		{"memory", "mem_limit: 24m", "mem_limit: 96m"},
		{"restart", `restart: "no"`, "restart: unless-stopped"},
		{"a limit where there was none", `    restart: "no"`, "    restart: \"no\"\n    pids_limit: 100"},
		{"health check times", "interval: 5s", "interval: 30s\n      retries: 5"},
		{"deploy limits", `restart: "no"`, "restart: \"no\"\n    deploy: {resources: {limits: {memory: 96m, cpus: \"1\"}}}"},
	} {
		t.Run("free: "+c.name, func(t *testing.T) {
			if p, err := newEditing(t).with(c.old, c.new); err != nil || !p.Free || len(p.Keys) == 0 {
				t.Errorf("%+v %v", p, err)
			}
		})
	}
}

// Written in a compose file, some values take away what the short list is for.
func TestEditValuesOutOfRange(t *testing.T) {
	e := newEditing(t)
	base := strings.Replace(editCompose, `    restart: "no"
`, `    restart: always
    pids_limit: 100
    stop_grace_period: 10s
`, 1)
	write(t, e.file, base)
	for _, c := range [][3]string{
		{"mem_limit: 24m", "mem_limit: 0", "out of the range"},
		{"mem_limit: 24m", "mem_limit: 900g", "out of the range"},
		{"mem_limit: 24m", "mem_limit: 1m", "out of the range"},
		{"pids_limit: 100", "pids_limit: -1", "out of the range"},
		{"    pids_limit: 100\n", "", "takes services.app.pids_limit away"},
		{"stop_grace_period: 10s", "stop_grace_period: 0s", "out of the range"},
		{"stop_grace_period: 10s", "stop_grace_period: 9999h", "out of the range"},
		{"interval: 5s", "interval: 1ms", "out of the range"},
		{"restart: always", `restart: "no"`, "no longer starts by itself"},
	} {
		if p, err := e.with(c[0], c[1]); err != nil || p.Free || !strings.Contains(strings.Join(p.Why, "; "), c[2]) {
			t.Errorf("%s -> %s: %+v %v", c[0], c[1], p, err)
		}
	}
}

// Only the app of this container is brought up: the other one's change would be
// written and never applied.
func TestEditOfAnotherService(t *testing.T) {
	e := newEditing(t)
	if _, err := e.with("mem_limit: 50m", "mem_limit: 60m"); err == nil || !strings.Contains(err.Error(), "service db") {
		t.Errorf("%v", err)
	}
}

// What was approved had to do with another file, and that one changed.
func TestEditApprovedIsWhatIsApplied(t *testing.T) {
	e := newEditing(t)
	base := write(t, e.dir+"/base.yaml", "services:\n  base:\n    image: example/app:1\n")
	compose := "services:\n  app:\n    extends: {file: base.yaml, service: base}\n    ports: [\"8080:80\"]\n"
	write(t, e.file, compose)
	p, err := e.with("8080:80", "8081:80")
	if err != nil {
		t.Fatal(err)
	}
	write(t, base, "services:\n  base:\n    image: example/app:1\n    privileged: true\n")
	for _, state := range []string{p.State, ""} {
		err = ask(t, e.a, "edit.apply", agentproto.EditArgs{ID: "e1", Container: "app", Path: e.file, Old: "8080:80", New: "8081:80", Version: p.Version, Approved: true, State: state}, nil)
		if err == nil || e.content(e.file) != compose {
			t.Errorf("%q: %v", state, err)
		}
	}
}

// The app was created with .env.prod alone.
func TestEditUsesItsEnvFile(t *testing.T) {
	e := newEditing(t)
	prod := write(t, e.dir+"/.env.prod", "TZ=Europe/Paris\n")
	e.d.inspect["Config"].(map[string]any)["Labels"].(map[string]string)["com.docker.compose.project.environment_file"] = prod
	if err := e.apply("e1", e.file, "24m", "96m", false); err != nil {
		t.Fatal(err)
	}
	if err := ask(t, e.a, "edit.up", agentproto.EditIDArgs{ID: "e1"}, nil); err != nil {
		t.Fatal(err)
	}
	if ran := e.d.ran[0]; !strings.Contains(ran, "--env-file "+prod) || strings.Contains(ran, "--env-file "+e.dir+"/.env ") {
		t.Error(ran)
	}
}

// The hub gave the change up before the machine got to it.
func TestEditRestoredBeforeWritten(t *testing.T) {
	e := newEditing(t)
	if err := ask(t, e.a, "edit.restore", agentproto.EditIDArgs{ID: "e1"}, nil); err == nil || !strings.HasPrefix(err.Error(), agentproto.NoEdit) {
		t.Fatal(err)
	}
	if err := e.apply("e1", e.file, "24m", "96m", false); err == nil || e.content(e.file) != editCompose {
		t.Errorf("written: %v", err)
	}
}

// The files a compose file names: only local ones, inside compose.roots.
func TestEditNamesFiles(t *testing.T) {
	e := newEditing(t)
	outside := write(t, filepath.Dir(filepath.Dir(e.dir))+"/other/conf.yaml", "services: {}\n")
	write(t, e.dir+"/in.yaml", "services: {}\n")
	write(t, e.dir+"/nested.yaml", "include: ["+outside+"]\n")
	write(t, e.dir+"/ok.env", "A=1\n")
	os.Symlink(outside, e.dir+"/link.yaml")
	if err := unix.Mkfifo(e.dir+"/pipe", 0o600); err != nil {
		t.Fatal(err)
	}
	top := func(s string) (string, string) { return "services:\n  app:", s + "\nservices:\n  app:" }
	app := func(s string) (string, string) { return "    ports:", "    " + s + "\n    ports:" }
	for _, c := range []struct {
		where func(string) (string, string)
		line  string
		ok    bool
	}{
		{top, "include: [in.yaml]", true},
		{app, "env_file: ok.env", true},
		{app, "env_file: [{path: ./ok.env, required: false}]", true},
		{top, "include: [https://example.com/x.git]", false},
		{top, "include: [git@example.com:x/y.git]", false},
		{top, "include: [oci://example.com/x]", false},
		{top, "include: [{path: [in.yaml, 'https://example.com/${DB}.git']}]", false},
		{top, "include: [{path: in.yaml, env_file: " + outside + "}]", false},
		{top, "include: [nested.yaml]", false},
		{top, "include: [link.yaml]", false},
		{top, "include: [" + outside + "]", false},
		{top, "configs: {a: {file: " + outside + "}}", false},
		{app, "env_file: " + outside, false},
		{app, "env_file: ../../other/conf.yaml", false},
		{app, "env_file: pipe", false},
		{app, "env_file: /dev/zero", false},
		{app, "env_file: ${DB}", false},
		{app, "env_file: ~/x", false},
		{app, "env_file: missing.env", false},
		{app, "label_file: " + outside, false},
		{app, "extends: {file: " + outside + ", service: a}", false},
	} {
		old, new := c.where(c.line)
		p, err := e.with(old, new)
		if (err == nil) != c.ok || c.ok && p.Free {
			t.Errorf("%s: %+v %v", c.line, p, err)
		}
	}
	// What the file already named stays.
	write(t, e.file, strings.Replace(editCompose, "    ports:", "    env_file: "+outside+"\n    ports:", 1))
	if _, err := e.with("24m", "96m"); err != nil {
		t.Error(err)
	}
}

func (e *editing) with(old, new string) (agentproto.EditPreview, error) {
	return e.preview(e.file, old, new)
}

func TestEditWithExtendsAndSeveralFiles(t *testing.T) {
	e := newEditing(t)
	write(t, e.dir+"/base.yaml", "services:\n  tpl:\n    privileged: true\n    mem_limit: 5m\n")
	p, err := e.with(`restart: "no"`, "restart: \"no\"\n    extends: {file: base.yaml, service: tpl}")
	if err != nil || p.Free || !slices.Contains(p.Keys, "services.app.privileged") {
		t.Errorf("extends: %+v %v", p, err)
	}

	// The second file is the one that changes, and the first keeps its own.
	e = newEditing(t)
	over := write(t, e.dir+"/compose.override.yaml", "services:\n  app:\n    mem_limit: 30m\n")
	l := e.d.inspect["Config"].(map[string]any)["Labels"].(map[string]string)
	l[projectLabel+"config_files"] = e.file + "," + over
	if p, err := e.preview(over, "30m", "40m"); err != nil || !p.Free {
		t.Errorf("%+v %v", p, err)
	}
	if p, err := e.preview(over, "mem_limit: 30m", "mem_limit: 30m\n    user: root"); err != nil || p.Free {
		t.Errorf("%+v %v", p, err)
	}
	// Overridden: the text says one thing and the project another.
	if p, err := e.preview(e.file, "24m", "96m"); err != nil || !p.Free || !slices.Equal(p.Keys, []string{"services.app.mem_limit"}) {
		t.Errorf("%+v %v", p, err)
	}
}

func TestEditStateOfTheApp(t *testing.T) {
	for _, c := range []struct {
		name, why string
		do        func(e *editing)
	}{
		{"a pending change of a person", "not running with these files", func(e *editing) { e.d.hash = "h2" }},
		{"another image under the tag", "also updates it", func(e *editing) { e.d.image = "sha256:bbb" }},
		{"others on its network", "use its network", func(e *editing) {
			write(e.T, e.file, editCompose+"  side:\n    image: x\n    network_mode: service:app\n")
		}},
	} {
		e := newEditing(t)
		c.do(e)
		if p, err := e.with("24m", "96m"); err != nil || p.Free || !strings.Contains(strings.Join(p.Why, "\n"), c.why) {
			t.Errorf("%s: %+v %v", c.name, p, err)
		}
	}
}

func TestEditRefuses(t *testing.T) {
	e := newEditing(t)
	outside := write(t, filepath.Dir(filepath.Dir(e.dir))+"/other/conf.yaml", "a: 1\n")
	for _, c := range []struct{ name, path, old, new, err string }{
		{"a file of nobody", outside, "a: 1", "a: 2", "not among the files"},
		{"no path", "compose.yaml", "a", "b", "invalid path"},
		{"a value docker compose rejects", e.file, "24m", "a lot", "does not accept"},
		{"a secret", e.file, "DB_PASSWORD: " + redact.Masked, "DB_PASSWORD: x", "hidden"},
	} {
		_, err := e.preview(c.path, c.old, c.new)
		if err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: %v", c.name, err)
		} else if strings.Contains(err.Error(), "hunter") {
			t.Errorf("%s: the error tells a secret: %v", c.name, err)
		}
	}
	// A mounted folder outside compose.roots can be read, not changed.
	e.d.inspect["Mounts"] = []any{map[string]any{"Type": "bind", "Source": filepath.Dir(outside)}}
	if _, err := e.preview(outside, "a: 1", "a: 2"); err == nil || !strings.Contains(err.Error(), "outside compose.roots") {
		t.Errorf("%v", err)
	}
	// A link that leaves the app, as its file or as its folder.
	link := filepath.Join(e.dir, "data/link.yaml")
	os.Symlink(outside, link)
	os.Symlink(filepath.Dir(outside), filepath.Join(e.dir, "data/linked"))
	e.d.inspect["Mounts"] = []any{map[string]any{"Type": "bind", "Source": e.dir + "/data"}}
	for _, p := range []string{link, e.dir + "/data/linked/conf.yaml"} {
		if _, err := e.preview(p, "a: 1", "a: 2"); err == nil {
			t.Errorf("%s was followed", p)
		}
	}
	os.Remove(e.file)
	os.Symlink(outside, e.file)
	if _, err := e.preview(e.file, "a: 1", "a: 2"); err == nil {
		t.Error("a compose file that is a link out of the app")
	}
	if e.content(outside) != "a: 1\n" {
		t.Error("written outside")
	}
	// Two names for one file.
	e = newEditing(t)
	os.Link(e.file, e.dir+"/twin.yaml")
	if _, err := e.with("24m", "96m"); err == nil || !strings.Contains(err.Error(), "hard link") {
		t.Errorf("%v", err)
	}
}

func TestEditApplyAndRestore(t *testing.T) {
	e := newEditing(t)
	os.Chmod(e.file, 0o640)
	if err := unix.Setxattr(e.file, "user.note", []byte("kept"), 0); err != nil {
		t.Logf("no extended attributes here: %v", err)
	}
	var before, after unix.Stat_t
	unix.Stat(e.file, &before)
	same := func(what string) {
		t.Helper()
		unix.Stat(e.file, &after)
		v := make([]byte, 16)
		n, _ := unix.Getxattr(e.file, "user.note", v)
		if after.Mode != before.Mode || after.Uid != before.Uid || after.Gid != before.Gid || n > 0 && string(v[:n]) != "kept" {
			t.Errorf("%s: %+v %+v %q", what, before, after, v[:max(n, 0)])
		}
		e.noLitter()
	}
	if err := e.apply("e1", e.file, "24m", "96m", false); err != nil {
		t.Fatal(err)
	}
	same("written")
	if want := strings.Replace(editCompose, "24m", "96m", 1); e.content(e.file) != want {
		t.Errorf("%s", e.content(e.file))
	}
	if err := ask(t, e.a, "edit.up", agentproto.EditIDArgs{ID: "e1"}, nil); err != nil {
		t.Fatal(err)
	}
	if want := "compose -p home --project-directory " + e.dir + " -f " + e.file + " up -d --no-deps --no-build --pull never app"; !slices.Equal(e.d.ran, []string{want}) {
		t.Errorf("%q", e.d.ran)
	}
	for i, want := range []bool{true, false} { // the second time there is nothing to do
		var r agentproto.EditRestored
		if err := ask(t, e.a, "edit.restore", agentproto.EditIDArgs{ID: "e1"}, &r); err != nil || r.Changed != want {
			t.Errorf("%d: %+v %v", i, r, err)
		}
		if e.content(e.file) != editCompose {
			t.Error("not put back")
		}
	}
	same("put back")
	if err := e.apply("e1", e.file, "24m", "96m", false); err == nil {
		t.Error("an id twice loses the first copy")
	}
	if err := ask(t, e.a, "edit.restore", agentproto.EditIDArgs{ID: "e9"}, nil); err == nil || !strings.HasPrefix(err.Error(), agentproto.NoEdit) {
		t.Errorf("%v", err)
	}
	// What docker says when it fails has no secrets.
	e.d.fail = "bad: hunter22"
	if err := ask(t, e.a, "edit.up", agentproto.EditIDArgs{ID: "e1"}, nil); err == nil || strings.Contains(err.Error(), "hunter") {
		t.Errorf("%v", err)
	}
}

func TestEditConfigFile(t *testing.T) {
	e := newEditing(t)
	p := e.dir + "/data/app.yaml"
	if v, err := e.preview(p, "8o80", "8080"); err != nil || v.Free || v.Kind != "config" {
		t.Fatalf("%+v %v", v, err)
	}
	if err := e.apply("c1", p, "8o80", "8080", true); err != nil {
		t.Fatal(err)
	}
	if got := e.content(p); got != "port: 8080\npassword: hunter22\n" {
		t.Errorf("%q", got)
	}
	if err := ask(t, e.a, "edit.up", agentproto.EditIDArgs{ID: "c1"}, nil); err != nil || !strings.HasSuffix(e.d.ran[0], " restart app") {
		t.Errorf("%v %q", err, e.d.ran)
	}
	if err := e.apply("c2", e.dir+"/.env", "TZ="+redact.Masked, "TZ="+redact.Masked+"\nPORT=1", true); err != nil {
		t.Fatal(err)
	}
	if got := e.content(e.dir + "/.env"); got != "TZ=UTC\nPORT=1\nDB=hunter22\n" {
		t.Errorf("%q", got)
	}
}

func TestEditFileChangedMeanwhile(t *testing.T) {
	e := newEditing(t)
	p, err := e.with("24m", "96m")
	if err != nil {
		t.Fatal(err)
	}
	mine := strings.Replace(editCompose, "example/db:1", "example/db:2", 1)
	os.WriteFile(e.file, []byte(mine), 0o644)
	err = ask(t, e.a, "edit.apply", agentproto.EditArgs{ID: "e1", Container: "app", Path: e.file, Old: "24m", New: "96m", Version: p.Version, Approved: true}, nil)
	if err == nil || err.Error() != errEdited.Error() || e.content(e.file) != mine {
		t.Errorf("%v", err)
	}
	// At the last moment.
	if err := replaceFile(e.file, "e1", []byte("x"), p.Version); !errors.Is(err, errEdited) || e.content(e.file) != mine {
		t.Errorf("%v", err)
	}
	e.noLitter()
	// And after it was written: neither put back nor brought up.
	if err := e.apply("e2", e.file, "24m", "96m", false); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(e.file, []byte(mine+"# a person\n"), 0o644)
	for _, c := range []string{"edit.restore", "edit.up"} {
		if err := ask(t, e.a, c, agentproto.EditIDArgs{ID: "e2"}, nil); err == nil || !strings.Contains(err.Error(), "has changed since") {
			t.Errorf("%s: %v", c, err)
		}
	}
	if e.content(e.file) != mine+"# a person\n" || len(e.d.ran) > 0 {
		t.Error("a person's change was lost")
	}
}

// The machine goes off at any point: the file is whole, and restoring works.
func TestEditCutShort(t *testing.T) {
	e := newEditing(t)
	if err := e.apply("e1", e.file, "24m", "96m", false); err != nil {
		t.Fatal(err)
	}
	// Before the new file took its place: the copy is there and so is the temporary.
	os.WriteFile(e.file, []byte(editCompose), 0o644)
	write(t, filepath.Join(e.dir, tempName("e1")), "serv")
	var r agentproto.EditRestored
	if err := ask(t, e.a, "edit.restore", agentproto.EditIDArgs{ID: "e1"}, &r); err != nil || r.Changed || e.content(e.file) != editCompose {
		t.Errorf("%+v %v", r, err)
	}
	e.noLitter()
	// Before the copy was complete: nothing had been written.
	os.Remove(filepath.Join(e.a.editDir("e1"), "manifest.json"))
	if err := ask(t, e.a, "edit.restore", agentproto.EditIDArgs{ID: "e1"}, nil); err == nil || !strings.HasPrefix(err.Error(), agentproto.NoEdit) {
		t.Errorf("%v", err)
	}
}

// Docker Compose reads something else once the file is in place.
func TestEditUnexpectedOnceWritten(t *testing.T) {
	e := newEditing(t)
	p, err := e.with("24m", "96m")
	if err != nil {
		t.Fatal(err)
	}
	e.a.runDocker = func(ctx context.Context, stdin []byte, args ...string) ([]byte, []byte, error) {
		b, m, err := e.d.run(ctx, stdin, args...)
		if len(stdin) == 0 && strings.Contains(e.content(e.file), "96m") {
			b = []byte(strings.Replace(string(b), "example/db:1", "example/db:9", 1))
		}
		return b, m, err
	}
	err = ask(t, e.a, "edit.apply", agentproto.EditArgs{ID: "e1", Container: "app", Path: e.file, Old: "24m", New: "96m", Version: p.Version}, nil)
	if err == nil || !strings.Contains(err.Error(), "The file is as it was") || e.content(e.file) != editCompose {
		t.Errorf("%v", err)
	}
}

func TestEditKeepsTheOwnerOrRefuses(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can keep any owner")
	}
	groups, _ := os.Getgroups()
	e := newEditing(t)
	i := slices.IndexFunc(groups, func(g int) bool { return g != os.Getgid() })
	if i >= 0 && os.Chown(e.file, -1, groups[i]) == nil {
		if err := e.apply("e1", e.file, "24m", "96m", false); err != nil {
			t.Fatal(err)
		}
		var st unix.Stat_t
		if unix.Stat(e.file, &st); int(st.Gid) != groups[i] {
			t.Errorf("group %d", st.Gid)
		}
	}
	os.Chmod(e.dir, 0o555)
	defer os.Chmod(e.dir, 0o755)
	if _, err := e.with("App", "Other"); err == nil || !strings.Contains(err.Error(), "keeping its owner") {
		t.Errorf("%v", err)
	}
}

func TestPruneEdits(t *testing.T) {
	e := newEditing(t)
	if err := e.apply("e1", e.file, "24m", "96m", false); err != nil {
		t.Fatal(err)
	}
	e.a.pruneEdits(time.Now())
	if _, err := os.Stat(e.a.editDir("e1")); err != nil {
		t.Fatal(err)
	}
	late := time.Now().Add(keepEdits + time.Hour)
	e.a.pruneEdits(late)
	if err := ask(t, e.a, "edit.end", agentproto.EditIDArgs{ID: "e1"}, nil); err != nil {
		t.Fatal(err)
	}
	// Someone undoes it, and the machine goes off meanwhile.
	if err := ask(t, e.a, "edit.restore", agentproto.EditIDArgs{ID: "e1"}, nil); err != nil {
		t.Fatalf("gone before the hub was done with it: %v", err)
	}
	e.a.pruneEdits(late)
	if _, err := os.Stat(e.a.editDir("e1")); err != nil {
		t.Fatal(err)
	}
	if err := ask(t, e.a, "edit.end", agentproto.EditIDArgs{ID: "e1"}, nil); err != nil {
		t.Fatal(err)
	}
	e.a.pruneEdits(late)
	if _, err := os.Stat(e.a.editDir("e1")); err == nil {
		t.Error("kept for ever")
	}
}

// The image that a person agreed to is the one that goes in.
func TestEditImageMovesAgain(t *testing.T) {
	e := newEditing(t)
	for id, path := range map[string]string{"e1": e.file, "e2": e.dir + "/.env"} {
		old, new := "TITLE: App", "TITLE: Other"
		if path != e.file {
			old, new = "TZ=", "NEW=1\nTZ="
		}
		e.d.image = "sha256:bbb"
		p, err := e.preview(path, old, new)
		if err != nil || !strings.Contains(strings.Join(p.Why, "\n"), "also updates it") {
			t.Fatalf("%v %v", p.Why, err)
		}
		e.d.image = "sha256:ccc"
		if err := ask(t, e.a, "edit.apply", agentproto.EditArgs{ID: id, Container: "app", Path: path, Old: old, New: new, Version: p.Version, Approved: true, State: p.State}, nil); err == nil {
			t.Errorf("%s: another image", path)
		}
	}
}

// Whatever file changes, the card names all that restarts.
func TestEditSaysWhoElse(t *testing.T) {
	e := newEditing(t)
	write(t, e.file, editCompose+"  side:\n    image: x\n    network_mode: service:app\n")
	for path, c := range map[string][2]string{"/.env": {"TZ=", "NEW=1\nTZ="}, "/data/app.yaml": {"port: 8o80", "port: 8080"}} {
		if p, err := e.preview(e.dir+path, c[0], c[1]); err != nil || !strings.Contains(strings.Join(p.Says(), "\n"), "side") {
			t.Errorf("%s: %v %v", path, p.Says(), err)
		}
	}
}

// Tags change what a setting is without being in what is read.
func TestEditTagNeedsAPerson(t *testing.T) {
	e := newEditing(t)
	if p, err := e.with("ports: [", "ports: !reset ["); err != nil || p.Free {
		t.Errorf("%+v %v", p, err)
	}
	if p, err := e.with("    restart: \"no\"\n    ports: [", "    restart: always\n    ports: !reset ["); err != nil || p.Free {
		t.Errorf("%+v %v", p, err)
	}
}

// filled replaces how Docker Compose reads the proposed text with the values of
// its variables.
func (e *editing) filled(fn func(ctx context.Context) error) {
	run := e.a.runDocker
	e.a.runDocker = func(ctx context.Context, stdin []byte, args ...string) ([]byte, []byte, error) {
		if line := strings.Join(args, " "); strings.Contains(line, "-f - config --format") {
			if err := fn(ctx); err != nil {
				return nil, nil, err
			}
		}
		return run(ctx, stdin, args...)
	}
}

func lasts(d time.Duration, err error) func(context.Context) error {
	return func(ctx context.Context) error {
		select {
		case <-time.After(d):
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// What a variable holds decides how long Compose takes and whether it fails:
// neither is seen in the answer nor in when it comes.
func TestEditAnswersAtTheSameTime(t *testing.T) {
	for name, fn := range map[string]func(context.Context) error{
		"valid":     lasts(0, nil),
		"not valid": lasts(0, errors.New("exit status 1")),
		"slow":      lasts(6*time.Second, nil),
		"deaf":      func(context.Context) error { time.Sleep(6 * time.Second); return nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEditing(t)
			e.filled(fn)
			old, new := "    restart: \"no\"\n", "    restart: \"no\"\n    expose: [\"${PIN}-9\"]\n"
			start := time.Now()
			p, err := e.preview(e.file, old, new)
			if d := time.Since(start); d < blindAnswer || d > blindAnswer+800*time.Millisecond {
				t.Errorf("it took %v", d)
			}
			if err != nil || p.Free || !slices.Equal(p.Keys, []string{"services.app.expose"}) || p.State == "" {
				t.Fatalf("%+v %v", p, err)
			}
			q := agentproto.EditArgs{ID: "e1", Container: "app", Path: e.file, Old: old, New: new, Version: p.Version, State: p.State}
			start = time.Now()
			if err := ask(t, e.a, "edit.apply", q, nil); err == nil || !strings.Contains(err.Error(), "needs_person") || time.Since(start) > time.Second {
				t.Errorf("nobody approved it: %v in %v", err, time.Since(start))
			}
			// The hub looks again before it applies, and does not wait then.
			q.Approved = true
			var again agentproto.EditPreview
			if err := ask(t, e.a, "edit.preview", q, &again); err != nil || again.State != p.State {
				t.Errorf("what was approved is taken for something else: %v", err)
			}
			err = ask(t, e.a, "edit.apply", q, nil)
			if bad := name == "not valid"; bad != (err != nil) || bad && !strings.Contains(err.Error(), "does not accept") {
				t.Errorf("applied: %v", err)
			}
		})
	}
}

// Which profiles are on is in a variable: that Compose fails is not told then.
func TestEditProfilesAreAVariable(t *testing.T) {
	t.Parallel()
	e := newEditing(t)
	e.filled(lasts(0, errors.New("exit status 1")))
	if _, err := e.preview(e.file, "    restart: \"no\"\n", "    restart: \"no\"\n    profiles: [night]\n"); err != nil {
		t.Error(err)
	}
	if _, err := e.preview(e.file, "24m", "96m"); err == nil || !strings.Contains(err.Error(), "does not accept") {
		t.Errorf("without any: %v", err)
	}
}

func TestEditExtensionWithAVariable(t *testing.T) {
	t.Parallel()
	e := newEditing(t)
	old := "x-limits: &limits\n  mem_limit: 24m\n"
	if p, err := e.preview(e.file, old, "x-a: ${HOME_NAME:?}\n"+strings.Replace(old, "24m", "96m", 1)); err != nil || p.Free {
		t.Errorf("%+v %v", p, err)
	}
}

func TestEditIncludeWithOtherVariables(t *testing.T) {
	inc := "include:\n  - path: inc.yaml\n    env_file: a.env\n"
	e := newEditing(t)
	write(t, e.dir+"/inc.yaml", "services: {}\n")
	write(t, e.dir+"/a.env", "A=1\n")
	write(t, e.dir+"/b.env", "A=2\n")
	write(t, e.file, inc+editCompose)
	p, err := e.preview(e.file, "a.env", "b.env")
	if err != nil || !strings.Contains(strings.Join(p.Why, "; "), "an include changes") {
		t.Errorf("%q %v", p.Why, err)
	}
	if p, err = e.preview(e.file, "24m", "96m"); err != nil || !p.Free {
		t.Errorf("with the include as it was: %q %v", p.Why, err)
	}
}

// The image behind a tag is part of what is approved, also when there is
// nothing to compare with and when the change is the image.
func TestEditImageIsApproved(t *testing.T) {
	for name, c := range map[string]struct{ file, old, new, tag string }{
		"broken file": {strings.Replace(editCompose, "24m", "a lot", 1), "a lot", "96m", "example/app:1"},
		"new image":   {editCompose, "example/app:1", "example/app:2", "example/app:2"},
	} {
		e := newEditing(t)
		write(t, e.file, c.file)
		id, run := "sha256:one", e.a.runDocker
		e.a.runDocker = func(ctx context.Context, stdin []byte, args ...string) ([]byte, []byte, error) {
			if args[0] == "image" && args[len(args)-1] == c.tag {
				return []byte(id + "\n"), nil, nil
			}
			return run(ctx, stdin, args...)
		}
		p, err := e.preview(e.file, c.old, c.new)
		if err != nil {
			t.Fatal(name, err)
		}
		id = "sha256:two"
		q := agentproto.EditArgs{ID: "e1", Container: "app", Path: e.file, Old: c.old, New: c.new, Version: p.Version, Approved: true, State: p.State}
		if err := ask(t, e.a, "edit.apply", q, nil); err == nil || !strings.Contains(err.Error(), "no longer what was approved") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestEditVariableInThePathOfAnInclude(t *testing.T) {
	for _, c := range []string{
		"include: [\"${SUB}/inc.yaml\"]\n" + editCompose,
		strings.Replace(editCompose, "    image: example/db:1\n", "    extends: {file: \"${SUB}/inc.yaml\", service: x}\n", 1),
	} {
		e := newEditing(t)
		write(t, e.file, c)
		run := e.a.runDocker
		e.a.runDocker = func(ctx context.Context, stdin []byte, args ...string) ([]byte, []byte, error) {
			if slices.Contains(args, "--no-interpolate") {
				return nil, []byte("open ${SUB}/inc.yaml: no such file or directory"), errors.New("exit status 1")
			}
			return run(ctx, stdin, args...)
		}
		if _, err := e.preview(e.file, "24m", "96m"); err == nil || !strings.Contains(err.Error(), "a variable in the path") {
			t.Errorf("%v", err)
		}
	}
}

func TestEditPortRanges(t *testing.T) {
	service := "    ports: [\"8080:80\"]\n"
	for new, ok := range map[string]bool{
		"    ports: [\"8000-8999:8000-8999/udp\"]\n":                         true,
		"    ports: [\"127.0.0.1::1-65535\"]\n":                              false,
		"    expose: [\"1-1001\"]\n":                                         false,
		"    ports: [{target: 80, published: \"2000-4000\"}]\n":              false,
		"    ports: [\"1000-1600:1000-1600\", \"2000-2600:2000-2600\"]\n":    false,
		"    ports: [\"8080:80\"]\n    labels: {a: \"192.0.2.1-1-65535\"}\n": true,
	} {
		e := newEditing(t)
		ran := false
		e.filled(func(context.Context) error { ran = true; return nil })
		_, err := e.preview(e.file, service, new)
		if ok != (err == nil) || !ok && (ran || !strings.Contains(err.Error(), "ports in ranges")) {
			t.Errorf("%s: %v", new, err)
		}
	}
	// One that was there does not stop another change.
	e := newEditing(t)
	write(t, e.file, strings.Replace(editCompose, "8080:80", "10000-20000:10000-20000/udp", 1))
	if _, err := e.preview(e.file, "24m", "96m"); err != nil {
		t.Error(err)
	}
}

// Told again that a change ended, the time its copy is kept does not start over.
func TestEditEndIsCountedOnce(t *testing.T) {
	e := newEditing(t)
	if err := e.apply("e1", e.file, "24m", "96m", true); err != nil {
		t.Fatal(err)
	}
	end := func(id string) {
		if err := ask(t, e.a, "edit.end", agentproto.EditIDArgs{ID: id}, nil); err != nil {
			t.Fatal(err)
		}
	}
	end("e1")
	end("e2") // not one of here
	mark := filepath.Join(e.a.editDir("e1"), "ended")
	was := time.Now().Add(-time.Hour).Truncate(time.Second)
	os.Chtimes(mark, was, was)
	end("e1")
	if st, err := os.Stat(mark); err != nil || !st.ModTime().Equal(was) {
		t.Errorf("%v", err)
	}
	if _, err := os.Stat(e.a.editDir("e2")); err == nil {
		t.Error("a folder for a change that is not of here")
	}
}

// docker runs Compose in another process, which ends with it.
func TestDockerIsCutWhole(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nsleep 20 &\nwait\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	a := &Agent{Cfg: &Config{}}
	a.Cfg.Compose.Docker = bin
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	a.docker(ctx, nil)
	if d := time.Since(start); d > time.Second {
		t.Errorf("it went on for %v", d)
	}
}
