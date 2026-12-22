package agent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/farravid/farranest/internal/agentproto"
)

// initRepo answers version, cat and init with the exit statuses given.
type initRepo struct {
	version string
	cat     []int // one per call, the last one repeats
	init    int
	says    string // what a failed command prints
	locks   []string
	subs    []string
}

func (f *initRepo) run(ctx context.Context, r resticRun) (bool, error) {
	sub := firstArg(r.Args)
	f.subs, f.locks = append(f.subs, sub), append(f.locks, r.Lock)
	exit := 0
	switch sub {
	case "version":
		os.WriteFile(r.Out, []byte(f.version), 0o600)
		if f.version == "missing" {
			exit = 203
		}
	case "cat":
		exit = f.cat[0]
		if len(f.cat) > 1 {
			f.cat = f.cat[1:]
		}
	case "init":
		exit = f.init
	}
	if exit != 0 {
		return false, &unitError{Err: errors.New("restic failed: Fatal: boom" + f.says), Exit: exit}
	}
	return true, nil
}

func TestResticInitOnlyWhenThereIsNone(t *testing.T) {
	const now = "restic 0.18.1 compiled with go1.25.1 on linux/amd64\n"
	for _, c := range []struct {
		name  string
		f     initRepo
		state string
		err   string
		inits bool
	}{
		{"none", initRepo{version: now, cat: []int{10, 0}}, agentproto.ResticCreated, "", true},
		{"exists", initRepo{version: now, cat: []int{0}}, agentproto.ResticExists, "", false},
		{"another password", initRepo{version: now, cat: []int{12}}, agentproto.ResticWrongKey, "", false},
		{"network or permissions", initRepo{version: now, cat: []int{1}}, "", "not certain", false},
		{"locked", initRepo{version: now, cat: []int{11}}, "", "not certain", false},
		{"killed", initRepo{version: now, cat: []int{-1}}, "", "not certain", false},
		{"old restic", initRepo{version: "restic 0.16.4 compiled with go1.21.6 on linux/amd64\n", cat: []int{10, 0}}, "", "/usr/bin/restic is restic 0.16, too old", false},
		{"no restic", initRepo{version: "missing", cat: []int{10, 0}}, "", "/usr/bin/restic is missing", false},
		{"no version", initRepo{version: "", cat: []int{10, 0}}, "", "did not say its version", false},
		{"init refuses", initRepo{version: now, cat: []int{10, 0}, init: 1}, "", "boom", true},
		{"cut short", initRepo{version: now, cat: []int{10, 0}, init: 1, says: ": repository already contains keys"}, "", "do not delete it", true},
		{"created but does not open", initRepo{version: now, cat: []int{10, 1}}, agentproto.ResticUnopened, "", true},
	} {
		cfg := &Config{}
		cfg.Tasks.Enabled = true
		rs := &Restic{Cfg: cfg, Dir: t.TempDir(), Run: c.f.run}
		res, err := rs.Init(context.Background(), agentproto.ResticArgs{Repo: agentproto.ResticRepo{URL: "/srv/repo", PasswordFile: "/etc/restic/pw"}})
		if res.State != c.state || (err == nil) != (c.err == "") || (err != nil && !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%s: %+v %v", c.name, res, err)
		}
		if got := strings.Contains(strings.Join(c.f.subs, " "), "init"); got != c.inits {
			t.Errorf("%s: ran %v", c.name, c.f.subs)
		}
	}
}

// realRestic runs the restic installed here, without systemd. It skips the
// test when there is none or it is too old.
func realRestic(t *testing.T) *Restic {
	t.Helper()
	bin, err := exec.LookPath("restic")
	if err != nil {
		t.Skip("no restic here")
	}
	v, err := exec.Command(bin, "version").Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := canInit(string(v)); err != nil {
		t.Skip(err)
	}
	cache := t.TempDir()
	cfg := &Config{}
	cfg.Tasks.Enabled = true
	return &Restic{Cfg: cfg, Dir: t.TempDir(), Run: func(ctx context.Context, r resticRun) (bool, error) {
		cmd := exec.CommandContext(ctx, bin, r.Args...)
		cmd.Env = append(append(os.Environ(), r.Env...), "RESTIC_CACHE_DIR="+cache)
		out, err := cmd.Output()
		os.WriteFile(r.Out, out, 0o600)
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return false, &unitError{Err: failureError("restic", ee.Stderr, out), Exit: ee.ExitCode()}
		}
		return err == nil, err
	}}
}

// tree is every file under dir with its content.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		out[p] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func same(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || v != w {
			return false
		}
	}
	return true
}

