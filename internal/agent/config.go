// Package agent is farranest-agent: it measures one machine and answers a closed
// set of commands from the hub (ARCHITECTURE.md, "farranest-agent").
package agent

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"gopkg.in/yaml.v3"
)

// Config is /etc/farranest/agent.yml (data\agent.yml next to the program on
// Windows, where only hub, hubKey, token, name, power and interval count). The
// hub can't change it: what this machine allows is decided here, by its owner.
type Config struct {
	// Hub is the hub's address (https://farranest.home.arpa); Socket the local hub
	// socket on the hub's own host. When Socket exists it wins.
	Hub    string `yaml:"hub"`
	Socket string `yaml:"socket"`
	// HubKey pins the hub's identity ("ed25519:…", written by the install
	// script). Empty: the key seen on first contact is pinned (only allowed on
	// the local socket, or together with an enrollment token).
	HubKey string `yaml:"hubKey"`
	// Token is the one-time enrollment token. It is removed from the state
	// once the hub has accepted this machine.
	Token string `yaml:"token"`
	Name  string `yaml:"name"`
	// Power: auto (default), always or intermittent.
	Power    string `yaml:"power"`
	StateDir string `yaml:"stateDir"`
	Docker   struct {
		// Endpoint is read-only access (a socket proxy with CONTAINERS=1 or the
		// socket itself). Actions is the proxy that allows start/stop/restart;
		// empty means container actions are refused on this machine.
		Endpoint string `yaml:"endpoint"`
		Actions  string `yaml:"actions"`
	} `yaml:"docker"`
	Units struct {
		// Match: glob patterns of units to watch. "auto" (default): units that
		// listen on a port and units that are failed.
		Match []string `yaml:"match"`
		// Restartable: the closed list of units the hub may restart. Nothing
		// else can be restarted, whatever the hub asks.
		Restartable []string `yaml:"restartable"`
	} `yaml:"units"`
	Compose struct {
		// Roots: the folders whose compose and .env files the hub may change
		// to update third-party apps (the image: line, and fixes proposed by
		// the AI), and where it may run docker compose pull/up for one
		// service. Empty: refused on this machine.
		Roots []string `yaml:"roots"`
		// Docker is the docker CLI with the compose plugin; default "docker".
		Docker string `yaml:"docker"`
	} `yaml:"compose"`
	Jobs struct {
		// Backup and Update: glob patterns of services (started by a timer)
		// to report as backups or updates, on top of the ones recognised by
		// name. Ignore: services never reported.
		Backup []string `yaml:"backup"`
		Update []string `yaml:"update"`
		Ignore []string `yaml:"ignore"`
		// Runnable: the closed list of services the hub may start now
		// ("Run now"). Exact names; nothing else can be started.
		Runnable []string `yaml:"runnable"`
	} `yaml:"jobs"`
	Tasks struct {
		// Enabled lets the hub create, change and delete Farranest's tasks here:
		// scripts systemd runs as root (install.sh --tasks). Off by default.
		Enabled bool `yaml:"enabled"`
	} `yaml:"tasks"`
	Checks struct {
		// Enabled lets the hub make monitor checks (HTTP, TCP, ping, DNS) from
		// this machine: requests of its choice to loopback and to every network
		// this machine reaches. Off by default.
		Enabled bool `yaml:"enabled"`
	} `yaml:"checks"`
	Allow struct {
		// Look lets the hub read this machine to find out why something
		// fails: logs, processes, disk, units, ports and the apps' configuration,
		// with secrets hidden. On unless it says false.
		Look *bool `yaml:"look"`
		// Edit lets the hub change the compose, .env and configuration files
		// apps declare, inside compose.roots, and bring the app up again. Off
		// by default. It needs look too.
		Edit bool `yaml:"edit"`
		// Commands lets the hub run, as root, a command a person approved for
		// this machine. Off by default.
		Commands bool `yaml:"commands"`
	} `yaml:"allow"`
	Interval int `yaml:"interval"` // seconds between reports; default 30
}

func DefaultPath() string {
	if runtime.GOOS == "windows" {
		return filepath.Join(windowsData(), "agent.yml")
	}
	return "/etc/farranest/agent.yml"
}

