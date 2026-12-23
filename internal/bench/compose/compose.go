// Package compose is the part of Docker Compose the bench's homelab has: what
// the bench creates its containers with, and the "docker" its agent runs
// (internal/bench/docker) creates them again.
package compose

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Compose is the part of a compose file the bench knows how to create.
type Compose struct {
	Services map[string]Service `yaml:"services"`
	Volumes  map[string]any     `yaml:"volumes"`
}

type Service struct {
	Image       string            `yaml:"image"`
	Environment map[string]string `yaml:"environment"`
	DependsOn   []string          `yaml:"depends_on"`
	MemLimit    string            `yaml:"mem_limit"`
	Volumes     []string          `yaml:"volumes"`
	Ports       []string          `yaml:"ports"`
	Restart     string            `yaml:"restart"`
}

// Strict refuses a field it does not know.
func Strict(text string, into any) error {
	d := yaml.NewDecoder(strings.NewReader(text))
	d.KnownFields(true)
	return d.Decode(into)
}

// Hash is that of a service's settings, for its container to say which ones it
// was created with.
func (s Service) Hash() string {
	b, _ := json.Marshal(s)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

// Order is the services with each one after what it depends on.
func (c Compose) Order() ([]string, error) {
	var out []string
	busy := map[string]bool{}
	var add func(n string) error
	add = func(n string) error {
		if slices.Contains(out, n) {
			return nil
		}
		s, ok := c.Services[n]
		if !ok || busy[n] {
			return fmt.Errorf("%s: unknown, or it depends on itself", n)
		}
		busy[n] = true
		for _, d := range s.DependsOn {
			if err := add(d); err != nil {
				return err
			}
		}
		out = append(out, n)
		return nil
	}
	for _, n := range slices.Sorted(maps.Keys(c.Services)) {
		if err := add(n); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Create is what podman is given for what "docker compose up" does with one
// service of the project in dir; extra are other arguments.
func (c Compose) Create(project, dir, name string, extra ...string) []string {
	s := c.Services[name]
	var deps []string
	for _, d := range s.DependsOn {
		deps = append(deps, d+":service_started:false")
	}
	args := []string{"run", "-d", "--name", name, "--network", project, "--memory", s.MemLimit, "--restart", s.Restart}
	for k, v := range map[string]string{"project": project, "service": name, "depends_on": strings.Join(deps, ","), "project.working_dir": dir,
		"project.config_files": dir + "/compose.yaml", "config-hash": s.Hash(), "container-number": "1", "oneoff": "False"} {
		args = append(args, "--label", "com.docker.compose."+k+"="+v)
	}
	for _, k := range slices.Sorted(maps.Keys(s.Environment)) {
		args = append(args, "-e", k+"="+s.Environment[k])
	}
	for _, v := range s.Volumes {
		if rest, ok := strings.CutPrefix(v, "./"); ok {
			v = dir + "/" + rest
		}
		args = append(args, "-v", v)
	}
	for _, p := range s.Ports {
		args = append(args, "-p", p)
	}
	return append(append(args, extra...), s.Image)
}
