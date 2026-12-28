package agent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
)

// Hand-made timers of two machines, written the way people write them.
func TestInspectUnits(t *testing.T) {
	cases := []struct {
		root, unit              string
		schedule, timeout, kind string
		persistent              bool
		requires                []string
		head                    string // what follows the shebang
		has                     []string
	}{
		{"media", "beets-import.service", "after 2h", "infinity", "task", false, []string{"docker.service"},
			"#!/bin/bash\n# Before: /usr/local/sbin/beets-import.sh (unit beets-import.service)\n",
			[]string{"# After=docker.service (Farranest orders the task only after what it requires)", "# Requires= is written as Wants=: if docker.service restarts, the task does not stop", "# OnFailure=notify-failure@%n.service (replaced by Farranest's notices)", "# the timer had OnBootSec=15min (Farranest uses its own values)"}},
		{"media", "wiki-export.service", "*-*-* 04:10:00", "2h", "task", false, []string{"docker.service"},
			"#!/bin/bash\n# Before: /usr/local/bin/wiki-export.sh markdown (unit wiki-export.service)\n",
			[]string{"\nset -- markdown\n"}},
		{"media", "db-vacuum.service", "Mon,Thu *-*-* 03:00:00", "45min", "task", true, []string{"docker.service"},
			"#!/bin/bash\n# Before: /usr/local/bin/db-vacuum.sh 7 (unit db-vacuum.service)\n",
			[]string{"\nset -- 7\n"}},
		{"edge", "cert-check.service", "every 6h", "infinity", "task", false, nil,
			"#!/bin/bash\n# Before: /usr/local/bin/cert-check.sh (unit cert-check.service)\n",
			[]string{"# After=network-online.target unbound.service", "# the timer had AccuracySec=1min"}},
	}
	for _, c := range cases {
		t.Run(c.unit, func(t *testing.T) {
			root := filepath.Join("testdata", "tasks", c.root)
			d, err := Inspect(&Config{}, root, c.unit)
			if err != nil {
				t.Fatal(err)
			}
			if d.Schedule != c.schedule || d.Timeout != c.timeout || d.Kind != c.kind || d.Persistent != c.persistent || !reflect.DeepEqual(d.Requires, c.requires) ||
				d.Replaces != c.unit || !d.Enabled || d.Name != strings.TrimSuffix(c.unit, ".service") {
				t.Errorf("%+v", d)
			}
			if !strings.HasPrefix(d.Script, c.head) {
				t.Errorf("header:\n%s", d.Script[:min(len(d.Script), 400)])
			}
			for _, h := range c.has {
				if !strings.Contains(d.Script, h) {
					t.Errorf("missing %q", h)
				}
			}
			// The original body is all there, once.
			orig, _ := os.ReadFile(filepath.Join(root, strings.Fields(strings.TrimPrefix(strings.SplitN(c.head, "\n", 3)[1], "# Before: "))[0]))
			if body := strings.SplitN(string(orig), "\n", 2)[1]; !strings.Contains(d.Script, body) {
				t.Error("the original script body is not intact")
			}
			// cert-check reads its token from a file: that is no written credential.
			if strings.Contains(d.Script, "credential written in it") {
				t.Error("false credential warning")
			}
		})
	}
}

