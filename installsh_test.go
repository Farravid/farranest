package farranest

import (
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
		_, rest, ok := strings.Cut(script, "cat > /etc/systemd/system/"+file+" <<'EOF'\n")
		if !ok {
			t.Fatalf("install.sh does not write %s", file)
		}
		s, _, _ := strings.Cut(rest, "\nEOF\n")
		return directives(s)
	}
	unit, smart := directives(read("deploy/systemd/farranest-agent.service")), directives(read("deploy/systemd/farranest-agent-smart.conf"))
	if got := written("farranest-agent.service"); got != unit {
		t.Errorf("install.sh writes another unit:\n%s\n\nwant:\n%s", got, unit)
	}
	if got := written("farranest-agent.service.d/smart.conf"); got != smart {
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
	// smartctl opens every kind of disk, which the unit closes.
	if !strings.Contains(smart, "DevicePolicy=auto\nDeviceAllow=") {
		t.Error("smart.conf does not open the disks")
	}
	// A smart.conf from before that is written again on an update without --smart.
	detect := strings.Index(script, "if grep -qs 'install.sh --smart'")
	if use := strings.Index(script, `if [ "$SMART" -eq 1 ]`); detect < 0 || use < detect {
		t.Errorf("an existing smart.conf is not brought up to date (%d, %d)", detect, use)
	}
}
