package fleet

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
)

// The restic a plan's script finds in these tests: the real one ($REAL) when the
// machine has it, or enough of one. With FAIL_CAT, reading config fails, and
// init writes over what is there, as restic 0.16 does over rclone.
const testRestic = `#!/bin/bash
echo "$*" >>"$CALLS"
new() { echo x >"$(mktemp "$RESTIC_REPOSITORY/$1.XXXXXX")"; }
if [ -n "$FAIL_CAT" ]; then
  case "$1" in
  cat) echo "Fatal: unable to open config file: connection reset" >&2; exit 1 ;;
  init) new key; echo other >"$RESTIC_REPOSITORY/config"; exit 0 ;;
  esac
fi
[ -n "$REAL" ] && exec "$REAL" "$@"
[ "$*" = "backup --help" ] || case "$1" in
init) mkdir -p "$RESTIC_REPOSITORY"; new key; echo id >"$RESTIC_REPOSITORY/config" ;;
*) [ -f "$RESTIC_REPOSITORY/config" ] || { echo "Fatal: unable to open config file" >&2; exit 1; } ;;
esac
case "$*" in
"backup --help") [ -n "$OLD" ] || echo "  --no-scan" ;;
backup*--no-scan*) [ -z "$OLD" ] || { echo "unknown flag: --no-scan" >&2; exit 1; }; new snapshot ;;
backup*) new snapshot ;;
ls*) echo "${@: -1}" ;;
esac
exit 0
`

// openOrInit is what plans had in place of openRepo until 0.1.0.
const openOrInit = `# Only the first time: if the repository exists and cannot be read, init fails and stops.
"${R[@]}" cat config >/dev/null 2>&1 || { log "new repository"; "${R[@]}" init; }
`

func withInit(script string) string { return strings.Replace(script, openRepo, openOrInit, 1) }

// tree is every path under dir with its content.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		out[p] = "folder"
		if !d.IsDir() {
			b, err := os.ReadFile(p)
			out[p] = string(b)
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestPlanNeverCreatesItsRepository runs a plan's script against a local
// repository that can't be opened: nothing may appear in it.
func TestPlanNeverCreatesItsRepository(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	fakes := map[string]string{"fake restic": ""}
	if p, err := exec.LookPath("restic"); err == nil {
		fakes["real restic"] = p
	}
	for name, real := range fakes {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			bin, src, mount := filepath.Join(dir, "bin"), filepath.Join(dir, "src"), filepath.Join(dir, "disk")
			for _, d := range []string{bin, src, mount} {
				os.Mkdir(d, 0o755)
			}
			os.WriteFile(filepath.Join(src, "a.txt"), []byte("a"), 0o644)
			os.WriteFile(filepath.Join(bin, "restic"), []byte(testRestic), 0o755)
			pw, repo, calls := filepath.Join(dir, "pw"), filepath.Join(mount, "repo"), filepath.Join(dir, "calls")
			os.WriteFile(pw, []byte("x"), 0o600)
			env := append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "CALLS="+calls, "REAL="+real, "RESTIC_REPOSITORY="+repo, "RESTIC_PASSWORD_FILE="+pw)
			restic := exec.Command(filepath.Join(bin, "restic"), "init")
			restic.Env = env
			if out, err := restic.CombinedOutput(); err != nil {
				t.Fatalf("init: %v\n%s", err, out)
			}
			script := filepath.Join(dir, "s.sh")
			rr := agentproto.ResticRepo{URL: repo}
			rr.PasswordFile = pw
			os.WriteFile(script, []byte(planScript(&agentproto.BackupPlan{Repo: 1, Tag: "docs", Paths: []string{src},
				Required: []string{filepath.Join(src, "a.txt")}, Keep: agentproto.BackupKeep{Daily: 7}}, rr, copyLocks{})), 0o600)
			run := func(extra ...string) (string, string, error) {
				os.Remove(calls)
				cmd := exec.Command(bash, script)
				cmd.Env = append(env, extra...)
				out, err := cmd.CombinedOutput()
				c, _ := os.ReadFile(calls)
				return string(out), string(c), err
			}
			refuses := func(t *testing.T, where string, extra ...string) {
				t.Helper()
				before := tree(t, where)
				out, calls, err := run(extra...)
				if err == nil {
					t.Errorf("it ended well:\n%s", out)
				}
				if !strings.Contains(out, "cannot open the repository, so nothing was backed up") || strings.Contains(out, repo+",") {
					t.Errorf("the log has to say what to check:\n%s", out)
				}
				if strings.TrimSpace(calls) != "cat config" {
					t.Errorf("restic ran more than the read that failed:\n%s", calls)
				}
				after := tree(t, where)
				for p, b := range after {
					if before[p] != b {
						t.Errorf("%s is new or changed", p)
					}
				}
				if len(after) != len(before) {
					t.Errorf("%d paths before, %d after", len(before), len(after))
				}
			}

			healthy := len(tree(t, mount))
			if out, _, err := run(); err != nil || len(tree(t, mount)) <= healthy {
				t.Fatalf("a repository that opens is backed up: %v\n%s", err, out)
			}
			if _, calls, _ := run(); real == "" && !strings.Contains(calls, " --no-scan ") {
				t.Errorf("without --no-scan restic walks the folders twice:\n%s", calls)
			}
			if out, _, err := run("OLD=1"); err != nil {
				t.Errorf("restic 0.14 has no --no-scan: %v\n%s", err, out)
			}
			t.Run("config can't be read", func(t *testing.T) { refuses(t, mount, "FAIL_CAT=1") })
			t.Run("disk not mounted", func(t *testing.T) {
				if err := os.Rename(mount, mount+"-away"); err != nil {
					t.Fatal(err)
				}
				os.Mkdir(mount, 0o755)
				refuses(t, mount)
			})
		})
	}
}

