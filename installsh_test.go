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
	restart := strings.Index(s, "systemctl restart farranest-agent.service")
	if read < 0 || restart < 0 || read > restart {
		t.Errorf("install.sh must read the fingerprint (%d) before restarting the service (%d)", read, restart)
	}
	if !strings.Contains(s, `echo "$FINGERPRINT"`) {
		t.Error("install.sh must print the fingerprint it read")
	}
}
