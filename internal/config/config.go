// Package config reads Farranest's settings from the environment. Every variable
// can also be given as NAME_FILE pointing to a file (Docker secrets).
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strings"

	"github.com/farravid/farranest/internal/secrets"
)

type Config struct {
	Addr string
	// StatusAddr is where the public status page listens while a person has
	// it turned on; it is never the panel's address.
	StatusAddr string
	DataDir    string
	// Keys come from FARRANEST_SECRET_KEY: Keys.Seal seals the stored
	// secrets, Keys.Legacy opens those of 0.x, Keys.MAC() keys the HMACs of scoped
	// tokens. PreviousKeys come from FARRANEST_SECRET_KEY_PREVIOUS, set only
	// while changing keys: what they sealed is resealed at start.
	Keys         secrets.Keys
	PreviousKeys []secrets.Keys
	EphemeralKey bool
	// ShortKey: FARRANEST_SECRET_KEY has fewer than 32 characters. It still
	// works, so nobody is locked out; the hub asks for a new one at start.
	ShortKey   bool
	Demo       bool
	DockerHost string
	// DockerOpsHost is the second socket proxy that only allows start, stop and restart.
	DockerOpsHost string
	// DockerPruneHost is the third socket proxy: only image and build-cache prune.
	DockerPruneHost string
	// DockerUpdaterHost is the updater socket proxy (phase 5): pull, create,
	// start, stop and rename. Only used when settings.updates.inPlace is on.
	DockerUpdaterHost string
	// AgentSocket is where the agent of the hub's own host connects.
	AgentSocket string
	// ScannerSocket is where farranest-scanner connects (phase 4).
	ScannerSocket string
	// ArchifySocket is where the optional farranest-archify container
	// listens: it renders the homelab map's diagrams.
	ArchifySocket string
	// AgentDist holds the agent binaries the hub offers for download
	// (farranest-agent-linux-amd64, farranest-agent-linux-arm64 and
	// farranest-agent-windows-amd64.exe).
	AgentDist string
	// ReadOnly (FARRANEST_READ_ONLY): Farranest watches but never acts on the homelab.
	// No restart, stop, prune, update or real runbook run, whoever asks
	// (people, keys, MCP, chat, pilot); the action proxies are not used.
	ReadOnly bool
	// UpdatesAuto (FARRANEST_UPDATES_AUTO): the biggest change applied alone to a
	// container without update labels (none, digest, patch, minor, major).
	// Empty: patch. "none" keeps what a homelab coming from WUD had: only the
	// containers its labels list update alone.
	UpdatesAuto    string
	CookieSecure   bool
	TrustedProxies []string
	// WideTrustedProxies are the TrustedProxies networks, not single IPs:
	// every address in them can set X-Forwarded-For, so a container on that
	// Docker network can pose as any client. The hub warns at start.
	WideTrustedProxies []string
	LogLevel           slog.Level
	// ConfigPath (FARRANEST_CONFIG_PATH) is the YAML file with the monitors and
	// notification settings kept as code (internal/configfile); "" for none.
	ConfigPath string
}

// get reads NAME, or else the file NAME_FILE points to; set says whether
// either was given, so "set but empty" can differ from unset.
func get(name string) (v string, set bool, err error) {
	if v, ok := os.LookupEnv(name); ok {
		return strings.TrimSpace(v), true, nil
	}
	if path, ok := os.LookupEnv(name + "_FILE"); ok {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", false, fmt.Errorf("%s_FILE: %w", name, err)
		}
		return strings.TrimSpace(string(b)), true, nil
	}
	return "", false, nil
}

func boolean(v string, def bool) bool {
	switch strings.ToLower(v) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return def
}

