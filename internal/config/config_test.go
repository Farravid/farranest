package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestActionProxiesOffWhenEmptyOrReadOnly(t *testing.T) {
	t.Setenv("FARRANEST_SECRET_KEY", "0123456789abcdef0123456789abcdef")
	t.Setenv("FARRANEST_DOCKER_OPS_HOST", "")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.DockerOpsHost != "" || c.DockerPruneHost == "" || c.ReadOnly {
		t.Fatalf("an empty variable turns only that proxy off: %+v", c)
	}
	t.Setenv("FARRANEST_READ_ONLY", "1")
	if c, err = Load(); err != nil {
		t.Fatal(err)
	}
	if !c.ReadOnly || c.DockerOpsHost != "" || c.DockerPruneHost != "" || c.DockerUpdaterHost != "" {
		t.Fatalf("read-only mode keeps no action proxy: %+v", c)
	}
}

// Every variable can come from NAME_FILE (Docker secrets), and an empty file
// turns an action proxy off just like an empty variable.
func TestEveryVariableReadsFile(t *testing.T) {
	dir := t.TempDir()
	file := func(name, content string) {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv(name+"_FILE", p)
	}
	t.Setenv("FARRANEST_SECRET_KEY", "0123456789abcdef0123456789abcdef")
	file("FARRANEST_UPDATES_AUTO", "minor")
	file("FARRANEST_SCANNER_SOCKET", "/run/x/scanner.sock")
	file("FARRANEST_AGENT_DIST", "/opt/agents")
	file("FARRANEST_STATUS_ADDR", "192.0.2.10:9000")
	file("FARRANEST_DOCKER_UPDATER_HOST", "tcp://updater:2375")
	file("FARRANEST_DOCKER_PRUNE_HOST", "")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.UpdatesAuto != "minor" || c.ScannerSocket != "/run/x/scanner.sock" || c.AgentDist != "/opt/agents" || c.StatusAddr != "192.0.2.10:9000" ||
		c.DockerUpdaterHost != "tcp://updater:2375" || c.DockerPruneHost != "" || c.DockerOpsHost == "" {
		t.Fatalf("_FILE ignored: %+v", c)
	}
}

// S35: every trusted network is flagged; single IPs (bare, /32 or /128) are not.
func TestConfigWarnsWideTrustedCIDR(t *testing.T) {
	t.Setenv("FARRANEST_SECRET_KEY", "0123456789abcdef0123456789abcdef")
	t.Setenv("FARRANEST_TRUSTED_PROXIES", "192.0.2.10, 192.0.2.11/32, 2001:db8::1/128, 198.51.100.0/30, 172.30.0.0/16, 2001:db8::/64")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.TrustedProxies) != 6 || strings.Join(c.WideTrustedProxies, " ") != "198.51.100.0/30 172.30.0.0/16 2001:db8::/64" {
		t.Fatalf("wide: %v", c.WideTrustedProxies)
	}
}

// S31: a short key in use keeps working (nobody is locked out) but is flagged,
// and secrets are no longer sealed with a plain SHA-256 of it.
func TestShortSecretKeyWarnsNotRejects(t *testing.T) {
	t.Setenv("FARRANEST_SECRET_KEY", "0123456789abcdef")
	c, err := Load()
	if err != nil {
		t.Fatalf("a 16-character key already in use must still start: %v", err)
	}
	if !c.ShortKey {
		t.Fatal("a 16-character key must be flagged for rotation")
	}
	if c.Keys.Seal == c.Keys.Legacy {
		t.Fatal("the sealing key must not be the plain SHA-256")
	}
	t.Setenv("FARRANEST_SECRET_KEY", "0123456789abcdef0123456789abcdef")
	if c, _ = Load(); c.ShortKey {
		t.Fatal("a 32-character key is not short")
	}
}

func TestPreviousSecretKey(t *testing.T) {
	t.Setenv("FARRANEST_SECRET_KEY", "0123456789abcdef0123456789abcdef")
	t.Setenv("FARRANEST_SECRET_KEY_PREVIOUS", "fedcba9876543210fedcba9876543210")
	c, err := Load()
	if err != nil || len(c.PreviousKeys) != 1 || c.PreviousKeys[0] == c.Keys {
		t.Fatalf("previous key: %+v %v", c.PreviousKeys, err)
	}
}