// The four units Farranest couldn't take over before: two need a mount, one
// runs at boot, one when a folder has something. The two timers are rebuilt
// from what they do (daily 22:45, 12 h after each end). Their scripts are not here: the task calls them.
func TestInspectMountsBootAndPath(t *testing.T) {
	cases := []struct {
		root, unit, schedule, timeout, kind string
		requires, mounts                    []string
		has                                 []string
	}{
		{"edge", "borg-offsite.service", "*-*-* 22:45:00", "5h", "backup", nil, []string{"/mnt/archive"},
			[]string{"# After=network-online.target mnt-archive.mount (Farranest orders the task only after what it requires)",
				"renice -n 15 -p $$ >/dev/null\nionice -c 3 -p $$\nexec /etc/borg/offsite.sh\n"}},
		{"media", "media-scrub.service", "after 12h", "infinity", "task", nil, []string{"/srv/media"},
			[]string{"# OnFailure=notify-failure@%n.service", "\nexec /usr/local/bin/media-scrub.sh\n"}},
		{"media", "mesh-rejoin.service", "boot", "infinity", "task", []string{"docker.service"}, nil,
			[]string{"# After=docker.service network-online.target (Farranest orders the task only after what it requires)", "# RemainAfterExit=",
				"cd /opt/stacks/mesh || exit 1\nset -e\n/bin/sleep 20\n/usr/bin/docker compose up -d --force-recreate mesh-node\n"}},
		{"media", "inbox-sort.service", "path /srv/drop/incoming", "infinity", "task", nil, nil,
			[]string{"\nexec /usr/local/bin/inbox-sort.sh\n"}},
	}
	for _, c := range cases {
		t.Run(c.unit, func(t *testing.T) {
			d, err := Inspect(&Config{}, filepath.Join("testdata", "tasks", c.root), c.unit)
			if err != nil {
				t.Fatal(err)
			}
			if d.Schedule != c.schedule || d.Timeout != c.timeout || d.Kind != c.kind || !reflect.DeepEqual(d.Requires, c.requires) ||
				!reflect.DeepEqual(d.RequiresMounts, c.mounts) || d.Replaces != c.unit || !d.Enabled {
				t.Errorf("%+v", d)
			}
			for _, h := range c.has {
				if !strings.Contains(d.Script, h) {
					t.Errorf("missing %q in:\n%s", h, d.Script)
				}
			}
			svc, _, _ := unitText(d)
			for _, m := range c.mounts {
				if !strings.Contains(svc, "RequiresMountsFor="+m+"\n") {
					t.Errorf("the unit does not ask for the mount:\n%s", svc)
				}
			}
		})
	}

	root := writeUnits(t, map[string]string{
		"etc/systemd/system/two.path":      "[Path]\nDirectoryNotEmpty=/a\nPathChanged=/b\n",
		"etc/systemd/system/two.service":   "[Service]\nType=oneshot\nExecStart=/bin/true\n",
		"etc/systemd/system/other.path":    "[Path]\nDirectoryNotEmpty=/a\nUnit=x.service\n",
		"etc/systemd/system/other.service": "[Service]\nType=oneshot\nExecStart=/bin/true\n",
		"etc/systemd/system/graf.service":  "[Service]\nType=oneshot\nExecStart=/bin/true\n[Install]\nWantedBy=graphical.target\n",
		"etc/systemd/system/demon.service": "[Service]\nExecStart=/usr/bin/daemon\n[Install]\nWantedBy=multi-user.target\n",
		"etc/systemd/system/loose.service": "[Service]\nType=oneshot\nExecStart=/usr/local/bin/rotate.sh\n",
	})
	for unit, why := range map[string]string{
		"two.service":   "PathChanged",
		"other.service": "starts x.service",
		"graf.service":  "graphical.target",
		"demon.service": "Type=simple",
	} {
		if _, err := Inspect(&Config{}, root, unit); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: want %q, got %v", unit, why, err)
		}
	}
	// A oneshot nothing starts becomes a task run by hand.
	if d, err := Inspect(&Config{}, root, "loose.service"); err != nil || d.Schedule != "manual" {
		t.Errorf("loose: %+v %v", d, err)
	}
}

func writeUnits(t *testing.T, files map[string]string) string {
	root := t.TempDir()
	for p, s := range files {
		full := filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(s), 0o644)
	}
	return root
}

