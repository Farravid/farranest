package fleet

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/uptime"
)

// copyLab is a machine's folder with two real restic repositories.
type copyLab struct {
	t        *testing.T
	dir      string
	plan     *agentproto.BackupPlan
	src, dst agentproto.ResticRepo
}

// newCopyLab skips the test without restic. root and the systemd calls of the
// scripts are replaced: HOME is the lab's, systemctl writes what it was asked.
func newCopyLab(t *testing.T) *copyLab {
	t.Helper()
	t.Parallel() // each restic call takes half a second to open the key
	for _, bin := range []string{"bash", "restic", "flock", "ionice"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip("no " + bin + " here")
		}
	}
	l := &copyLab{t: t, dir: t.TempDir()}
	l.write("data/notes.txt", "first")
	l.write("bin/systemctl", "#!/bin/bash\necho \"$*\" >> "+l.path("started")+"\nexit ${SYSTEMCTL_RC:-0}\n")
	os.Chmod(l.path("bin/systemctl"), 0o755)
	for _, r := range []struct {
		repo *agentproto.ResticRepo
		name string
	}{{&l.src, "main"}, {&l.dst, "offsite"}} {
		l.write(r.name+".pw", "key of "+r.name+"\n")
		*r.repo = agentproto.ResticRepo{URL: l.path(r.name), PasswordFile: l.path(r.name + ".pw")}
	}
	l.plan = &agentproto.BackupPlan{Repo: 1, Tag: "docs", Paths: []string{l.path("data")}}
	l.restic(l.src, "init")
	l.restic(l.dst, "init")
	return l
}

func (l *copyLab) path(p string) string { return filepath.Join(l.dir, p) }

func (l *copyLab) write(p, s string) {
	l.t.Helper()
	os.MkdirAll(filepath.Dir(l.path(p)), 0o755)
	if err := os.WriteFile(l.path(p), []byte(s), 0o600); err != nil {
		l.t.Fatal(err)
	}
}

func (l *copyLab) env() []string {
	return append(os.Environ(), "PATH="+l.path("bin")+":"+os.Getenv("PATH"), "RESTIC_CACHE_DIR="+l.path("cache"))
}

func (l *copyLab) try(r agentproto.ResticRepo, args ...string) (string, error) {
	cmd := exec.Command("restic", append([]string{"-r", r.URL, "--password-file", r.PasswordFile}, args...)...)
	cmd.Env = l.env()
	out, err := cmd.Output()
	return string(out), err
}

func (l *copyLab) restic(r agentproto.ResticRepo, args ...string) string {
	l.t.Helper()
	out, err := l.try(r, args...)
	if err != nil {
		l.t.Fatalf("restic %v: %v", args, err)
	}
	return out
}

func (l *copyLab) run(script string, env ...string) (string, error) {
	return l.runAs("s.sh", script, env...)
}