func TestResticInitReal(t *testing.T) {
	rs := realRestic(t)
	ctx := context.Background()
	dir := t.TempDir()
	write := func(name, s string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	pw, other, empty := write("pw", "correct horse\n"), write("other", "battery staple\n"), write("empty", "")
	url := filepath.Join(dir, "repo")
	do := func(url, pw string) (string, error) {
		res, err := rs.Init(ctx, agentproto.ResticArgs{Repo: agentproto.ResticRepo{URL: url, PasswordFile: pw}})
		return res.State, err
	}

	for name, p := range map[string]string{"empty": empty, "missing": filepath.Join(dir, "none")} {
		if st, err := do(url, p); err == nil {
			t.Fatalf("%s password file: %q", name, st)
		}
		if _, err := os.Stat(filepath.Join(url, "config")); err == nil {
			t.Fatalf("%s password file: a repository was created", name)
		}
	}
	if st, err := do(url, pw); err != nil || st != agentproto.ResticCreated {
		t.Fatalf("create: %q %v", st, err)
	}
	before := tree(t, url)
	if st, err := do(url, pw); err != nil || st != agentproto.ResticExists {
		t.Fatalf("again: %q %v", st, err)
	}
	if st, err := do(url, other); err != nil || st != agentproto.ResticWrongKey {
		t.Fatalf("another password: %q %v", st, err)
	}
	if !same(before, tree(t, url)) {
		t.Fatal("an existing repository was touched")
	}

	// A repository that lost its config still holds backups: restic says
	// there is none, and it must not be written over.
	if err := os.Remove(filepath.Join(url, "config")); err != nil {
		t.Fatal(err)
	}
	before = tree(t, url)
	if st, err := do(url, pw); err == nil || !strings.Contains(err.Error(), "do not delete it") {
		t.Fatalf("repository without config: %q %v", st, err)
	}
	if !same(before, tree(t, url)) {
		t.Fatal("a repository without config was written over")
	}

	if os.Getuid() != 0 {
		closed := filepath.Join(dir, "closed")
		os.Mkdir(closed, 0)
		defer os.Chmod(closed, 0o700)
		if st, err := do(filepath.Join(closed, "repo"), pw); err == nil || !strings.Contains(err.Error(), "not certain") {
			t.Fatalf("no permission: %q %v", st, err)
		}
	}
}

const testVersion = "restic 0.18.1 compiled with go1.25.1 on linux/amd64\n"

func initArgs(url string) agentproto.ResticArgs {
	return agentproto.ResticArgs{Repo: agentproto.ResticRepo{URL: url, PasswordFile: "/root/pw", Lock: "/run/lock/restic.lock"}}
}

// Creating runs restic as root: it needs tasks.enabled and a valid repository.
func TestResticInitRefusedBeforeRunning(t *testing.T) {
	f := &initRepo{version: testVersion, cat: []int{10, 0}}
	cfg := &Config{}
	rs := &Restic{Cfg: cfg, Dir: t.TempDir(), Run: f.run}
	if _, err := rs.Init(context.Background(), initArgs("/srv/repo")); !errors.Is(err, ErrResticOff) {
		t.Errorf("without tasks.enabled: %v", err)
	}
	cfg.Tasks.Enabled = true
	if _, err := rs.Init(context.Background(), initArgs("s3:bucket")); err == nil {
		t.Error("an unsupported repository was accepted")
	}
	if len(f.subs) != 0 {
		t.Fatalf("restic ran: %v", f.subs)
	}
}

// Only what opens the repository waits for its lock.
func TestResticInitVersionSkipsLock(t *testing.T) {
	f := &initRepo{version: testVersion, cat: []int{10, 0}}
	cfg := &Config{}
	cfg.Tasks.Enabled = true
	rs := &Restic{Cfg: cfg, Dir: t.TempDir(), Run: f.run}
	if _, err := rs.Init(context.Background(), initArgs("/srv/repo")); err != nil {
		t.Fatal(err)
	}
	const l = "/run/lock/restic.lock"
	if got, want := strings.Join(f.locks, " "), strings.Join([]string{"", l, l, l}, " "); got != want {
		t.Fatalf("%v ran with locks %q, want %q", f.subs, got, want)
	}
}

// Two people creating the same repository at once: one creates it, the other
// is told that it exists.
func TestResticInitOneAtATime(t *testing.T) {
	var mu sync.Mutex
	created, inits := false, 0
	first := make(chan struct{})
	var once sync.Once
	run := func(ctx context.Context, r resticRun) (bool, error) {
		switch firstArg(r.Args) {
		case "version":
			os.WriteFile(r.Out, []byte(testVersion), 0o600)
		case "cat":
			mu.Lock()
			there := created
			mu.Unlock()
			if !there {
				// Gives the other call time to look before this one creates it.
				once.Do(func() { close(first) })
				time.Sleep(100 * time.Millisecond)
				return false, &unitError{Err: errors.New("no repository"), Exit: exitNoRepo}
			}
		case "init":
			mu.Lock()
			created = true
			inits++
			mu.Unlock()
		}
		return true, nil
	}
	cfg := &Config{}
	cfg.Tasks.Enabled = true
	rs := &Restic{Cfg: cfg, Dir: t.TempDir(), Run: run}
	create := func(state chan<- string) {
		res, err := rs.Init(context.Background(), initArgs("/srv/repo"))
		if err != nil {
			t.Error(err)
		}
		state <- res.State
	}
	// One channel each: the second can report before the first one does.
	one, two := make(chan string, 1), make(chan string, 1)
	go create(one)
	<-first
	go create(two)
	a, b := <-one, <-two
	if inits != 1 || a != agentproto.ResticCreated || b != agentproto.ResticExists {
		t.Fatalf("restic init ran %d times: %q, %q", inits, a, b)
	}
}

type fakeUnit struct {
	dbus.BusObject
	props map[string]int32
}

func (u fakeUnit) GetProperty(name string) (dbus.Variant, error) {
	v, ok := u.props[strings.TrimPrefix(name, sd+".Service.")]
	if !ok {
		return dbus.Variant{}, errors.New("no such property")
	}
	return dbus.MakeVariant(v), nil
}

func TestExitStatus(t *testing.T) {
	for _, c := range []struct {
		name  string
		props map[string]int32
		want  int
	}{
		{"exited", map[string]int32{"ExecMainCode": 1, "ExecMainStatus": 10}, 10},
		// Signal 10 or 12 is not "no repository" nor "another password".
		{"killed", map[string]int32{"ExecMainCode": 2, "ExecMainStatus": 10}, -1},
		{"core dump", map[string]int32{"ExecMainCode": 3, "ExecMainStatus": 12}, -1},
		{"no code", map[string]int32{"ExecMainStatus": 10}, -1},
		{"no status", map[string]int32{"ExecMainCode": 1}, -1},
	} {
		if got := exitStatus(fakeUnit{props: c.props}); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}