func TestInspectWrapsWhatTheTaskCantHold(t *testing.T) {
	root := writeUnits(t, map[string]string{
		"etc/systemd/system/backup.service": "[Unit]\nDescription=Backup 100%% to USB\n[Service]\nType=oneshot\nUser=alex\nEnvironment=\"MODE=fast and good\" LEVEL=2\nEnvironmentFile=-/etc/backup.env\nWorkingDirectory=/srv/backups\nNice=10\nExecStart=/usr/bin/rsync -a \"/srv/with spaces\" /mnt/usb\n",
		"etc/systemd/system/backup.timer":   "[Timer]\nOnCalendar=daily\nOnCalendar=Sat 12:00\nPersistent=yes\n",
	})
	d, err := Inspect(&Config{}, root, "backup.service")
	if err != nil {
		t.Fatal(err)
	}
	want := `#!/bin/bash
# Before: unit backup.service
# the timer also had: Sat 12:00 (the task uses only 'daily')
export MODE='fast and good'
export LEVEL=2
` + envFunc + `
if [ -r /etc/backup.env ]; then farranest_env /etc/backup.env || exit 1; fi
cd /srv/backups || exit 1
renice -n 10 -p $$ >/dev/null
runuser -u alex -- /bin/bash -c '` + readBody + `' 3<<'FARRANEST_TASK_END'
exec /usr/bin/rsync -a '/srv/with spaces' /mnt/usb
FARRANEST_TASK_END
`
	if d.Script != want {
		t.Errorf("script:\n%s", d.Script)
	}
	if d.Title != "Backup 100% to USB" || d.Kind != "backup" || d.Schedule != "daily" || !d.Persistent || d.Timeout != "infinity" {
		t.Errorf("%+v", d)
	}
}

func TestInspectWarnsAboutWrittenCredentials(t *testing.T) {
	root := writeUnits(t, map[string]string{
		"etc/systemd/system/notify.service": "[Service]\nExecStart=/usr/local/bin/notify.sh\n",
		"etc/systemd/system/notify.timer":   "[Timer]\nOnUnitActiveSec=10min\n",
		"usr/local/bin/notify.sh":           "#!/bin/sh\ncurl -u farranest:Sup3rSecret https://ntfy.home.arpa/x -d hello\n",
	})
	d, err := Inspect(&Config{}, root, "notify.service")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(d.Script, "#!/bin/sh\n# WARNING: this script has a credential written in it; move it to a file\n# Before: /usr/local/bin/notify.sh") ||
		!strings.Contains(d.Script, "Sup3rSecret") {
		t.Errorf("the warning goes on top and the credential is left alone:\n%s", d.Script)
	}
}

func TestInspectRefuses(t *testing.T) {
	root := writeUnits(t, map[string]string{
		"etc/systemd/system/quota.service":   "[Service]\nExecStart=/bin/true\nCPUQuota=20%\n",
		"etc/systemd/system/quota.timer":     "[Timer]\nOnCalendar=daily\n",
		"etc/systemd/system/bare.service":    "[Service]\nExecStart=/bin/true\n",
		"etc/systemd/system/esp.service":     "[Service]\nExecStart=/usr/bin/notify %n\n",
		"etc/systemd/system/esp.timer":       "[Timer]\nOnCalendar=daily\n",
		"etc/systemd/system/cond.service":    "[Unit]\nConditionACPower=true\n[Service]\nExecStart=/bin/true\n",
		"etc/systemd/system/cond.timer":      "[Timer]\nOnCalendar=daily\n",
		"usr/lib/systemd/system/pkg.service": "[Service]\nExecStart=/bin/true\n",
		"etc/systemd/system/two.service":     "[Service]\nType=oneshot\nExecStart=/bin/a ; /bin/b\n",
		"etc/systemd/system/hex.service":     "[Service]\nType=oneshot\nExecStart=/bin/a /mnt/my\\x20disk\n",
		"etc/systemd/system/envs.service":    "[Service]\nType=oneshot\nEnvironmentFile=/etc/conf.d/*.env\nExecStart=/bin/true\n",
	})
	for unit, why := range map[string]string{
		"quota.service":            "CPUQuota",
		"bare.service":             "Type=simple without a timer",
		"esp.service":              "specifiers",
		"cond.service":             "ConditionACPower",
		"pkg.service":              "hand-written",
		"two.service":              "several commands",
		"hex.service":              "escapes",
		"envs.service":             "one file",
		"upgrade@201.service":      "non-template",
		"farranest-task-x.service": "already belongs to Farranest",
	} {
		if _, err := Inspect(&Config{}, root, unit); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: want %q, got %v", unit, why, err)
		}
	}
}