// runAs is run for scripts that run at the same time, each in its own file.
func (l *copyLab) runAs(file, script string, env ...string) (string, error) {
	// The test isn't root: its locks and home are in the lab.
	script = strings.ReplaceAll(script, "/run/lock/", l.dir+"/")
	script = strings.ReplaceAll(script, "HOME=/root", "HOME="+l.dir)
	l.write(file, script)
	cmd := exec.Command("bash", l.path(file))
	cmd.Env = append(l.env(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (l *copyLab) backup() {
	l.t.Helper()
	if out, err := l.run(planScript(l.plan, l.src, copyLocks{})); err != nil {
		l.t.Fatalf("backup: %v\n%s", err, out)
	}
}

func (l *copyLab) copy() (string, error) {
	l.t.Helper()
	s, err := copyScript(l.plan, l.src, l.dst, 2)
	if err != nil {
		l.t.Fatal(err)
	}
	return l.run(s)
}

type snap struct {
	ID, Original string
	Tags         []string
	Time         time.Time
}

func (l *copyLab) snaps(r agentproto.ResticRepo) []snap {
	l.t.Helper()
	var out []snap
	if err := json.Unmarshal([]byte(l.restic(r, "snapshots", "--json")), &out); err != nil {
		l.t.Fatal(err)
	}
	return out
}

func TestCopyToSecondRepository(t *testing.T) {
	l := newCopyLab(t)
	l.backup()
	l.write("data/notes.txt", "second")
	l.backup()
	out, err := l.copy()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	src, dst := l.snaps(l.src), l.snaps(l.dst)
	if m := regexp.MustCompile(`(?m)^` + agentproto.CopiedLine + `(\S+)$`).FindStringSubmatch(out); m == nil {
		t.Fatalf("it does not say what it copied:\n%s", out)
	} else if at, err := time.Parse(time.RFC3339, m[1]); err != nil || !at.Equal(src[1].Time) {
		t.Fatalf("copied %s, want %s (%v)", m[1], src[1].Time, err)
	}
	if len(dst) != 2 || dst[1].Original != src[1].ID {
		t.Fatalf("both snapshots have to be there: %+v, from %+v", dst, src)
	}
	// The main repository is lost: the second one restores by itself.
	if err := os.RemoveAll(l.src.URL); err != nil {
		t.Fatal(err)
	}
	l.restic(l.dst, "restore", dst[1].ID, "--target", l.path("back"))
	if b, _ := os.ReadFile(filepath.Join(l.path("back"), l.path("data/notes.txt"))); string(b) != "second" {
		t.Fatalf("restored %q", b)
	}
	// And a copy from a repository that is gone fails and leaves it alone.
	if out, err := l.copy(); err == nil || !strings.Contains(out, "cannot open the plan's repository") {
		t.Fatalf("%v\n%s", err, out)
	}
	if n := len(l.snaps(l.dst)); n != 2 {
		t.Fatalf("%d snapshots left", n)
	}
}

func TestCopyAppliesRetentionOnlyToItsOwn(t *testing.T) {
	l := newCopyLab(t)
	l.plan.Keep = agentproto.BackupKeep{Daily: 2}
	host, _ := os.Hostname()
	old := func(r agentproto.ResticRepo, tag, host, day string) {
		l.restic(r, "backup", "--tag", tag, "--host", host, "--time", day+" 03:00:00", l.path("data"))
	}
	for _, day := range []string{"2026-01-01", "2026-01-02", "2026-01-03"} {
		old(l.dst, "docs", host, day)
		old(l.dst, "docs", "another-machine", day)
		old(l.dst, "photos", host, day)
	}
	old(l.src, "docs", host, "2026-01-04")
	if out, err := l.copy(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var days []string
	for _, s := range l.snaps(l.dst) {
		days = append(days, s.Tags[0]+" "+s.Time.Format("02"))
	}
	slices.Sort(days)
	want := "docs 01,docs 02,docs 03,docs 03,docs 04,photos 01,photos 02,photos 03"
	if got := strings.Join(days, ","); got != want {
		t.Fatalf("left %s\nwant %s", got, want)
	}
}

func TestCopyNeverCreatesNorTrusts(t *testing.T) {
	keep := func(l *copyLab) { l.plan.Keep = agentproto.BackupKeep{Daily: 1} }
	for name, c := range map[string]struct {
		setup func(l *copyLab)
		want  string
	}{
		"unmounted disk": {func(l *copyLab) { os.Rename(l.dst.URL, l.path("elsewhere")); os.Mkdir(l.dst.URL, 0o755) }, "cannot open"},
		// The read of config fails on a good repository: restic before 0.17
		// would write another key and config over it with init.
		"failed read":     {func(l *copyLab) { os.Rename(filepath.Join(l.dst.URL, "config"), l.path("config")) }, "cannot open"},
		"wrong password":  {func(l *copyLab) { l.write("offsite.pw", "another\n") }, "cannot open"},
		"no backup yet":   {func(l *copyLab) { l.plan.Tag = "never-run" }, "no snapshot tagged never-run"},
		"same repository": {func(l *copyLab) { l.dst = l.src }, "both are the same repository"},
		"damaged data": {func(l *copyLab) {
			// Older snapshots with a pack missing: the check has to stop the
			// retention from deleting any.
			for _, day := range []string{"2026-01-01", "2026-01-02"} {
				l.write("data/other.txt", day)
				l.restic(l.dst, "backup", "--tag", "docs", "--time", day+" 03:00:00", l.path("data"))
			}
			packs, _ := filepath.Glob(filepath.Join(l.dst.URL, "data", "*", "*"))
			os.Remove(packs[0])
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			l := newCopyLab(t)
			keep(l)
			l.backup()
			c.setup(l)
			var before string
			files := tree(t, l.dst.URL)
			if name == "damaged data" {
				before = l.restic(l.dst, "list", "snapshots")
			}
			out, err := l.copy()
			if err == nil || !strings.Contains(out, c.want) || strings.Contains(out, "retention") {
				t.Fatalf("%v\n%s", err, out)
			}
			switch name {
			case "unmounted disk":
				if fs, _ := os.ReadDir(l.dst.URL); len(fs) != 0 {
					t.Fatalf("something was created: %v", fs)
				}
			case "failed read", "wrong password":
				if !reflect.DeepEqual(files, tree(t, l.dst.URL)) {
					t.Fatal("the destination changed")
				}
			case "damaged data":
				after := l.restic(l.dst, "list", "snapshots")
				for _, id := range strings.Fields(before) {
					if !strings.Contains(after, id) {
						t.Fatalf("snapshot %s was deleted", id)
					}
				}
			}
		})
	}
}

// A lock left on the plan's repository would stop its next prune.
func TestCopyDoesNotLockThePlansRepository(t *testing.T) {
	l := newCopyLab(t)
	l.backup()
	locks := filepath.Join(l.src.URL, "locks")
	os.Chmod(locks, 0o500)
	defer os.Chmod(locks, 0o700)
	if out, err := l.copy(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// The backup starts its copies when it is checked, and it ends well even if
// they can't start; a backup that fails starts none.
func TestBackupStartsItsCopies(t *testing.T) {
	l := newCopyLab(t)
	s := planScript(l.plan, l.src, copyLocks{}, "copy-2-aaaaaaaa", "copy-3-aaaaaaaa")
	if out, err := l.run(s, "SYSTEMCTL_RC=1"); err != nil || !strings.Contains(out, "could not start the copy copy-2-aaaaaaaa") {
		t.Fatalf("%v\n%s", err, out)
	}
	got, _ := os.ReadFile(l.path("started"))
	if want := "start --no-block farranest-task-copy-2-aaaaaaaa.service\nstart --no-block farranest-task-copy-3-aaaaaaaa.service\n"; string(got) != want {
		t.Fatalf("started %q", got)
	}
	os.Remove(l.path("started"))
	l.plan.Required = []string{"/not/there"}
	if _, err := l.run(planScript(l.plan, l.src, copyLocks{}, "copy-2-aaaaaaaa")); err == nil {
		t.Fatal("a missing required file fails")
	}
	if _, err := os.Stat(l.path("started")); err == nil {
		t.Fatal("a failed backup was copied")
	}
}

func TestCopyScriptRemotes(t *testing.T) {
	rclone := agentproto.ResticRepo{URL: "rclone:remote:x", Options: []string{"rclone.connections=4"}, Lock: "/run/lock/b"}
	other := agentproto.ResticRepo{URL: "rclone:other:x", Options: []string{"rclone.connections=2"}, Lock: "/run/lock/a"}
	p := goldenPlan()
	s, err := copyScript(p, rclone, other, 7)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"R=(restic -o 'rclone.connections=2')\n", "exec 7>'/run/lock/farranest-repo-7.lock'\n", "exec 8>'/run/lock/a'\n",
		`watched "${R[@]}" copy --no-lock`} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	if strings.Contains(s, "/run/lock/b") {
		t.Error("a copy never holds the lock of the plan's repository")
	}
	if strings.Contains(s, "deletefile") || strings.Contains(s, " init") {
		t.Errorf("a copy never repairs nor creates:\n%s", s)
	}
	f := filepath.Join(t.TempDir(), "s.sh")
	os.WriteFile(f, []byte(s), 0o600)
	if bash, err := exec.LookPath("bash"); err == nil {
		if out, err := exec.Command(bash, "-n", f).CombinedOutput(); err != nil {
			t.Fatalf("bash -n: %v %s", err, out)
		}
	}
	// sftp.command would send both ends to the same host.
	plain := agentproto.ResticRepo{URL: "sftp:backup@198.51.100.7:/srv/restic"}
	if _, err := copyScript(p, goldenRepos["sftp"], plain, 7); err == nil {
		t.Error("two sftp repositories, one with its own command")
	}
	if _, err := copyScript(p, goldenRepos["local"], goldenRepos["sftp"], 7); err != nil {
		t.Error(err)
	}
	// An option of another kind of repository does nothing in its own, and
	// must not reach the other one.
	local := agentproto.ResticRepo{URL: "/srv/restic", Options: []string{"sftp.command=ssh other@198.51.100.9 -s sftp", "rclone.connections=1"}}
	for name, c := range map[string]struct {
		src, dst agentproto.ResticRepo
		want     []string
	}{
		"local to sftp":   {local, plain, nil},
		"sftp to local":   {plain, local, nil},
		"local to rclone": {local, rclone, rclone.Options},
		"both sftp":       {plain, plain, nil},
	} {
		if got, err := copyOptions(c.src, c.dst); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
}

func TestPlanWithCopies(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "mini", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "pl", LastSeen: c.now()})
	peer := &taskPeer{}
	f.AttachPeer(ctx, id, peer)
	f.connectSyncs.Wait() // landing late, it would count as a task sent again
	repo := func(name string) int64 {
		r, err := f.DB.ExecContext(ctx, `INSERT INTO backup_repos(machine_id,name,url,password_file,options,lock,created_by,created_at) VALUES(?,?,?,?,?,?,?,?)`,
			id, name, "/srv/"+name, "/root/"+name, "[]", "", "t", 1)
		if err != nil {
			t.Fatal(err)
		}
		n, _ := r.LastInsertId()
		return n
	}
	main, usb, cloud := repo("main"), repo("usb"), repo("cloud")
	plan := func(repo int64, tag string, to ...int64) *agentproto.BackupPlan {
		p := &agentproto.BackupPlan{Repo: repo, Tag: tag, Paths: []string{"/etc"}}
		for _, r := range to {
			p.CopyTo = append(p.CopyTo, agentproto.PlanCopy{Repo: r, Script: "rm -rf /"})
		}
		return p
	}
	def := func(name string, p *agentproto.BackupPlan) agentproto.TaskDef {
		return agentproto.TaskDef{Name: name, Title: "Backup of " + name, Kind: "backup", Schedule: "*-*-* 23:40", Enabled: true, Plan: p}
	}
	features := func(fs ...string) {
		f.mu.Lock()
		f.ms[id].features = fs
		f.mu.Unlock()
	}
	features()
	if _, err := f.CreateTask(ctx, id, def("docs", plan(main, "docs", usb)), "sam"); err == nil {
		t.Fatal("an agent without manual tasks can't have copies")
	}
	features(agentproto.FeatureTaskTriggers)
	for name, p := range map[string]*agentproto.BackupPlan{"itself": plan(main, "docs", main), "twice": plan(main, "docs", usb, usb), "unknown": plan(main, "docs", 99)} {
		if _, err := f.CreateTask(ctx, id, def("docs", p), "sam"); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	tk, err := f.CreateTask(ctx, id, def("docs", plan(main, "docs", usb, cloud)), "sam")
	if err != nil {
		t.Fatal(err)
	}
	sent := peer.last()
	if len(sent) != 3 || sent[1].Name != CopyTaskName("docs", usb) || sent[1].Title != "Backup of docs → usb" || sent[1].Schedule != "manual" ||
		!strings.Contains(sent[1].Script, "restic copy") || strings.Contains(sent[1].Script, "rm -rf") || !strings.Contains(sent[0].Script, sent[2].Name) {
		t.Fatalf("sent %+v", sent)
	}
	for _, d := range sent[1:] {
		if !taskName.MatchString(d.Name) || !copyName.MatchString(d.Name) {
			t.Errorf("name %q", d.Name)
		}
	}
	// Their snapshots would mix under one retention.
	for name, p := range map[string]*agentproto.BackupPlan{"copy over copy": plan(cloud, "docs"), "backup over copy": plan(cloud, "docs", main)} {
		if _, err := f.CreateTask(ctx, id, def("other", p), "sam"); err == nil || !strings.Contains(err.Error(), "same tag") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if err := f.DeleteRepo(ctx, cloud, "sam"); err == nil {
		t.Fatal("a repository that gets copies can't go")
	}

	// A refused copy shows in its plan, and is not sent again and again.
	peer.mu.Lock()
	peer.refuse = map[string]string{sent[2].Name: "no room"}
	peer.mu.Unlock()
	f.SyncTasks(ctx, id)
	if tk, _, _ = f.Task(ctx, tk.ID); !strings.Contains(tk.ApplyError, "→ cloud") || !strings.Contains(tk.ApplyError, "no room") {
		t.Fatalf("apply error %q", tk.ApplyError)
	}
	n := peer.count()
	f.syncTasksIfNeeded(ctx, id, agentproto.JobsReport{Jobs: []agentproto.Job{{Task: "docs"}, {Task: sent[1].Name}}})
	if peer.count() != n {
		t.Fatal("sent again")
	}

	// What each repository has.
	h := func(n int) int64 { return c.now().Add(time.Duration(n) * time.Hour).UnixMilli() }
	run := func(id string, from, to int64, res string) agentproto.JobRun {
		return agentproto.JobRun{ID: id, Start: from, End: to, Result: res}
	}
	copied := func(r agentproto.JobRun, backup int64) agentproto.JobRun {
		r.Copied = backup + 1000
		return r
	}
	f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: []agentproto.Job{
		{ID: "task:docs", Task: "docs", Kind: "backup", Schedule: "*-*-* 23:40", Runs: []agentproto.JobRun{run("a", h(-48), h(-47), "ok"), run("b", h(-24), h(-23), "ok")}},
		{ID: "task:" + sent[1].Name, Task: sent[1].Name, Kind: "backup", Schedule: "manual", Runs: []agentproto.JobRun{copied(run("a", h(-47), h(-46), "ok"), h(-48)), copied(run("b", h(-23), h(-22), "ok"), h(-24))}},
		{ID: "task:" + sent[2].Name, Task: sent[2].Name, Kind: "backup", Schedule: "manual", Runs: []agentproto.JobRun{copied(run("a", h(-47), h(-46), "ok"), h(-48)), run("b", h(-23), h(-22), "failed")}},
	}})
	jobs := f.Jobs("backup")
	if len(jobs) != 3 {
		t.Fatalf("%d jobs", len(jobs))
	}
	for _, j := range jobs {
		if len(j.Places) != 3 || j.TaskID != tk.ID || !j.Places[0].Primary || j.Places[0].GoodAt != h(-24) || j.Places[1].GoodAt != h(-24) || j.Places[2].GoodAt != h(-48) || j.Places[2].RepoName != "cloud" {
			t.Fatalf("%s: %+v", j.Title, j.Places)
		}
	}
}

// The monitor of a copy reads the runs of its plan while the daily pruning
// replaces them. Only go test -race sees it.
func TestProbeOfACopyWhilePruning(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "mini", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "pl", LastSeen: c.now()})
	f.AttachPeer(ctx, id, nil)
	f.Ingest(ctx, id, metricsAt(c.now(), 10))
	def, _ := json.Marshal(agentproto.TaskDef{Name: "docs", Kind: "backup", Plan: &agentproto.BackupPlan{Repo: 1, CopyTo: []agentproto.PlanCopy{{Repo: 2}}}})
	if _, err := f.DB.ExecContext(ctx, `INSERT INTO tasks(machine_id,name,def,version,updated_by,updated_at) VALUES(?,?,?,1,'t',1)`, id, "docs", string(def)); err != nil {
		t.Fatal(err)
	}
	start := c.now().Add(-time.Hour).UnixMilli()
	runs := []agentproto.JobRun{{ID: "a", Start: start, End: start + 1000, Result: "ok"}}
	copyTask := CopyTaskName("docs", 2)
	f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: []agentproto.Job{
		{ID: "task:docs", Task: "docs", Kind: "backup", Schedule: "*-*-* 23:40", Runs: runs},
		{ID: "task:" + copyTask, Task: copyTask, Kind: "backup", Schedule: "manual", Runs: runs},
	}})
	var cfg uptime.Config
	for _, j := range f.Jobs("backup") {
		if j.Task == copyTask {
			cfg = uptime.Config{MachineID: id, Target: strconv.FormatInt(j.ID, 10)}
		}
	}
	if o := f.probeJob(cfg); o.Outcome == uptime.OutcomeInconclusive {
		t.Fatalf("the job is not judged: %s", o.Message)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 50 {
			f.pruneJobs(ctx)
		}
	}()
	for range 50 {
		f.probeJob(cfg)
	}
	<-done
}

