package fleet

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// webPlan is a web server's nightly backup as a plan.
func webPlan(repo int64) *agentproto.BackupPlan {
	return &agentproto.BackupPlan{Repo: repo, Tag: "web",
		Paths:    []string{"/etc", "/srv/www", "/var/lib/mysql-dumps"},
		Exclude:  []string{"/srv/www/cache", "/srv/www/*/tmp"},
		SQLite:   []string{"/var/lib/uptime-kuma/kuma.db"},
		Required: []string{"/etc/nginx/nginx.conf"},
		Keep:     agentproto.BackupKeep{Daily: 14, Weekly: 8}, ReadDataOn: 1,
		WaitLock: "/run/lock/web-deploy"}
}

func TestPlanScript(t *testing.T) {
	repo := agentproto.ResticRepo{URL: "sftp:backup@192.168.1.2:/repo", PasswordFile: "/root/.restic/mini-pass",
		Options: []string{"sftp.command=ssh -i /root/.ssh/k -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile=/root/.ssh/kh -o StrictHostKeyChecking=yes u@h -s sftp"},
		Lock:    "/run/lock/restic-cloud.lock"}
	p := webPlan(1)
	p.Exclude = append(p.Exclude, "it's")
	s := planScript(p, repo, copyLocks{})
	for _, want := range []string{
		`R=(restic -o 'sftp.command=ssh -i /root/.ssh/k`,
		`exec 8>'/run/lock/web-deploy'`,
		`exec 9>'/run/lock/restic-cloud.lock'`,
		`copy_sqlite '/var/lib/uptime-kuma/kuma.db'`,
		`--exclude '/var/lib/uptime-kuma/kuma.db-wal'`,
		`--exclude 'it'\''s'`,
		`'/var/backups/farranest-sqlite/web/var/lib/uptime-kuma/kuma.db'`,
		`forget --tag "$TAG" --group-by host,tags --keep-daily 14 --keep-weekly 8 --prune`,
		`if [ "$(date +%u)" = 1 ]; then`,
		`"${R[@]}" check --read-data` + "\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	if bash, err := exec.LookPath("bash"); err == nil {
		f := filepath.Join(t.TempDir(), "s.sh")
		os.WriteFile(f, []byte(s), 0o600)
		if out, err := exec.Command(bash, "-n", f).CombinedOutput(); err != nil {
			t.Fatalf("bash -n: %v %s\n%s", err, out, s)
		}
	}
	p.ReadDataPct = 5
	if s := planScript(p, repo, copyLocks{}); !strings.Contains(s, `check --read-data-subset=5%`+"\n") {
		t.Fatalf("readDataPct 5 reads 5%%:\n%s", s)
	}
	p.Keep, p.ReadDataOn, p.SQLite, p.Required = agentproto.BackupKeep{}, 0, nil, nil
	s = planScript(p, agentproto.ResticRepo{URL: "/srv/repo", PasswordFile: "/root/p"}, copyLocks{})
	if strings.Contains(s, "forget") || strings.Contains(s, "--read-data") || strings.Contains(s, "flock -w 3000 9") || strings.Contains(s, "for f in") {
		t.Fatalf("keeps everything, no read-data, one lock, nothing required:\n%s", s)
	}
}

