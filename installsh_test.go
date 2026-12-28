package farranest

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// When the release cannot be downloaded, install.sh suggests what works on
// that host: on the hub's own (--local, no --hub) --from-hub cannot work, so
// it gives the commands that copy the agent out of the hub's image.
func TestInstallScriptSuggestsWhatWorks(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	bin := t.TempDir()
	// Stubs: root, systemd present, every download fails (curl -f exits 22).
	for name, body := range map[string]string{
		"id":        "echo 0",
		"systemctl": "exit 0",
		"curl":      "exit 22",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) string {
		cmd := exec.Command("sh", append([]string{"deploy/agent/install.sh"}, args...)...)
		cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("install.sh %v succeeded with every download failing:\n%s", args, out)
		}
		return string(out)
	}

	out := run("--local")
	if !strings.Contains(out, "docker compose cp farranest:/usr/local/share/farranest/agents/farranest-agent-linux-") ||
		!strings.Contains(out, "--local --binary ./farranest-agent") || strings.Contains(out, "--from-hub") {
		t.Errorf("--local: want the docker compose cp and --binary commands, not --from-hub:\n%s", out)
	}
	out = run("--hub", "https://farranest.example.com", "--hub-key", "ed25519:x")
	if !strings.Contains(out, "--from-hub or --binary") {
		t.Errorf("--hub: want --from-hub or --binary:\n%s", out)
	}
}