func TestCopyObservation(t *testing.T) {
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	h := func(n float64) int64 { return now.Add(time.Duration(n * float64(time.Hour))).UnixMilli() }
	run := func(from, to float64, res string) agentproto.JobRun {
		r := agentproto.JobRun{Start: h(from), Result: res}
		if res != "running" {
			r.End = h(to)
		}
		return r
	}
	// A copy that saw the snapshot made at that hour.
	cp := func(from, to float64, res string, made float64) agentproto.JobRun {
		r := run(from, to, res)
		r.Copied = h(made)
		return r
	}
	saved := now.AddDate(0, -1, 0)
	plan := []agentproto.JobRun{run(-33, -32, "ok"), run(-9, -8, "ok")}
	first, second := cp(-32, -31, "ok", -32.9), cp(-8, -7, "ok", -8.9)
	for name, c := range map[string]struct {
		copies []agentproto.JobRun
		saved  time.Time
		want   uptime.Outcome
		msg    string
	}{
		"copied":              {[]agentproto.JobRun{first, second}, saved, uptime.OutcomeOK, "Fine"},
		"failed":              {[]agentproto.JobRun{first, run(-8, -7, "failed")}, saved, uptime.OutcomeFail, "newest good backup is from 33 h ago"},
		"failed from day one": {[]agentproto.JobRun{run(-8, -7, "failed")}, saved, uptime.OutcomeFail, "no good backup yet"},
		"never started":       {[]agentproto.JobRun{first}, saved, uptime.OutcomeFail, "has not been copied"},
		"never ran":           {nil, saved, uptime.OutcomeFail, "no good one yet"},
		"plan just saved":     {nil, now.Add(-time.Hour), uptime.OutcomeOK, "when the next backup ends"},
		"copying":             {[]agentproto.JobRun{first, run(-8, 0, "running")}, saved, uptime.OutcomeOK, "Running"},
		// It started a minute before the backup ended and took the one before.
		"by hand, too soon": {[]agentproto.JobRun{first, cp(-8.02, -7.9, "ok", -32.9)}, saved, uptime.OutcomeFail, "newest good one is from 33 h ago"},
		"older agent":       {[]agentproto.JobRun{run(-8, -7, "ok")}, saved, uptime.OutcomeDegraded, "update the agent"},
		"older agent again": {[]agentproto.JobRun{second, run(-1, -0.9, "ok"), run(-0.5, 0, "running")}, saved, uptime.OutcomeDegraded, "update the agent"},
	} {
		o := copyObservation(agentproto.Job{Schedule: "manual", Runs: c.copies}, plan, c.saved, now, time.Time{})
		if o.Outcome != c.want || !strings.Contains(o.Message, c.msg) {
			t.Errorf("%s: %v %q", name, o.Outcome, o.Message)
		}
	}
}