// TestPlanScriptCloud runs an rclone plan's script against a fake restic and
// rclone: the first check finds an empty pack, which is deleted, the backup
// repeated (its 3 accepted) and checked again.
func TestPlanScriptCloud(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	os.Mkdir(bin, 0o755)
	os.WriteFile(filepath.Join(bin, "restic"), []byte(`#!/bin/bash
echo "restic $*" >>"$LOG"
n() { c=$(cat "$LOG.$1" 2>/dev/null || echo 0); echo $((c+1)) >"$LOG.$1"; echo $((c+1)); }
case " $* " in
*" --help "*) echo "  --no-scan" ;;
*" backup "*) [ "$(n backup)" = 1 ] || exit 3 ;;
*" ls "*) echo "${@: -1}" ;;
*" check "*) [ "$(n check)" = 1 ] && { echo "restic repair packs abcdef12"; exit 1; } ;;
esac
exit 0
`), 0o755)
	os.WriteFile(filepath.Join(bin, "rclone"), []byte(`#!/bin/bash
echo "rclone $*" >>"$LOG"
if [ "$1" = about ]; then
  [ "$FREE" -ge 0 ] || { echo "doesn't support about" >&2; exit 1; }
  echo "{\"free\": $((FREE * 1073741824))}"
fi
[ "$1" = listremotes ] && printf 'remote: s3\n'
exit 0
`), 0o755)
	pw := filepath.Join(dir, "pw")
	os.WriteFile(pw, []byte("x"), 0o600)
	p := &agentproto.BackupPlan{Repo: 1, Tag: "sys-config", Paths: []string{"/etc"}, Required: []string{"/etc/pve/x.conf"},
		Keep: agentproto.BackupKeep{Daily: 30}, PruneOn: int(time.Now().Weekday()+6)%7 + 1, Before: "echo before >>\"$LOG\""}
	s := planScript(p, agentproto.ResticRepo{URL: "rclone:remote:backups/r", PasswordFile: pw, Options: []string{"rclone.connections=2"}}, copyLocks{})
	f := filepath.Join(dir, "s.sh")
	os.WriteFile(f, []byte(s), 0o600)
	run := func(free int) (string, error) {
		log := filepath.Join(dir, fmt.Sprintf("log%d", free))
		cmd := exec.Command(bash, f)
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "LOG="+log, fmt.Sprintf("FREE=%d", free))
		out, err := cmd.CombinedOutput()
		b, _ := os.ReadFile(log)
		return string(b) + "\n--- output\n" + string(out), err
	}
	got, err := run(100)
	if err != nil {
		t.Fatalf("%v\n%s", err, got)
	}
	for _, want := range []string{
		"before\n",
		"rclone deletefile remote:backups/r/data/ab/abcdef12",
		"restic -o rclone.connections=2 repair index",
		"3 after repairing",
		"rclone about remote: --json",
		"forget --tag sys-config --group-by host,tags --keep-daily 30\n",
		"restic -o rclone.connections=2 prune",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if n := strings.Count(got, " backup --tag "); n != 2 {
		t.Errorf("backups: %d, want 2 (the second after the repair)", n)
	}
	// An S3 remote cannot say how much is free: the backup still ends well.
	if got, err := run(-1); err != nil || !strings.Contains(got, "] done") {
		t.Fatalf("a remote without about: %v\n%s", err, got)
	}
	// Under the limit it fails, but after forget and prune, which free space.
	if got, err := run(10); err == nil || !strings.Contains(got, "forget") {
		t.Fatalf("under %d GiB free it fails after forget: %v\n%s", minFreeGiB, err, got)
	}
	os.WriteFile(f, []byte(planScript(p, agentproto.ResticRepo{URL: "rclone:other:c/r", PasswordFile: pw}, copyLocks{})), 0o600)
	if got, err := run(200); err != nil || !strings.Contains(got, "prune") || strings.Contains(got, "rclone cleanup") {
		t.Fatalf("another remote prunes and never runs rclone cleanup: %v\n%s", err, got)
	}
}

