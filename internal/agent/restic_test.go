package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
)

func TestValidateRepo(t *testing.T) {
	ok := agentproto.ResticRepo{URL: "rclone:remote:backups/host", PasswordFile: "/root/.restic/pass",
		Options: []string{"rclone.connections=2"}, Lock: "/run/lock/restic-cloud.lock"}
	for _, c := range []struct {
		name string
		edit func(*agentproto.ResticRepo)
		ok   bool
	}{
		{"rclone", func(r *agentproto.ResticRepo) {}, true},
		{"sftp", func(r *agentproto.ResticRepo) { r.URL = "sftp:backup@192.168.1.2:/repo" }, true},
		{"local", func(r *agentproto.ResticRepo) { r.URL = "/var/lib/backup/repo" }, true},
		{"relative", func(r *agentproto.ResticRepo) { r.URL = "repo" }, false},
		{"dotdot", func(r *agentproto.ResticRepo) { r.URL = "rclone:cloud:backups/../other" }, false},
		{"rclone flags", func(r *agentproto.ResticRepo) { r.URL = "rclone:cloud:backups --config /tmp/x" }, false},
		{"s3", func(r *agentproto.ResticRepo) { r.URL = "s3:https://example.com/bucket" }, false},
		{"sftp without path", func(r *agentproto.ResticRepo) { r.URL = "sftp:u@h:repo" }, false},
		{"password relative", func(r *agentproto.ResticRepo) { r.PasswordFile = "pass" }, false},
		// sftp.command would let the hub run any program as root.
		{"sftp.command", func(r *agentproto.ResticRepo) { r.Options = []string{"sftp.command=sh -c id"} }, false},
		{"sftp.command of a backup box", func(r *agentproto.ResticRepo) {
			r.Options = []string{"sftp.command=ssh -i /root/.ssh/restic_ed25519 -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile=/root/.ssh/known_hosts_restic -o StrictHostKeyChecking=yes backup@192.168.1.2 -s sftp"}
		}, true},
		{"sftp.command with a proxy", func(r *agentproto.ResticRepo) {
			r.Options = []string{"sftp.command=ssh -o ProxyCommand=sh -i /root/.ssh/k -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile=/root/.ssh/kh -o StrictHostKeyChecking=yes u@h -s sftp"}
		}, false},
		{"sftp.command lax", func(r *agentproto.ResticRepo) {
			r.Options = []string{"sftp.command=ssh -i /root/.ssh/k -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile=/root/.ssh/kh -o StrictHostKeyChecking=no u@h -s sftp"}
		}, false},
		{"too many connections", func(r *agentproto.ResticRepo) { r.Options = []string{"rclone.connections=64"} }, false},
		{"lock outside /run/lock", func(r *agentproto.ResticRepo) { r.Lock = "/etc/passwd" }, false},
		{"no lock", func(r *agentproto.ResticRepo) { r.Lock = "" }, true},
	} {
		r := ok
		c.edit(&r)
		if err := ValidateRepo(r); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	for id, want := range map[string]bool{"a1ef2d3c": true, "a1ef2d3c30ad438d5d2cf8532ff9898771c31574b7c7bbc86a34f2a026d50802": true, "latest": false, "a1ef": false, "a1ef2d3c; rm": false} {
		if (validSnapshot(id) == nil) != want {
			t.Errorf("snapshot %q", id)
		}
	}
}

func read(t *testing.T, name string) []byte {
	b, err := os.ReadFile(filepath.Join("testdata", "restic", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseResticOutput(t *testing.T) {
	snaps, err := parseSnapshots(read(t, "snapshots.json"))
	if err != nil || len(snaps) != 2 {
		t.Fatalf("%d %v", len(snaps), err)
	}
	s := snaps[1]
	if s.ShortID != "a1ef2d3c" || s.Hostname != "atlas" || s.Tags[0] != "sys-config" || len(s.Paths) != 4 || s.Time != 1796082800527 {
		t.Fatalf("snapshot: %+v", s)
	}
	if m := s.Summary; m == nil || m.DataAdded != 96513204 || m.TotalFiles != 1168 || m.DurationMs != 23577 || m.FilesNew != 19 {
		t.Fatalf("summary: %+v", m)
	}
	st, err := parseStats(read(t, "stats.json"))
	if err != nil || st.TotalSize != 2281904417 || st.Snapshots != 28 || st.CompressionRatio < 1 {
		t.Fatalf("stats: %+v %v", st, err)
	}
	ls, err := parseLs(read(t, "ls-root.jsonl"), "/")
	if err != nil || len(ls) != 4 || ls[0].Path != "/etc" || ls[0].Type != "dir" {
		t.Fatalf("ls /: only the direct children, without the snapshot line: %+v %v", ls, err)
	}
	ls, _ = parseLs(read(t, "ls-root.jsonl"), "/etc")
	if len(ls) != 1 || ls[0].Size != 6 || ls[0].Name != "hostname" {
		t.Fatalf("ls /etc: %+v", ls)
	}
}

// fakeRun records what would run and writes canned output.
type fakeRun struct {
	runs   []resticRun
	out    map[string][]byte // by restic subcommand
	failOn string
	fail   error    // how failOn ends
	create []string // what a restore writes under its --target
}

func (f *fakeRun) run(ctx context.Context, r resticRun) (bool, error) {
	f.runs = append(f.runs, r)
	sub := firstArg(r.Args)
	os.WriteFile(r.Out, f.out[sub], 0o600)
	if sub == f.failOn {
		os.WriteFile(r.Err, []byte("Fatal: repository contains errors\n"), 0o600)
		return false, f.fail
	}
	if i := slices.Index(r.Args, "--target"); i >= 0 {
		for _, p := range f.create {
			dst := filepath.Join(r.Args[i+1], p)
			os.MkdirAll(filepath.Dir(dst), 0o755)
			os.WriteFile(dst, []byte("x"), 0o600)
		}
	}
	return true, nil
}

// systemd replaces ${NAME} in a unit's command line.
func TestUnitArgvKeepsDollars(t *testing.T) {
	r := resticRun{Argv: []string{"/bin/x", "/srv/${HOME}/a$b"}}
	if got := strings.Join(unitArgv(r), " "); got != "/bin/x /srv/$${HOME}/a$$b" {
		t.Errorf("argv %s", got)
	}
	if r.Argv[1] != "/srv/${HOME}/a$b" {
		t.Error("the caller's arguments changed")
	}
}

func TestResticCommands(t *testing.T) {
	cfg := &Config{}
	cfg.Tasks.Enabled = true
	f := &fakeRun{out: map[string][]byte{"snapshots": read(t, "snapshots.json"), "check": []byte("no errors were found\n")}}
	rs := &Restic{Cfg: cfg, Dir: t.TempDir(), Run: f.run}
	repo := agentproto.ResticRepo{URL: "rclone:remote:backups/host", PasswordFile: "/root/.restic/pass",
		Options: []string{"rclone.connections=2"}, Lock: "/run/lock/restic-cloud.lock"}
	ctx := context.Background()
	old := RestoreDir
	RestoreDir = t.TempDir()
	t.Cleanup(func() { RestoreDir = old })

	snaps, err := rs.Snapshots(ctx, agentproto.ResticArgs{Repo: repo})
	if err != nil || len(snaps) != 2 {
		t.Fatalf("%v %v", snaps, err)
	}
	r := f.runs[0]
	argv := strings.Join(unitArgv(r), " ")
	if argv != "/usr/bin/flock -w 900 -E 75 /run/lock/restic-cloud.lock /usr/bin/restic -o rclone.connections=2 snapshots --json --no-lock" {
		t.Fatalf("argv: %s", argv)
	}
	env := strings.Join(r.Env, " ")
	if !strings.Contains(env, "RESTIC_REPOSITORY=rclone:remote:backups/host") || !strings.Contains(env, "HOME=/root") || !strings.Contains(env, "RESTIC_PASSWORD_FILE=/root/.restic/pass") {
		t.Fatalf("env: %s", env)
	}
	if left, _ := os.ReadDir(rs.Dir); len(left) != 0 {
		t.Fatalf("output files left behind: %v", left)
	}

	// A check that finds problems answers OK=false; with Unlock, unlock goes first.
	f.failOn, f.fail = "check", &unitError{Err: errors.New("restic failed: Fatal: repository contains errors"), Exit: 1}
	c, err := rs.Check(ctx, agentproto.ResticArgs{Repo: repo, Unlock: true})
	if err != nil || c.OK || !c.Unlocked || !strings.Contains(c.Output, "repository contains errors") {
		t.Fatalf("check: %+v %v", c, err)
	}
	if n := len(f.runs); firstArg(f.runs[n-2].Args) != "unlock" || strings.Contains(strings.Join(f.runs[n-2].Args, " "), "remove-all") {
		t.Fatalf("unlock before check, only stale locks: %v", f.runs[n-2].Args)
	}

	// A check that could not look is an error, not a damaged repository.
	for _, fail := range []error{
		&unitError{Err: errors.New("repository is already locked"), Exit: 11},
		&unitError{Err: errors.New("wrong password"), Exit: exitWrongKey},
		&unitError{Err: errors.New("no output"), Exit: exitLockBusy},
		&unitError{Err: errors.New("killed"), Exit: -1},
		errors.New("could not start restic as root"),
	} {
		f.fail = fail
		if _, err := rs.Check(ctx, agentproto.ResticArgs{Repo: repo}); err == nil {
			t.Errorf("check that ended with %v: no error", fail)
		}
	}

	// Restore: only what is asked for, only into a new folder under RestoreDir.
	if _, err := rs.Restore(ctx, agentproto.ResticArgs{Repo: repo, Snapshot: "a1ef2d3c"}); err == nil {
		t.Fatal("a restore without include must be refused")
	}
	f.create = []string{"/etc/hostname"}
	res, err := rs.Restore(ctx, agentproto.ResticArgs{Repo: repo, Snapshot: "a1ef2d3c", Include: []string{"/etc/hostname"}})
	if err != nil || !strings.HasPrefix(res.Target, RestoreDir+"/") || !strings.HasSuffix(res.Target, "-a1ef2d3c") {
		t.Fatalf("restore: %+v %v", res, err)
	}
	last := strings.Join(f.runs[len(f.runs)-1].Args, " ")
	if !strings.Contains(last, "restore --no-lock a1ef2d3c --target "+res.Target+" --include /etc/hostname") {
		t.Fatalf("restore args: %s", last)
	}
	if _, err := rs.Restore(ctx, agentproto.ResticArgs{Repo: repo, Snapshot: "a1ef2d3c", Include: []string{"etc"}}); err == nil {
		t.Fatal("relative include must be refused")
	}

	// --include takes a pattern: a name is not one.
	f.create = []string{`/media/Film [1999]`, `/media/a*b?c\d`}
	res, err = rs.Restore(ctx, agentproto.ResticArgs{Repo: repo, Snapshot: "a1ef2d3c", Include: f.create})
	if err != nil {
		t.Fatalf("restore of odd names: %+v %v", res, err)
	}
	last = strings.Join(f.runs[len(f.runs)-1].Args, " ")
	if !strings.Contains(last, `--include /media/Film \[1999] --include /media/a\*b\?c\\d`) {
		t.Fatalf("restore args: %s", last)
	}
	f.create = []string{"/etc/hostname"}
	if _, err := rs.Restore(ctx, agentproto.ResticArgs{Repo: repo, Snapshot: "a1ef2d3c", Include: []string{"/etc/hostname", "/etc/gone"}}); err == nil || !strings.Contains(err.Error(), "/etc/gone") {
		t.Fatalf("a restore that brought nothing back for a path: %v", err)
	}

	// Without tasks.enabled nothing runs.
	cfg.Tasks.Enabled = false
	n := len(f.runs)
	if _, err := rs.Stats(ctx, agentproto.ResticArgs{Repo: repo}); !errors.Is(err, ErrResticOff) || len(f.runs) != n {
		t.Fatalf("tasks.enabled off: %v", err)
	}
}

func TestResticEnvGeneric(t *testing.T) {
	cfg := &Config{}
	cfg.Tasks.Enabled = true
	f := &fakeRun{out: map[string][]byte{"snapshots": read(t, "snapshots.json")}}
	rs := &Restic{Cfg: cfg, Dir: t.TempDir(), Run: f.run}
	repo := agentproto.ResticRepo{URL: "rclone:remote:backups/host", PasswordFile: "/root/.restic/pass"}
	if _, err := rs.Snapshots(context.Background(), agentproto.ResticArgs{Repo: repo}); err != nil {
		t.Fatal(err)
	}
	got := f.runs[0].Env
	want := []string{"RESTIC_REPOSITORY=rclone:remote:backups/host", "RESTIC_PASSWORD_FILE=/root/.restic/pass", "HOME=/root"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("env: %v, want %v", got, want)
	}
}
