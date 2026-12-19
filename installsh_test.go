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