// With --sha256 only that binary is installed, wherever it comes from: a
// changed release also brings a changed checksums.txt.
func TestInstallScriptRefusesAnotherBinary(t *testing.T) {
	sha256sum, err := exec.LookPath("sha256sum")
	if err != nil {
		t.Skip("no sha256sum")
	}
	bin := t.TempDir()
	// install stops the script: past it, it would touch the machine.
	for name, body := range map[string]string{
		"id":        "echo 0",
		"uname":     "echo x86_64",
		"systemctl": "exit 0",
		"install":   `echo "INSTALLED $(cat "$3")"; exit 1`,
		// Whoever owns the file given to --binary changes it after the check.
		"sha256sum": sha256sum + ` "$@"; rc=$?; [ -z "${SWAP:-}" ] || printf swapped > "$SWAP"; exit $rc`,
		"curl": `while [ $# -gt 0 ]; do case "$1" in -o) out=$2; shift 2 ;; -*) shift ;; *) url=$1; shift ;; esac; done
case "$url" in
  *checksums.txt) printf '%s  farranest-agent-linux-amd64\n' "$(printf %s "$SERVED" | sha256sum | cut -d' ' -f1)" > "$out" ;;
  *) printf %s "$SERVED" > "$out" ;;
esac`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	local := filepath.Join(t.TempDir(), "agent")
	var env []string
	run := func(served string, args ...string) string {
		os.WriteFile(local, []byte(served), 0o755)
		cmd := exec.Command("sh", append([]string{"deploy/agent/install.sh", "--hub", "https://farranest.example.com", "--hub-key", "ed25519:x"}, args...)...)
		cmd.Env = append(append(os.Environ(), env...), "SERVED="+served, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, _ := cmd.CombinedOutput()
		return string(out)
	}
	good := fmt.Sprintf("arm64:%x,amd64:%x", sha256.Sum256([]byte("arm")), sha256.Sum256([]byte("good")))
	for _, from := range [][]string{{"--from-hub"}, {"--version", "v1.2.3"}, {"--binary", local}} {
		if out := run("good", append(from, "--sha256", good)...); !strings.Contains(out, "INSTALLED") {
			t.Errorf("%v: the right binary was refused:\n%s", from, out)
		}
		if out := run("evil", append(from, "--sha256", good)...); strings.Contains(out, "INSTALLED") || !strings.Contains(out, "nothing was installed") {
			t.Errorf("%v: another binary was installed:\n%s", from, out)
		}
		if out := run("good", append(from, "--sha256", "arm64:00")...); strings.Contains(out, "INSTALLED") || !strings.Contains(out, "no hash for amd64") {
			t.Errorf("%v: installed without a hash for this architecture:\n%s", from, out)
		}
		// The commands from before have no --sha256.
		if out := run("good", from...); !strings.Contains(out, "INSTALLED") {
			t.Errorf("%v without --sha256:\n%s", from, out)
		}
		if out := run("good", append(from, "--sha256", "")...); strings.Contains(out, "INSTALLED") {
			t.Errorf("%v: installed with an empty --sha256:\n%s", from, out)
		}
	}
	if out := run("evil", "--binary", local, "--sha256", good); !strings.Contains(out, local+" is not the agent") || strings.Contains(out, "downloaded") {
		t.Errorf("--binary: the message does not name the file:\n%s", out)
	}
	env = []string{"SWAP=" + local}
	if out := run("good", "--binary", local, "--sha256", good); !strings.Contains(out, "INSTALLED good") {
		t.Errorf("--binary: the file changed after the check was installed:\n%s", out)
	}
}

// The fingerprint is read before the service is restarted: right after the
// restart the service may not have created its state folder, and the script
// printed an empty fingerprint on --local.
func TestInstallScriptReadsFingerprintBeforeRestart(t *testing.T) {
	b, err := os.ReadFile("deploy/agent/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	read := strings.Index(s, "FINGERPRINT=$(")
	// polkit runs the agent as root, which would create identity.json as root.
	if polkit := strings.Index(s, "farranest-agent polkit -config"); polkit < 0 || read > polkit {
		t.Errorf("install.sh must create the identity as the agent's user (%d) before running polkit (%d)", read, polkit)
	}
	restart := strings.Index(s, "systemctl restart farranest-agent.service")
	if read < 0 || restart < 0 || read > restart {
		t.Errorf("install.sh must read the fingerprint (%d) before restarting the service (%d)", read, restart)
	}
	if !strings.Contains(s, `echo "$FINGERPRINT"`) {
		t.Error("install.sh must print the fingerprint it read")
	}
}

// The agent's unit is in two places, and CAP_DAC_READ_SEARCH reads any file or
// raw disk that the unit doesn't hide.
func TestAgentUnitHardening(t *testing.T) {
	read := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	// directives: what systemd reads of a unit, without comments or blanks.
	directives := func(s string) string {
		var out []string
		for _, l := range strings.Split(s, "\n") {
			if l = strings.TrimSpace(l); l != "" && l[0] != '#' && !strings.HasPrefix(l, "Documentation=") {
				out = append(out, l)
			}
		}
		return strings.Join(out, "\n")
	}
	script := read("deploy/agent/install.sh")
	written := func(file string) string {
		_, rest, ok := strings.Cut(script, "cat > "+file+" <<'EOF'\n")
		if !ok {
			t.Fatalf("install.sh does not write %s", file)
		}
		s, _, _ := strings.Cut(rest, "\nEOF\n")
		return directives(s)
	}
	unit, smart := directives(read("deploy/systemd/farranest-agent.service")), directives(read("deploy/systemd/farranest-agent-smart.conf"))
	if got := written("/etc/systemd/system/farranest-agent.service"); got != unit {
		t.Errorf("install.sh writes another unit:\n%s\n\nwant:\n%s", got, unit)
	}
	if got := written(`"$SMART_CONF"`); got != smart {
		t.Errorf("install.sh writes another smart.conf:\n%s\n\nwant:\n%s", got, smart)
	}
	for _, want := range []string{"-/etc/shadow ", "-/etc/gshadow ", "-/etc/ssh ", "ProtectHome=yes", "ProtectSystem=strict", "DevicePolicy=closed", "DeviceAllow=char-195 rw", "NoNewPrivileges=yes"} {
		if !strings.Contains(unit, want) {
			t.Errorf("the unit lacks %s", want)
		}
	}
	// Hidden, their copies would be measured as empty and the size limit and
	// the free space check would mean nothing.
	if strings.Contains(unit, "/var/lib/docker") {
		t.Error("the unit hides Docker's volumes")
	}
	// smartctl opens the disks, which the unit closes. By name: up to systemd
	// 251 ProtectClock= closes them even with DevicePolicy=auto.
	if !strings.Contains(smart, "DeviceAllow=block-* r\nDeviceAllow=char-nvme rw") {
		t.Error("smart.conf does not open the disks")
	}
}

// An existing smart.conf keeps what its owner changed and gains the device
// lines the new unit needs, also on an update without --smart.
func TestInstallScriptKeepsSmartConf(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	b, err := os.ReadFile("deploy/agent/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(b), "\nSMART_CONF=")
	block, _, ok2 := strings.Cut(rest, "\nsystemctl daemon-reload\n")
	if !ok || !ok2 {
		t.Fatal("install.sh has no smart.conf block")
	}
	const (
		devices = "DeviceAllow=block-* r\nDeviceAllow=char-nvme rw\n"
		sata    = "# Written by install.sh --smart\n[Service]\nAmbientCapabilities=CAP_SYS_RAWIO\n"
		raid    = sata + "DeviceAllow=block-* r\nDeviceAllow=char-raid rw\n"
	)
	// run executes that block on a folder of the test and returns the file.
	run := func(t *testing.T, before, smart string) (string, string) {
		dir := t.TempDir()
		conf := filepath.Join(dir, "farranest-agent.service.d", "smart.conf")
		if before != "" {
			os.MkdirAll(filepath.Dir(conf), 0o755)
			if err := os.WriteFile(conf, []byte(before), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		script := "set -eu\nSMART=" + smart + "\nSMART_CONF=" + strings.ReplaceAll(block, "/etc/systemd/system", dir) + "\necho \"SMART=$SMART\"\n"
		for range 2 { // a second run changes nothing
			out, err := exec.Command("sh", "-c", script).CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			got, _ := os.ReadFile(conf)
			if before = string(out); smart == "0" && len(got) == 0 {
				return "", before
			}
		}
		got, _ := os.ReadFile(conf)
		return string(got), before
	}

	if got, out := run(t, "", "0"); got != "" || !strings.Contains(out, "SMART=0") {
		t.Errorf("without --smart: wrote %q\n%s", got, out)
	}
	if got, _ := run(t, "", "1"); strings.Count(got, devices) != 1 || !strings.Contains(got, "CAP_SYS_ADMIN") {
		t.Errorf("--smart wrote %q", got)
	}
	for _, smart := range []string{"0", "1"} {
		got, out := run(t, sata, smart)
		if !strings.HasPrefix(got, sata) || strings.Contains(got, "CAP_SYS_ADMIN") || strings.Count(got, devices) != 1 {
			t.Errorf("SMART=%s: the edited file became %q", smart, got)
		}
		if !strings.Contains(out, "already exists") || !strings.Contains(out, "SMART=1") {
			t.Errorf("SMART=%s: no notice, or SMART not set:\n%s", smart, out)
		}
		if got, _ := run(t, raid, smart); got != raid {
			t.Errorf("SMART=%s: a file with its own devices became %q", smart, got)
		}
	}
}

// An agent.yml with tasks off stays as it is, so --tasks has to say that the
// machine still takes no tasks.
func TestInstallScriptTasksAlreadyConfigured(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	b, err := os.ReadFile("deploy/agent/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(b), "\nif [ \"$TASKS\" -eq 1 ]; then\n")
	block, _, ok2 := strings.Cut(rest, "\nfi\n")
	if !ok || !ok2 {
		t.Fatal("install.sh has no --tasks block")
	}
	const on = "tasks:\n  enabled: true\n"
	for name, tc := range map[string]struct {
		before string
		warns  bool
	}{
		"no section": {"url: https://farranest.example.com\n", false},
		"on":         {on, false},
		"off":        {"tasks:\n  enabled: false\nchecks:\n  enabled: true\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			conf := filepath.Join(dir, "agent.yml")
			if err := os.WriteFile(conf, []byte(tc.before), 0o644); err != nil {
				t.Fatal(err)
			}
			script := "set -eu\ninstall() { :; }\n" + strings.NewReplacer("/etc/farranest", dir, "/etc/systemd/system", dir).Replace(block) + "\n"
			out, err := exec.Command("sh", "-c", script).CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if warned := strings.Contains(string(out), "WARNING"); warned != tc.warns {
				t.Errorf("warned %v:\n%s", warned, out)
			}
			got, _ := os.ReadFile(conf)
			if !strings.HasPrefix(string(got), tc.before) || !strings.Contains(string(got), "tasks:") {
				t.Errorf("agent.yml:\n%s", got)
			}
		})
	}
}