// hold starts a restic that keeps a lock in the repository, as a copy under
// way does, until the returned function kills it and leaves the lock behind.
func (l *copyLab) hold(r agentproto.ResticRepo) (kill func()) {
	l.t.Helper()
	cmd := exec.Command("restic", "-r", r.URL, "--password-file", r.PasswordFile, "backup", "--stdin", "--tag", "held")
	cmd.Env = l.env()
	in, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		l.t.Fatal(err)
	}
	kill = sync.OnceFunc(func() { cmd.Process.Kill(); cmd.Wait(); in.Close() })
	l.t.Cleanup(kill)
	l.wait("restic's lock", func() bool { return l.locks(r) > 0 })
	return kill
}

// killedCheck leaves the exclusive lock of a check that was killed.
func (l *copyLab) killedCheck(r agentproto.ResticRepo) {
	l.t.Helper()
	l.wait("a lock left behind", func() bool {
		cmd := exec.Command("restic", "-r", r.URL, "--password-file", r.PasswordFile, "check", "--read-data")
		cmd.Env = l.env()
		if err := cmd.Start(); err != nil {
			l.t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { cmd.Wait(); close(done) }()
		for {
			select {
			case <-done:
				return false // it ended before it was killed
			default:
			}
			if l.locks(r) > 0 {
				cmd.Process.Kill()
				<-done
				return l.locks(r) > 0
			}
			time.Sleep(time.Millisecond)
		}
	})
}

func (l *copyLab) locks(r agentproto.ResticRepo) int {
	fs, _ := os.ReadDir(filepath.Join(r.URL, "locks"))
	return len(fs)
}

func (l *copyLab) wait(what string, ok func() bool) {
	l.t.Helper()
	for end := time.Now().Add(time.Minute); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			l.t.Fatalf("waiting for %s", what)
		}
	}
}