func TestSpanOf(t *testing.T) {
	for in, want := range map[string]string{"60s": "1min", "30min": "30min", "1h 30min": "90min", "12h": "12h", "90": "90s", "2d": "2d", "1w": "7d"} {
		d, err := spanOf(in)
		if err != nil || spanText(d) != want {
			t.Errorf("%s: %s %v", in, spanText(d), err)
		}
	}
	if _, err := spanOf("pronto"); err == nil {
		t.Error("invalid time")
	}
}

// Applying a task that replaces a hand-made unit stops and disables its
// timer once; turning the task off doesn't bring the old one back.
func TestApplyRetiresReplacedTimer(t *testing.T) {
	ts, sd := newTestTasks(t)
	sd.active["beets-import.timer"], sd.file["beets-import.timer"] = "active", "enabled"
	d := sampleTask()
	d.Replaces = "beets-import.service"
	apply(t, ts, d)
	if sd.active["beets-import.timer"] != "inactive" || sd.file["beets-import.timer"] != "" {
		t.Fatalf("the old timer stays: %v %v", sd.active, sd.file)
	}
	sd.calls = nil
	apply(t, ts, d)
	if len(sd.calls) != 0 {
		t.Fatalf("idempotente: %v", sd.calls)
	}
	d.Enabled = false
	apply(t, ts, d)
	apply(t, ts)
	for _, c := range sd.calls {
		if strings.Contains(c, "beets-import.timer") && !strings.Contains(c, "farranest-task") {
			t.Errorf("disabling or removing the task does not touch the old timer: %v", sd.calls)
		}
	}
	bad := sampleTask()
	bad.Replaces = "farranest-agent.service"
	if err := ValidateTask(bad); err == nil {
		t.Error("replaces does not accept Farranest units")
	}
	// A task that failed to apply leaves the old timer running.
	ts2, sd2 := newTestTasks(t)
	sd2.active["beets-import.timer"] = "active"
	sd2.fail["farranest-task-beets-import.service"] = context.DeadlineExceeded
	if r := apply(t, ts2, d2(d)); r.Errors == nil || sd2.active["beets-import.timer"] != "active" {
		t.Errorf("with the broken task the old one stays: %v %v", r.Errors, sd2.active)
	}
}

func d2(d agentproto.TaskDef) agentproto.TaskDef { d.Enabled = true; return d }

// tasks.inspect returns root's scripts: only where Farranest may take tasks
// over, and only for the tasks this agent reports.
func TestHandleTasksInspectNeedsTasksEnabled(t *testing.T) {
	a, _ := testAgent(t)
	a.Tasks = &Tasks{}
	a.Jobs = &Jobs{last: &agentproto.JobsReport{Jobs: []agentproto.Job{{ID: "systemd:nightly.timer", Unit: "nightly.service"}}}}
	inspect := func(unit string) string { return call(a, "tasks.inspect", agentproto.UnitArgs{Unit: unit}).Error }
	if got := inspect("nightly.service"); got != ErrTasksOff.Error() {
		t.Errorf("without tasks.enabled: %q", got)
	}
	a.Cfg.Tasks.Enabled = true
	if got := inspect("other.service"); got != "other.service is not one of this machine's scheduled tasks" {
		t.Errorf("a unit nobody reported: %q", got)
	}
	// It got as far as reading the unit, which this machine doesn't have.
	if got := inspect("nightly.service"); got == "" || strings.Contains(got, "scheduled tasks") || got == ErrTasksOff.Error() {
		t.Errorf("a reported unit: %q", got)
	}
}