func TestCreatesRepo(t *testing.T) {
	for s, want := range map[string]bool{
		openOrInit: true,
		openRepo:   false,
		"restic -r /r snapshots &>/dev/null || restic -r /r init": true,
		"# restic cat config || restic init\nrestic backup /etc":  false,
		"restic init || true":                                                             false,
		"$RESTIC cat config || $RESTIC init":                                              true,
		"\"$RESTIC\" cat config || \"$RESTIC\" init --repository-version 2":               true,
		"restic cat config || {\n  # first run\n  echo \"new ${NAME}\"\n  restic init\n}": true,
		"restic cat config ||\n  restic init":                                             true,
		"restic cat config || \\\n  restic init":                                          true,
		"echo \"step #1\"; restic cat config || restic init":                              true,
		"[ ${#A[@]} -gt 0 ]; restic cat config || restic init":                            true,
		"restic cat config || exit 1 # it never runs init":                                false,
		"restic cat config || {\n  # never init here\n  exit 1\n}":                        false,
		"restic backup /etc || /etc/init.d/x stop":                                        false,
		"restic backup /etc || { echo failed; exit 1; }\nterraform init":                  false,
	} {
		if got := createsRepo(s); got != want {
			t.Errorf("createsRepo = %v for:\n%s", got, s)
		}
	}
	for name, repo := range goldenRepos {
		if createsRepo(planScript(goldenPlan(), repo, copyLocks{})) {
			t.Errorf("%s: a plan's script creates its repository", name)
		}
	}
}