func (l *copyLab) exists(p string) bool { _, err := os.Stat(l.path(p)); return err == nil }

// A copy that was killed leaves its lock: the next one has to end well, and
// with its check and retention done.
func TestCopyAfterAKilledOne(t *testing.T) {
	l := newCopyLab(t)
	l.plan.Keep = agentproto.BackupKeep{Daily: 1}
	l.backup()
	kill := l.hold(l.dst)
	if out, err := l.copy(); err == nil || l.locks(l.dst) == 0 {
		t.Fatalf("the lock of a living process was removed: %v\n%s", err, out)
	}
	kill()
	if _, err := l.try(l.dst, "check"); err == nil {
		t.Fatal("the lock left behind should stop a check")
	}
	if out, err := l.copy(); err != nil || !strings.Contains(out, "retention") {
		t.Fatalf("%v\n%s", err, out)
	}
	// A check or a prune that was killed leaves one that stops the copy itself.
	l.killedCheck(l.dst)
	if out, err := l.copy(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// And a plan that backs up there finds it removed too.
	l.killedCheck(l.dst)
	l.plan.Tag = "own"
	if out, err := l.run(planScript(l.plan, l.dst, copyLocks{repo: 2})); err != nil || !strings.Contains(out, "retention") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// A backup into a repository that is receiving a copy is made; its retention
// and check wait for the copy, or stay for the next time.
func TestBackupDuringACopy(t *testing.T) {
	for name, lock := range map[string]bool{"without a lock": false, "with a lock": true} {
		t.Run(name, func(t *testing.T) {
			l := newCopyLab(t)
			l.plan.Keep = agentproto.BackupKeep{Daily: 1}
			l.backup()
			real, _ := exec.LookPath("restic")
			l.write("bin/restic", "#!/bin/bash\nif [[ \" $* \" == *\" copy \"* ]]; then touch "+l.path("copying")+
				"; until [ -e "+l.path("go")+" ]; do sleep 0.05; done; fi\nexec "+real+" \"$@\"\n")
			os.Chmod(l.path("bin/restic"), 0o755)
			locks := copyLocks{repo: 2}
			if lock {
				l.dst.Lock, l.src.Lock = l.path("dst.lock"), l.path("src.lock")
				locks.slow = []string{l.dst.Lock}
			}
			own := *l.plan
			own.Tag = "own"
			s, err := copyScript(l.plan, l.src, l.dst, 2)
			if err != nil {
				t.Fatal(err)
			}
			type result struct {
				out string
				err error
			}
			start := func(name, s string) chan result {
				ch := make(chan result, 1)
				go func() { out, err := l.runAs(name, s); ch <- result{out, err} }()
				return ch
			}
			// The waits are hours: here, seconds.
			copying := start("copy.sh", strings.ReplaceAll(s, "sleep 5", "sleep 0.1"))
			l.wait("the copy", func() bool { return l.exists("copying") })
			release := l.hold(l.dst) // what restic copy itself would hold
			plan := planScript(&own, l.dst, locks, "copy-9-aaaaaaaa")
			out, err := l.runAs("plan.sh", strings.NewReplacer("-w 1800 ", "-w 1 ", "-w 10800 ", "-w 5 ", "-w 3000 ", "-w 5 ").Replace(plan))
			if err != nil || !strings.Contains(out, "left for the next backup") || strings.Contains(out, "retention\n") || !l.exists("started") {
				t.Fatalf("%v\n%s", err, out)
			}
			if n := len(l.snaps(l.dst)); n != 1 {
				t.Fatalf("%d snapshots of the plan", n)
			}
			// The plan's own repository isn't held either.
			main := *l.plan
			main.Keep = agentproto.BackupKeep{} // it would delete what this stopped copy is about to take
			if out, err := l.runAs("src.sh", strings.ReplaceAll(planScript(&main, l.src, copyLocks{}), "-w 3000 ", "-w 1 ")); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}

			// Another run waits for the copy, which now needs what the plan has:
			// both have to end, with their maintenance done.
			waiting := start("plan2.sh", plan)
			l.wait("the second backup", func() bool {
				b, _ := l.try(l.dst, "snapshots", "--no-lock", "--json", "--tag", "own")
				return strings.Count(b, `"short_id"`) == 2
			})
			release()
			l.write("go", "")
			for what, ch := range map[string]chan result{"copy": copying, "backup": waiting} {
				select {
				case r := <-ch:
					if r.err != nil || !strings.Contains(r.out, "retention\n") || !strings.Contains(r.out, "check\n") {
						t.Fatalf("%s: %v\n%s", what, r.err, r.out)
					}
				case <-time.After(time.Minute):
					t.Fatalf("the %s never ended", what)
				}
			}
			l.restic(l.dst, "check")
		})
	}
}

// While a copy checks and cleans the repository a backup can't be written:
// it waits, and when that is not enough it says so.
func TestBackupWaitsForTheMaintenanceOfACopy(t *testing.T) {
	l := newCopyLab(t)
	f, err := os.Create(l.path("farranest-repo-2.lock"))
	if err == nil {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	s := planScript(l.plan, l.dst, copyLocks{repo: 2})
	if out, err := l.run(strings.ReplaceAll(s, "-w 10800 ", "-w 1 ")); err == nil || !strings.Contains(out, "has been checking this repository") {
		t.Fatalf("%v\n%s", err, out)
	}
	time.AfterFunc(time.Second, func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN) })
	if out, err := l.run(s); err != nil || !strings.Contains(out, "check\n") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// The agents run the saved script, so a plan from before its repository got
// copies has to be written again.
func TestAddingACopyRewritesThePlansItTouches(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "mini", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "pl", LastSeen: c.now()})
	peer := &taskPeer{}
	f.AttachPeer(ctx, id, peer)
	f.connectSyncs.Wait()
	f.mu.Lock()
	f.ms[id].features = []string{agentproto.FeatureTaskTriggers}
	f.mu.Unlock()
	repo := func(name, lock string) int64 {
		r, err := f.DB.ExecContext(ctx, `INSERT INTO backup_repos(machine_id,name,url,password_file,options,lock,created_by,created_at) VALUES(?,?,?,?,?,?,?,?)`,
			id, name, "/srv/"+name, "/root/"+name, "[]", lock, "t", 1)
		if err != nil {
			t.Fatal(err)
		}
		n, _ := r.LastInsertId()
		return n
	}
	main, usb, third, alone := repo("main", ""), repo("usb", "/run/lock/disk"), repo("third", "/run/lock/disk"), repo("alone", "")
	create := func(name string, repo int64, to ...int64) Task {
		p := &agentproto.BackupPlan{Repo: repo, Tag: name, Paths: []string{"/etc"}}
		for _, r := range to {
			p.CopyTo = append(p.CopyTo, agentproto.PlanCopy{Repo: r})
		}
		tk, err := f.CreateTask(ctx, id, agentproto.TaskDef{Name: name, Title: name, Kind: "backup", Schedule: "*-*-* 23:40", Enabled: true, Plan: p}, "sam")
		if err != nil {
			t.Fatal(err)
		}
		return tk
	}
	get := func(tk Task) Task { got, _, _ := f.Task(ctx, tk.ID); return got }
	photos, music, other := create("photos", usb), create("music", third), create("other", alone)
	if strings.Contains(photos.Script, copyLock(usb)) {
		t.Fatal("nothing is copied there yet")
	}
	docs := create("docs", main, usb)
	if got := get(photos); got.Version != 2 || got.UpdatedBy != "system" || !strings.Contains(got.Script, "flock -s -w 10800 9") || !strings.Contains(got.Script, copyLock(usb)) || !strings.Contains(got.Script, "flock -w 10800 8") {
		t.Fatalf("version %d by %s:\n%s", got.Version, got.UpdatedBy, got.Script)
	}
	if got := get(music); got.Version != 2 || strings.Contains(got.Script, "farranest-repo-") || !strings.Contains(got.Script, "flock -w 10800 8") {
		t.Fatalf("a shared lock is held for longer too: version %d\n%s", got.Version, got.Script)
	}
	if got := get(other); got.Version != 1 {
		t.Fatalf("version %d of a plan that shares nothing", got.Version)
	}
	for _, d := range peer.last() {
		if d.Name == "photos" && !strings.Contains(d.Script, copyLock(usb)) {
			t.Fatal("the agent keeps the old script")
		}
	}
	d := get(docs).TaskDef
	d.Title = "Documents"
	if _, err := f.UpdateTask(ctx, docs.ID, 0, d, false, "sam"); err != nil {
		t.Fatal(err)
	}
	if got := get(photos); got.Version != 2 {
		t.Fatalf("written again for nothing: version %d", got.Version)
	}
}