// windowsData is the folder of the configuration and the identity: inside the
// program's own, in Program Files. In ProgramData any user could create it
// first and own what is in it.
func windowsData() string {
	exe, err := os.Executable()
	if err != nil {
		return "data"
	}
	return filepath.Join(filepath.Dir(exe), "data")
}

func LoadConfig(p string) (*Config, error) {
	c := &Config{}
	b, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		if err := yaml.Unmarshal(b, c); err != nil {
			return nil, err
		}
	}
	c.applyEnv()
	c.applyDefaults()
	return c, c.validate()
}

// applyEnv lets a container run the agent without a mounted agent.yml (the
// compose block Farranest generates): FARRANEST_HUB, FARRANEST_HUB_KEY, FARRANEST_TOKEN and
// FARRANEST_NAME override the file.
func (c *Config) applyEnv() {
	for env, dst := range map[string]*string{"FARRANEST_HUB": &c.Hub, "FARRANEST_HUB_KEY": &c.HubKey, "FARRANEST_TOKEN": &c.Token, "FARRANEST_NAME": &c.Name} {
		if v := os.Getenv(env); v != "" {
			*dst = v
		}
	}
}

func (c *Config) applyDefaults() {
	if c.StateDir == "" {
		c.StateDir = "/var/lib/farranest-agent"
		if runtime.GOOS == "windows" {
			c.StateDir = filepath.Join(windowsData(), "state")
		}
	}
	if c.Socket == "" && runtime.GOOS == "linux" {
		c.Socket = "/run/farranest/agent.sock"
	}
	if c.Power == "" {
		c.Power = "auto"
	}
	if len(c.Units.Match) == 0 {
		c.Units.Match = []string{"auto"}
	}
	if c.Interval <= 0 {
		c.Interval = 30
	}
	if c.Compose.Docker == "" {
		c.Compose.Docker = "docker"
	}
}

var unitName = regexp.MustCompile(`^[A-Za-z0-9@._:\\-]{1,200}\.service$`)

func (c *Config) validate() error {
	switch c.Power {
	case "auto", "always", "intermittent":
	default:
		return errors.New("agent.yml: power must be auto, always or intermittent")
	}
	for _, r := range c.Compose.Roots {
		if !filepath.IsAbs(r) || filepath.Clean(r) != r || filepath.Dir(r) == r {
			return errors.New("agent.yml: compose.roots takes absolute folders, without '..', other than the root: " + r)
		}
	}
	for _, u := range c.Units.Restartable {
		if !unitName.MatchString(u) {
			return errors.New("agent.yml: units.restartable only takes exact .service unit names: " + u)
		}
	}
	for _, u := range c.Jobs.Runnable {
		if !unitName.MatchString(u) {
			return errors.New("agent.yml: jobs.runnable only takes exact .service unit names: " + u)
		}
	}
	return nil
}

// CanLook says whether the hub may use the look.* commands.
func (c *Config) CanLook() bool { return c.Allow.Look == nil || *c.Allow.Look }

// CanEdit says whether the hub may use the edit.* commands.
func (c *Config) CanEdit() bool { return c.CanLook() && c.Allow.Edit && len(c.Compose.Roots) > 0 }

// CanRun: only exact names from jobs.runnable.
func (c *Config) CanRun(unit string) bool {
	for _, u := range c.Jobs.Runnable {
		if u == unit {
			return true
		}
	}
	return false
}

// Watches reports whether unit matches units.match. "auto" is decided by the
// caller (listening or failed), so it matches nothing here.
func (c *Config) Watches(unit string) bool {
	for _, p := range c.Units.Match {
		if p == "auto" {
			continue
		}
		if ok, _ := path.Match(p, unit); ok {
			return true
		}
	}
	return false
}

func (c *Config) Auto() bool {
	for _, p := range c.Units.Match {
		if p == "auto" {
			return true
		}
	}
	return false
}

// CanRestart: only exact names from units.restartable.
func (c *Config) CanRestart(unit string) bool {
	for _, u := range c.Units.Restartable {
		if u == unit {
			return true
		}
	}
	return false
}

// ValidUnit keeps journalctl and D-Bus arguments to plain unit names.
func ValidUnit(u string) bool { return unitName.MatchString(u) && !strings.HasPrefix(u, "-") }