// TestDropPlanInit: at start the hub rewrites the plans saved with init, and
// nothing a person wrote.
func TestDropPlanInit(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "mini", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "di", LastSeen: c.now()})
	res, err := f.DB.ExecContext(ctx, `INSERT INTO backup_repos(machine_id,name,url,password_file,options,lock,created_by,created_at) VALUES(?,?,?,?,?,?,?,?)`,
		id, "disk", "/mnt/disk/repo", "/root/.restic/p", "[]", "", "t", 1)
	if err != nil {
		t.Fatal(err)
	}
	rid, _ := res.LastInsertId()
	old := func(name string, plan bool, before string) (int64, string) {
		t.Helper()
		d := agentproto.TaskDef{Name: name, Title: name, Kind: "backup", Schedule: "*-*-* 23:40", Enabled: true, Plan: webPlan(rid)}
		d.Plan.Before = before
		tk, err := f.CreateTask(ctx, id, d, "sam")
		if err != nil {
			t.Fatal(err)
		}
		d = tk.TaskDef
		d.Script = withInit(d.Script)
		if !plan {
			d.Plan = nil
		}
		b, _ := json.Marshal(d)
		if _, err := f.DB.ExecContext(ctx, `UPDATE tasks SET def=?, applied_version=1 WHERE id=?`, string(b), tk.ID); err != nil {
			t.Fatal(err)
		}
		return tk.ID, d.Script
	}
	plan, _ := old("plan", true, "")
	before, _ := old("before", true, "restic cat config || restic init")
	own, ownScript := old("own", false, "")
	get := func(id int64) Task {
		t.Helper()
		tk, _, err := f.Task(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return tk
	}
	if !get(plan).CreatesRepo {
		t.Fatal("the old script creates its repository")
	}

	for range 2 { // once: a second start changes nothing
		if err := f.Start(ctx); err != nil {
			t.Fatal(err)
		}
	}
	tk := get(plan)
	if tk.CreatesRepo || !strings.Contains(tk.Script, openRepo) || tk.Version != 2 || tk.Applied || tk.UpdatedBy != "system" {
		t.Errorf("the plan has to be rewritten, once, and wait for its agent: version %d applied %v by %s\n%s", tk.Version, tk.Applied, tk.UpdatedBy, tk.Script)
	}
	if tk := get(own); tk.Script != ownScript || tk.Version != 1 || !tk.CreatesRepo {
		t.Errorf("a person's script is left alone and flagged: version %d flagged %v", tk.Version, tk.CreatesRepo)
	}
	// Its own init goes; the one a person wrote in the plan stays, flagged.
	if tk := get(before); !strings.Contains(tk.Script, openRepo) || tk.Version != 2 || !tk.CreatesRepo {
		t.Errorf("init in the plan's own commands: version %d flagged %v", tk.Version, tk.CreatesRepo)
	}
}

// Why dropPlanInit loses no edits: a script sent with a plan is never saved.
func TestPlanScriptIsNeverAnEdit(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "mini", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "ne", LastSeen: c.now()})
	res, err := f.DB.ExecContext(ctx, `INSERT INTO backup_repos(machine_id,name,url,password_file,options,lock,created_by,created_at) VALUES(?,?,?,?,?,?,?,?)`,
		id, "disk", "/mnt/disk/repo", "/root/.restic/p", "[]", "", "t", 1)
	if err != nil {
		t.Fatal(err)
	}
	rid, _ := res.LastInsertId()
	const mine = "#!/bin/bash\necho mine\n"
	d := agentproto.TaskDef{Name: "web", Title: "web", Kind: "backup", Schedule: "*-*-* 23:40", Enabled: true, Plan: webPlan(rid), Script: mine}
	tk, err := f.CreateTask(ctx, id, d, "sam")
	if err != nil || tk.Script == mine {
		t.Fatalf("created with its own script and a plan: %v", err)
	}
	for _, keep := range []bool{false, true} {
		if tk, err = f.UpdateTask(ctx, tk.ID, 0, d, keep, "sam"); err != nil || tk.Script == mine {
			t.Fatalf("saved with its own script and a plan (keepScript %v): %v", keep, err)
		}
	}
}

// TestUndoDeleteDropsPlanInit: a plan deleted with its old script comes back
// without init, and the agent never gets the old one.
func TestUndoDeleteDropsPlanInit(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "mini", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "du", LastSeen: c.now()})
	res, err := f.DB.ExecContext(ctx, `INSERT INTO backup_repos(machine_id,name,url,password_file,options,lock,created_by,created_at) VALUES(?,?,?,?,?,?,?,?)`,
		id, "disk", "/mnt/disk/repo", "/root/.restic/p", "[]", "", "t", 1)
	if err != nil {
		t.Fatal(err)
	}
	rid, _ := res.LastInsertId()
	d := agentproto.TaskDef{Name: "web", Title: "web", Kind: "backup", Schedule: "*-*-* 23:40", Enabled: true, Plan: webPlan(rid)}
	if err := f.withPlan(ctx, id, &d); err != nil {
		t.Fatal(err)
	}
	d.Script = withInit(d.Script)
	def, _ := json.Marshal(d)
	p := &taskPeer{}
	f.AttachPeer(ctx, id, p)
	data, _ := json.Marshal(deletedTask{ID: 40, Machine: id, Name: "web", Def: string(def), Version: 1, Versions: []savedVersion{{Version: 1, Def: string(def), By: "sam"}}})
	if err := f.restoreTask(ctx, data); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.applied) == 0 {
		t.Fatal("the agent got nothing")
	}
	for _, set := range p.applied {
		for _, d := range set {
			if createsRepo(d.Script) {
				t.Error("the agent got the script with init")
			}
		}
	}
}

