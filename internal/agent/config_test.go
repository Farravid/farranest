package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigDefaults(t *testing.T) {
	p := filepath.Join(t.TempDir(), "agent.yml")
	os.WriteFile(p, []byte("hub: https://farranest.home.arpa\n"), 0o600)
	c, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Units.Match) != 1 || c.Units.Match[0] != "auto" || !c.Auto() {
		t.Fatalf("units.match default: %v", c.Units.Match)
	}
	if len(c.Units.Restartable) != 0 || c.CanRestart("ollama.service") {
		t.Fatal("nothing may be restartable by default")
	}
	if c.Interval != 30 || c.Power != "auto" || c.Hub != "https://farranest.home.arpa" {
		t.Fatalf("defaults: %+v", c)
	}
	// A missing file is not an error: defaults only.
	if _, err := LoadConfig(filepath.Join(t.TempDir(), "none.yml")); err != nil {
		t.Fatal(err)
	}
}

func TestConfigUnits(t *testing.T) {
	p := filepath.Join(t.TempDir(), "agent.yml")
	os.WriteFile(p, []byte("units:\n  match: [\"ollama.service\", \"*-backup.service\"]\n  restartable: [ollama.service, smbd.service]\n"), 0o600)
	c, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Auto() || !c.Watches("restic-backup.service") || c.Watches("sshd.service") {
		t.Fatalf("match: %v", c.Units.Match)
	}
	if !c.CanRestart("smbd.service") || c.CanRestart("smbd") || c.CanRestart("*.service") {
		t.Fatal("restartable must be exact names")
	}
}

func TestConfigRejectsBadValues(t *testing.T) {
	for name, body := range map[string]string{
		"glob in restartable": "units:\n  restartable: [\"*.service\"]\n",
		"not a service":       "units:\n  restartable: [\"ollama.socket\"]\n",
		"injection":           "units:\n  restartable: [\"a.service; reboot\"]\n",
		"power":               "power: sometimes\n",
	} {
		p := filepath.Join(t.TempDir(), "agent.yml")
		os.WriteFile(p, []byte(body), 0o600)
		if _, err := LoadConfig(p); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

func TestValidUnit(t *testing.T) {
	for _, u := range []string{"ollama.service", "getty@tty1.service", "systemd-fsck@dev-disk-by\\x2duuid.service"} {
		if !ValidUnit(u) {
			t.Fatalf("%q refused", u)
		}
	}
	for _, u := range []string{"", "-f.service", "a b.service", "ollama", "../x.service", "x.service\n"} {
		if ValidUnit(u) {
			t.Fatalf("%q accepted", u)
		}
	}
}

// The compose block Farranest generates passes everything as environment variables.
func TestConfigEnvOverrides(t *testing.T) {
	t.Setenv("FARRANEST_HUB", "https://farranest.home.arpa")
	t.Setenv("FARRANEST_HUB_KEY", "ed25519:abc")
	t.Setenv("FARRANEST_TOKEN", "farranestenr_x")
	t.Setenv("FARRANEST_NAME", "nas")
	c, err := LoadConfig(filepath.Join(t.TempDir(), "missing.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Hub != "https://farranest.home.arpa" || c.HubKey != "ed25519:abc" || c.Token != "farranestenr_x" || c.Name != "nas" {
		t.Fatalf("env not applied: %+v", c)
	}
}

func TestJobsConfigAndPolkit(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "agent.yml")
	os.WriteFile(p, []byte("jobs:\n  ignore: [\"restic-prueba*\"]\n  runnable: [backup-photos.service]\nunits:\n  restartable: [ollama.service]\n"), 0o600)
	c, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if !c.CanRun("backup-photos.service") || c.CanRun("restic-atlas.service") || len(c.Jobs.Ignore) != 1 {
		t.Fatalf("%+v", c.Jobs)
	}
	rules := PolkitRules(c, "farranest-agent")
	for _, want := range []string{`verb === "restart" ? ["ollama.service"]`, `verb === "start" ? ["backup-photos.service"]`, `: [];`} {
		if !strings.Contains(rules, want) {
			t.Errorf("missing %q in:\n%s", want, rules)
		}
	}
	os.WriteFile(p, []byte("jobs:\n  runnable: [\"restic-*\"]\n"), 0o600)
	if _, err := LoadConfig(p); err == nil {
		t.Error("jobs.runnable no admite patrones")
	}
}

// The proxy agent.example.yml recommends is reachable by every local user:
// it must be one that refuses /containers/{id}/archive and /export
// (linuxserver's, unless ALLOW_ARCHIVE/ALLOW_EXPORT), not tecnativa's.
func TestAgentExampleProxyDeniesArchive(t *testing.T) {
	b, err := os.ReadFile("../../deploy/agent/agent.example.yml")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if strings.Contains(s, "tecnativa/docker-socket-proxy") || !strings.Contains(s, "lscr.io/linuxserver/socket-proxy") {
		t.Fatal("agent.example.yml must recommend linuxserver/socket-proxy, not tecnativa")
	}
	for _, opt := range []string{"ALLOW_ARCHIVE=1", "ALLOW_EXPORT=1", "POST=1", "EXEC=1"} {
		if strings.Contains(s, opt) {
			t.Fatalf("agent.example.yml opens %s", opt)
		}
	}
}