func TestInspectDoesNotQuoteABrokenEnvironment(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, handUnitDir)
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "x.service"), []byte("[Service]\nType=oneshot\nEnvironment=PASS=two words\nExecStart=/bin/true\n"), 0o644)
	if _, err := Inspect(&Config{}, root, "x.service"); err == nil || strings.Contains(err.Error(), "words") {
		t.Errorf("%v", err)
	}
}

// runTask adopts x.service and runs the script it proposes, with a runuser
// that only drops its own arguments.
func runTask(t *testing.T, files map[string]string) (string, error) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	d, err := Inspect(&Config{}, writeUnits(t, files), "x.service")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "runuser"), []byte("#!"+bash+"\nwhile [ \"$1\" != -- ]; do shift; done\nshift\nexec \"$@\"\n"), 0o755)
	os.WriteFile(filepath.Join(dir, "x.sh"), []byte(d.Script), 0o644)
	cmd := exec.Command(bash, filepath.Join(dir, "x.sh"))
	cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH")}
	cmd.Stdin = strings.NewReader("the unit's own input\n")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// A command that reads its input does not eat the rest of the script, and the
// script ends as the original would.
func TestAdoptedScriptRunsWhole(t *testing.T) {
	long := strings.Repeat("# padding\n", 20000) // over what fits in one argument
	out, err := runTask(t, map[string]string{
		"etc/systemd/system/x.service": "[Service]\nType=oneshot\nUser=alex\nExecStart=/opt/x.sh \"two words\"\n",
		"opt/x.sh": "#!/bin/bash\n" + long + "echo \"one $1\"\ncat\necho \"it's (two) $(echo ok) \\$x\"\n" +
			"{ : <&3; } 2>/dev/null && echo leaked\nexit 7\n",
	})
	if want := "one two words\nthe unit's own input\nit's (two) ok $x\n"; out != want {
		t.Errorf("got %q, want %q", out, want)
	}
	if ee := (*exec.ExitError)(nil); !errors.As(err, &ee) || ee.ExitCode() != 7 {
		t.Errorf("exit: %v", err)
	}
}