// A deleted plan whose repository is gone can't be written again: it stays
// deleted rather than coming back with its init.
func TestUndoDeleteRefusedWithoutRepo(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "mini", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "dr", LastSeen: c.now()})
	p := &taskPeer{}
	f.AttachPeer(ctx, id, p)
	undo := func(script string) error {
		def, _ := json.Marshal(agentproto.TaskDef{Name: "web", Title: "web", Kind: "backup", Schedule: "*-*-* 23:40", Enabled: true, Plan: webPlan(99), Script: script})
		data, _ := json.Marshal(deletedTask{ID: 40, Machine: id, Name: "web", Def: string(def), Version: 1})
		return f.restoreTask(ctx, data)
	}
	if err := undo("#!/bin/bash\n" + openOrInit); err == nil || !strings.Contains(err.Error(), "Create the backup again") {
		t.Errorf("undone with its init: %v", err)
	}
	if ts, _ := f.Tasks(ctx, id); len(ts) != 0 {
		t.Error("the task came back")
	}
	p.mu.Lock()
	for _, set := range p.applied {
		if len(set) > 0 {
			t.Error("the agent got the task")
		}
	}
	p.mu.Unlock()
	if err := undo("#!/bin/bash\n" + openRepo); err != nil {
		t.Errorf("one without init comes back as it was: %v", err)
	}
}

// TestDropPlanInitFromOld: each plans-<version> folder has the scripts that the
// code of that tag or commit wrote, so they are what an installation of then
// has saved.
func TestDropPlanInitFromOld(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "mini", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "d1", LastSeen: c.now()})
	want := map[int64]string{}
	files, _ := filepath.Glob("testdata/plans-*/*.sh")
	if len(files) != 9 {
		t.Fatalf("%d old scripts, want 9", len(files))
	}
	for i, file := range files {
		repo := goldenRepos[strings.TrimSuffix(filepath.Base(file), ".sh")]
		repo.URL += fmt.Sprint(i) // one repository per script
		name := fmt.Sprintf("old-%d", i)
		script, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		opts, _ := json.Marshal(repo.Options)
		res, err := f.DB.ExecContext(ctx, `INSERT INTO backup_repos(machine_id,name,url,password_file,options,lock,created_by,created_at) VALUES(?,?,?,?,?,?,?,?)`,
			id, name, repo.URL, repo.PasswordFile, string(opts), repo.Lock, "t", 1)
		if err != nil {
			t.Fatal(err)
		}
		p := goldenPlan()
		p.Repo, _ = res.LastInsertId()
		d := agentproto.TaskDef{Name: name, Title: name, Kind: "backup", Schedule: "*-*-* 23:40", Enabled: true, Plan: p, Script: string(script)}
		b, _ := json.Marshal(d)
		if res, err = f.DB.ExecContext(ctx, `INSERT INTO tasks(machine_id,name,def,version,applied_version,updated_by,updated_at) VALUES(?,?,?,1,1,'sam',1)`, id, name, string(b)); err != nil {
			t.Fatal(err)
		}
		tid, _ := res.LastInsertId()
		want[tid] = planScript(p, repo, copyLocks{})
	}
	if err := f.Start(ctx); err != nil {
		t.Fatal(err)
	}
	for id, script := range want {
		tk, _, err := f.Task(ctx, id)
		if err != nil || tk.Version != 2 || tk.Script != script || tk.CreatesRepo {
			t.Errorf("%s was not rewritten: version %d %v", tk.Name, tk.Version, err)
		}
	}
}