func TestPlanTasks(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "mini", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "pl", LastSeen: c.now()})
	other, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "pve", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "pm", LastSeen: c.now()})
	f.AttachPeer(ctx, id, &taskPeer{})
	repo, err := f.DB.ExecContext(ctx, `INSERT INTO backup_repos(machine_id,name,url,password_file,options,lock,created_by,created_at) VALUES(?,?,?,?,?,?,?,?)`,
		id, "mini PC", "sftp:u@192.168.1.2:/repo", "/root/.restic/p", "[]", "", "t", 1)
	if err != nil {
		t.Fatal(err)
	}
	rid, _ := repo.LastInsertId()

	d := agentproto.TaskDef{Name: "backup-web", Title: "Web server backup", Kind: "backup", Schedule: "*-*-* 23:40", Enabled: true, Plan: webPlan(rid), Script: "ignored"}
	if _, err := f.CreateTask(ctx, other, d, "sam"); err == nil || !strings.Contains(err.Error(), "does not belong to this machine") {
		t.Fatalf("a repository of another machine: %v", err)
	}
	tk, err := f.CreateTask(ctx, id, d, "sam")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tk.Script, `backup --tag "$TAG"`) || tk.Plan == nil {
		t.Fatalf("the script comes from the plan: %+v", tk)
	}
	// The routes that can't change scripts can't change the plan either.
	d2 := tk.TaskDef
	d2.Plan = webPlan(rid)
	d2.Plan.Paths = []string{"/"}
	d2.Schedule = "*-*-* 03:00"
	tk2, err := f.UpdateTask(ctx, tk.ID, 0, d2, true, "ai")
	if err != nil || tk2.Plan.Paths[0] != "/etc" || tk2.Schedule != "*-*-* 03:00" || tk2.Script != tk.Script {
		t.Fatalf("keepScript: %+v %v", tk2.Plan, err)
	}
	tk3, err := f.UpdateTask(ctx, tk.ID, 0, d2, false, "sam")
	if err != nil || tk3.Plan.Paths[0] != "/" || !strings.Contains(tk3.Script, "\n    '/' \\\n") {
		t.Fatalf("plan change: %v\n%s", err, tk3.Script)
	}
	if err := f.DeleteRepo(ctx, rid, "sam"); err == nil {
		t.Fatal("a repository a plan uses can't go")
	}
	d2.Kind = "task"
	if _, err := f.UpdateTask(ctx, tk.ID, 0, d2, true, "ai"); err == nil {
		t.Fatal("a plan is a backup")
	}
}

var updateGolden = flag.Bool("update", false, "rewrite the golden plan scripts")

func goldenPlan() *agentproto.BackupPlan {
	return &agentproto.BackupPlan{Repo: 1, Tag: "example", Paths: []string{"/etc", "/srv/data"},
		Exclude:  []string{"/srv/data/cache"},
		SQLite:   []string{"/srv/data/app.db"},
		Required: []string{"/etc/hostname"},
		Keep:     agentproto.BackupKeep{Daily: 7, Weekly: 4, Monthly: 6}, ReadDataOn: 7, PruneOn: 7,
		WaitLock: "/run/lock/maintenance", Before: "systemctl stop example"}
}

var goldenRepos = map[string]agentproto.ResticRepo{
	"local": {URL: "/srv/restic-repo", PasswordFile: "/root/.restic/pass"},
	"sftp": {URL: "sftp:backup@192.0.2.10:/srv/restic", PasswordFile: "/root/.restic/pass",
		Options: []string{"sftp.command=ssh -i /root/.ssh/restic -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile=/root/.ssh/known_hosts -o StrictHostKeyChecking=yes backup@192.0.2.10 -s sftp"}},
	"rclone": {URL: "rclone:remote:backups/example", PasswordFile: "/root/.restic/pass", Options: []string{"rclone.connections=2"},
		Lock: "/run/lock/restic-remote.lock"},
}

func TestPlanScriptGolden(t *testing.T) {
	for name, repo := range goldenRepos {
		t.Run(name, func(t *testing.T) {
			got := planScript(goldenPlan(), repo, copyLocks{})
			file := filepath.Join("testdata", "plans", name+".sh")
			if *updateGolden {
				os.MkdirAll(filepath.Dir(file), 0o755)
				if err := os.WriteFile(file, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Fatalf("script differs from %s (run with -update to rewrite):\n%s", file, got)
			}
		})
	}
}

func TestPlanScriptNoBackendSpecifics(t *testing.T) {
	for name, repo := range goldenRepos {
		s := planScript(goldenPlan(), repo, copyLocks{})
		for _, bad := range []string{"PRO" + "TON", "pro" + "tondrive", "RCLONE_DRI" + "VE_"} {
			if strings.Contains(s, bad) {
				t.Errorf("%s: script mentions %q", name, bad)
			}
		}
	}
}