// Closing the page while the first plan is sent doesn't leave the rest with a
// script from before the copy.
func TestAddingACopyRewritesEveryPlanAfterTheCallerLeft(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "mini", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "pl", LastSeen: c.now()})
	peer := &slowPeer{}
	f.AttachPeer(ctx, id, peer)
	f.connectSyncs.Wait()
	f.mu.Lock()
	f.ms[id].features = []string{agentproto.FeatureTaskTriggers}
	f.mu.Unlock()
	var repos []int64
	for _, name := range []string{"main", "usb"} {
		r, err := f.DB.ExecContext(ctx, `INSERT INTO backup_repos(machine_id,name,url,password_file,options,lock,created_by,created_at) VALUES(?,?,?,?,?,?,?,?)`,
			id, name, "/srv/"+name, "/root/"+name, "[]", "", "t", 1)
		if err != nil {
			t.Fatal(err)
		}
		n, _ := r.LastInsertId()
		repos = append(repos, n)
	}
	main, usb := repos[0], repos[1]
	create := func(ctx context.Context, name string, repo int64, to ...agentproto.PlanCopy) Task {
		tk, err := f.CreateTask(ctx, id, agentproto.TaskDef{Name: name, Title: name, Kind: "backup", Schedule: "*-*-* 23:40", Enabled: true,
			Plan: &agentproto.BackupPlan{Repo: repo, Tag: name, Paths: []string{"/etc"}, CopyTo: to}}, "sam")
		if err != nil && ctx.Err() == nil {
			t.Fatal(err)
		}
		return tk
	}
	plans := []Task{create(ctx, "photos", usb), create(ctx, "music", usb), create(ctx, "books", usb)}
	req, cancel := context.WithCancel(ctx)
	defer cancel()
	peer.during = cancel
	create(req, "docs", main, agentproto.PlanCopy{Repo: usb})
	if req.Err() == nil {
		t.Fatal("the request was never cancelled")
	}
	for _, p := range plans {
		got, _, err := f.Task(ctx, p.ID)
		if err != nil || got.Version != 2 || !got.Applied || !strings.Contains(got.Script, copyLock(usb)) {
			t.Errorf("%s: version %d, applied %v, err %v", p.Name, got.Version, got.Applied, err)
		}
	}
}

func TestCloudPlanWithCopiesComingIn(t *testing.T) {
	s := planScript(goldenPlan(), agentproto.ResticRepo{URL: "rclone:remote:x", PasswordFile: "/root/pw"}, copyLocks{repo: 3}, "copy-4-aaaaaaaa")
	guard, end := strings.Index(s, "\nif flock -w 1800 "), strings.Index(s, "left for the next backup")
	for _, x := range []string{"rc=0; check_repo", `log "retention"`, " prune\n"} {
		if i := strings.LastIndex(s, x); guard < 0 || i < guard || i > end {
			t.Errorf("%q needs the repository for itself", x)
		}
	}
	if i := strings.Index(s, "systemctl start"); i < end {
		t.Error("the copies start whatever happens with the maintenance")
	}
	f := filepath.Join(t.TempDir(), "s.sh")
	os.WriteFile(f, []byte(s), 0o600)
	if bash, err := exec.LookPath("bash"); err == nil {
		if out, err := exec.Command(bash, "-n", f).CombinedOutput(); err != nil {
			t.Fatalf("bash -n: %v %s", err, out)
		}
	}
}