func TestAdoptedEnvironmentFileIsData(t *testing.T) {
	dir := t.TempDir()
	env := filepath.Join(dir, "x.env")
	unit := map[string]string{
		"etc/systemd/system/x.service": "[Service]\nType=oneshot\nEnvironmentFile=" + env + "\nExecStart=/usr/bin/env\n",
	}
	write := func(s string) {
		if err := os.WriteFile(env, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("# a comment; $(touch " + dir + "/ran)\n\n  ; another\nA=foo bar  \nB=a$b\nC=`touch " + dir + "/ran`$(touch " + dir + "/ran)\n" +
		"D=\"in quotes \"\r\nE='$x'\nF=\n l = spaces\nG=a=b;c#d&e\nH=last")
	out, err := runTask(t, unit)
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, want := range []string{"A=foo bar", "B=a$b", "C=`touch " + dir + "/ran`$(touch " + dir + "/ran)", "D=in quotes ", "E=$x", "F=", "l=spaces", "G=a=b;c#d&e", "H=last"} {
		if !strings.Contains("\n"+out, "\n"+want+"\n") {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Error("the file was executed")
	}

	// What it would read differently is refused, and stops a task adopted
	// before the file changed; neither shows the value.
	for _, bad := range []string{`P=hidden\n`, `P=hid"den`, `P='hid'den`, `P="hidden`, `export P=hidden`, `hidden`, `# hidden \`} {
		write("OK=1\n" + bad + "\n")
		if out, err := runTask(t, unit); err == nil || !strings.Contains(out, "line 2") || strings.Contains(out, "hid") {
			t.Errorf("run %q: %v %q", bad, err, out)
		}
		in := map[string]string{"etc/x.env": "OK=1\n" + bad + "\n",
			"etc/systemd/system/x.service": "[Service]\nType=oneshot\nEnvironmentFile=/etc/x.env\nExecStart=/bin/true\n"}
		if _, err := Inspect(&Config{}, writeUnits(t, in), "x.service"); err == nil || !strings.Contains(err.Error(), "line 2 of /etc/x.env") || strings.Contains(err.Error(), "hid") {
			t.Errorf("adopt %q: %v", bad, err)
		}
	}
	os.Remove(env)
	if out, err := runTask(t, unit); err == nil || strings.Contains(out, "PATH=") {
		t.Errorf("systemd does not start a unit whose file is missing: %q", out)
	}
	unit["etc/systemd/system/x.service"] = strings.Replace(unit["etc/systemd/system/x.service"], "File=", "File=-", 1)
	if out, err := runTask(t, unit); err != nil || !strings.Contains(out, "PATH=") {
		t.Errorf("an optional file may be missing: %v %q", err, out)
	}
}

// A copy of the script in the task would lose its path or the options of its
// first line: the task calls the original.
func TestInspectCallsScriptsThatNeedTheirFile(t *testing.T) {
	for _, script := range []string{
		"#!/bin/bash -e\nfalse\n", "#!/bin/sh -eu\nfalse\n",
		"#!/bin/bash\ncd \"$(dirname \"$0\")\"\n", "#!/bin/bash\ncd \"${0%/*}\"\n", "#!/bin/bash\n. \"$(dirname \"${BASH_SOURCE[0]}\")/lib.sh\"\n",
	} {
		d, err := Inspect(&Config{}, writeUnits(t, map[string]string{
			"etc/systemd/system/x.service": "[Service]\nType=oneshot\nExecStart=/opt/x.sh 7\n",
			"opt/x.sh":                     script,
		}), "x.service")
		if err != nil || !strings.HasSuffix(d.Script, "\nexec /opt/x.sh 7\n") {
			t.Errorf("%q: %v\n%s", script, err, d.Script)
		}
	}
}

func TestInspectStartLimitIsNotARunLimit(t *testing.T) {
	for typ, want := range map[string]string{"": "infinity", "Type=simple\n": "infinity", "Type=oneshot\n": "1min"} {
		d, err := Inspect(&Config{}, writeUnits(t, map[string]string{
			"etc/systemd/system/x.service": "[Service]\n" + typ + "TimeoutStartSec=60\nExecStart=/bin/true\n",
			"etc/systemd/system/x.timer":   "[Timer]\nOnCalendar=daily\n",
		}), "x.service")
		if err != nil || d.Timeout != want {
			t.Errorf("%q: %q %v, want %q", typ, d.Timeout, err, want)
		}
	}
}

func TestParseUnitContinuedLines(t *testing.T) {
	for in, want := range map[string]map[string][]string{
		"[Service]\nExecStart=/bin/rsync -a \\\n# no delete\n  ; nor this \\\n  /a /b\nUser=alex\n": {"ExecStart": {"/bin/rsync -a    /a /b"}, "User": {"alex"}},
		"[Service]\n# old: \\\nUser=alex\n": {"User": {"alex"}},
		"[Service]\nUser=alex \\":           {"User": {"alex"}},
	} {
		u := unitFile{}
		parseUnit(in, u)
		if !reflect.DeepEqual(u["Service"], want) {
			t.Errorf("%q: %q", in, u["Service"])
		}
	}
}

func TestSplitExecPercentAndSemicolon(t *testing.T) {
	_, argv, err := splitExec(`/bin/date "+%%F" ";" a;b`)
	if want := []string{"/bin/date", "+%F", ";", "a;b"}; err != nil || !reflect.DeepEqual(argv, want) {
		t.Errorf("%q %v", argv, err)
	}
}