func Load() (*Config, error) {
	c := &Config{Addr: "127.0.0.1:8080", StatusAddr: "127.0.0.1:8081", DataDir: "/data", DockerHost: "tcp://socket-proxy:2375", DockerOpsHost: "tcp://socket-proxy-ops:2375", DockerPruneHost: "tcp://socket-proxy-prune:2375", DockerUpdaterHost: "tcp://socket-proxy-updater:2375", AgentSocket: "/run/farranest/agent.sock", ScannerSocket: "/run/farranest-scanner/scanner.sock", ArchifySocket: "/run/farranest-archify/archify.sock", AgentDist: "/usr/local/share/farranest/agents", CookieSecure: true}
	vals := map[string]*string{}
	set := map[string]bool{}
	for _, n := range []string{"FARRANEST_ADDR", "FARRANEST_DATA_DIR", "FARRANEST_SECRET_KEY", "FARRANEST_SECRET_KEY_PREVIOUS", "FARRANEST_DEMO", "FARRANEST_DOCKER_HOST", "FARRANEST_COOKIE_SECURE", "FARRANEST_TRUSTED_PROXIES", "FARRANEST_LOG_LEVEL",
		"FARRANEST_DOCKER_OPS_HOST", "FARRANEST_DOCKER_UPDATER_HOST", "FARRANEST_DOCKER_PRUNE_HOST", "FARRANEST_AGENT_SOCKET", "FARRANEST_SCANNER_SOCKET", "FARRANEST_ARCHIFY_SOCKET", "FARRANEST_AGENT_DIST",
		"FARRANEST_UPDATES_AUTO", "FARRANEST_READ_ONLY", "FARRANEST_STATUS_ADDR", "FARRANEST_CONFIG_PATH"} {
		v, ok, err := get(n)
		if err != nil {
			return nil, err
		}
		s := v
		vals[n], set[n] = &s, ok
	}
	if v := *vals["FARRANEST_ADDR"]; v != "" {
		c.Addr = v
	}
	if v := *vals["FARRANEST_STATUS_ADDR"]; v != "" {
		c.StatusAddr = v
	}
	if v := *vals["FARRANEST_DATA_DIR"]; v != "" {
		c.DataDir = v
	}
	c.ConfigPath = *vals["FARRANEST_CONFIG_PATH"]
	if v := *vals["FARRANEST_DOCKER_HOST"]; v != "" {
		c.DockerHost = v
	}
	// Set but empty turns the proxy off (README); only unset keeps the default.
	if set["FARRANEST_DOCKER_OPS_HOST"] {
		c.DockerOpsHost = *vals["FARRANEST_DOCKER_OPS_HOST"]
	}
	if set["FARRANEST_DOCKER_UPDATER_HOST"] {
		c.DockerUpdaterHost = *vals["FARRANEST_DOCKER_UPDATER_HOST"]
	}
	if set["FARRANEST_DOCKER_PRUNE_HOST"] {
		c.DockerPruneHost = *vals["FARRANEST_DOCKER_PRUNE_HOST"]
	}
	if v := *vals["FARRANEST_AGENT_SOCKET"]; v != "" {
		c.AgentSocket = v
	}
	if v := *vals["FARRANEST_SCANNER_SOCKET"]; v != "" {
		c.ScannerSocket = v
	}
	if v := *vals["FARRANEST_ARCHIFY_SOCKET"]; v != "" {
		c.ArchifySocket = v
	}
	if v := *vals["FARRANEST_AGENT_DIST"]; v != "" {
		c.AgentDist = v
	}
	switch v := strings.ToLower(*vals["FARRANEST_UPDATES_AUTO"]); v {
	case "", "none", "digest", "patch", "minor", "major":
		c.UpdatesAuto = v
	default:
		return nil, fmt.Errorf("FARRANEST_UPDATES_AUTO: %q is not valid (none, digest, patch, minor or major)", v)
	}
	c.Demo = boolean(*vals["FARRANEST_DEMO"], false)
	if c.ReadOnly = boolean(*vals["FARRANEST_READ_ONLY"], false); c.ReadOnly {
		c.DockerOpsHost, c.DockerPruneHost, c.DockerUpdaterHost = "", "", ""
	}
	c.CookieSecure = boolean(*vals["FARRANEST_COOKIE_SECURE"], true)
	for _, p := range strings.Split(*vals["FARRANEST_TRUSTED_PROXIES"], ",") {
		if p = strings.TrimSpace(p); p != "" {
			c.TrustedProxies = append(c.TrustedProxies, p)
			if _, n, err := net.ParseCIDR(p); err == nil {
				if ones, bits := n.Mask.Size(); ones < bits {
					c.WideTrustedProxies = append(c.WideTrustedProxies, p)
				}
			}
		}
	}
	switch strings.ToLower(*vals["FARRANEST_LOG_LEVEL"]) {
	case "debug":
		c.LogLevel = slog.LevelDebug
	case "warn":
		c.LogLevel = slog.LevelWarn
	case "error":
		c.LogLevel = slog.LevelError
	default:
		c.LogLevel = slog.LevelInfo
	}
	key := *vals["FARRANEST_SECRET_KEY"]
	switch {
	case key != "":
		if len(key) < 16 {
			return nil, errors.New("FARRANEST_SECRET_KEY is too short: use at least 32 random bytes (openssl rand -base64 32)")
		}
		c.ShortKey = len(key) < 32
		c.Keys = secrets.KeysFrom(key)
		if prev := *vals["FARRANEST_SECRET_KEY_PREVIOUS"]; prev != "" && prev != key {
			c.PreviousKeys = []secrets.Keys{secrets.KeysFrom(prev)}
		}
	case c.Demo:
		var err error
		if c.Keys, err = secrets.RandomKeys(); err != nil {
			return nil, err
		}
		c.EphemeralKey = true
	default:
		return nil, errors.New("FARRANEST_SECRET_KEY or FARRANEST_SECRET_KEY_FILE is required (generate one with: openssl rand -base64 32)")
	}
	return c, nil
}
