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
	file("FARRANEST_DOCKER_UPDATER_HOST", "tcp://updater:2375")
	file("FARRANEST_DOCKER_PRUNE_HOST", "")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.UpdatesAuto != "minor" || c.ScannerSocket != "/run/x/scanner.sock" || c.AgentDist != "/opt/agents" ||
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
