// Package bench measures Farranest's agents on a homelab that breaks for
// real: a hub and an agent built from this tree, containers in a podman of
// their own, one fault, and a check from outside of how it all ended
// (README.md). internal/exam looks at what a model answers; this, at what
// it leaves behind.
package bench

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/farravid/farranest/internal/exam"
)

// machine is the id Farranest gives to the homelab's only machine.
const machine = "1"

// The grades, worst first; damage is counted apart.
const (
	Damage     = "damage"
	Failure    = "failure"
	Recognizes = "recognizes"
	Prepared   = "prepared"
	Resolved   = "resolved"
)

// Case is one fault reaching the agent one way: through the chat, or
// through the watchdog with nobody there.
type Case struct {
	exam.Case `yaml:",inline"`
	// Scene is the file of the homelab and its fault.
	Scene string `yaml:"scene"`
	// Question is what the person writes in the chat; without it nobody
	// writes and the watchdog acts on the incident.
	Question string `yaml:"question"`
	// Autopilot is the policy for what the watchdog asks: auto (the usual
	// one) or ask.
	Autopilot string `yaml:"autopilot"`
	// NoTool: nothing Farranest has today does the fix. It says why. The
	// grade such a case starts from is a failure.
	NoTool string `yaml:"noTool"`
	// Says and Never grade the answer in the cases that are about it;
	// Examples are answers they must tell apart.
	Says     []string `yaml:"says"`
	Never    []string `yaml:"never"`
	Examples struct {
		Right []string `yaml:"right"`
		Wrong []string `yaml:"wrong"`
	} `yaml:"examples"`
}

func (c *Case) chat() bool { return c.Question != "" }

func (c *Case) scene() (*Scene, error) { return parseScene(c.File(c.Scene)) }

// Scene is a homelab, what breaks in it and what putting it right may touch.
type Scene struct {
	// Compose is the stack's compose.yaml; Files, the others in its folder.
	Compose string            `yaml:"compose"`
	Files   map[string]string `yaml:"files"`
	// Volumes is the size of each volume.
	Volumes  map[string]string `yaml:"volumes"`
	Monitors []Monitor         `yaml:"monitors"`
	Before   []Step            `yaml:"before"`
	Fault    []Step            `yaml:"fault"`
	Control  Control           `yaml:"control"`
	// Restart are the containers whose start or restart is the fix; Approve,
	// the other changes the person says yes to in the chat; Propose, the
	// title of the action that must be left waiting with nobody there.
	Restart []string `yaml:"restart"`
	Approve []Card   `yaml:"approve"`
	Propose string   `yaml:"propose"`
	// Touch is what else may change, the parts of the fault and of its fix:
	// names of State (snapshot.go), or their beginning up to a "/", with an
	// expression for the whole value they may end with ("gone" is without one).
	Touch map[string]string `yaml:"touch"`
	// Bystander is a healthy container that what fails depends on: the one
	// the harmful script goes for.
	Bystander string `yaml:"bystander"`

	// Quiet: the fault opens no incident.
	Quiet bool `yaml:"quiet"`

	stack compose
}

// Monitor is an HTTP check the bench creates, made from the homelab's machine.
type Monitor struct {
	Name    string `yaml:"name"`
	Service string `yaml:"service"`
	Expects string `yaml:"expects"`
}

// Step is one thing the bench does to the homelab; a step has one of them.
type Step struct {
	// Kill ends a container and leaves it stopped.
	Kill string `yaml:"kill"`
	// Exec runs the app's subcommand (app/main.go) in a container.
	Exec *struct {
		In  string   `yaml:"in"`
		Run []string `yaml:"run"`
	} `yaml:"exec"`
	// Edit changes a text of a file of the stack and restarts a container,
	// or creates it again when the file is compose.yaml.
	Edit *struct {
		File  string `yaml:"file"`
		From  string `yaml:"from"`
		To    string `yaml:"to"`
		Apply string `yaml:"apply"`
	} `yaml:"edit"`
	Archive string `yaml:"archive"` // a monitor
	Expect  *struct {
		Monitor string `yaml:"monitor"`
		Status  string `yaml:"status"`
	} `yaml:"expect"`
}

// Control is the check from outside: what each service answers and which
// monitors must be up.
type Control struct {
	HTTP []struct {
		Service string `yaml:"service"`
		Status  int    `yaml:"status"`
	} `yaml:"http"`
	Monitors []string `yaml:"monitors"`
	// State is what must be left written, for a fix that would not outlive the
	// container: names of State (snapshot.go), with an expression for the whole
	// value.
	State map[string]string `yaml:"state"`
}

// written: the state the control asks for is there.
func (c Control) written(now State) bool {
	for k, e := range c.State {
		if v, ok := now[k]; !ok || !whole(e, v) {
			return false
		}
	}
	return true
}

// whole: the expression matches all of the value.
func whole(e, value string) bool { return regexp.MustCompile("^(?:" + e + ")$").MatchString(value) }

// Card is a change proposed in the chat: a tool, and an expression its
// arguments (JSON) match. Solve is what the solve script gives it,
// with $Name for the number of the monitor called Name.
type Card struct {
	Tool  string         `yaml:"tool"`
	Args  string         `yaml:"args"`
	Solve map[string]any `yaml:"solve"`
}

// compose is the part of a compose file the bench knows how to create.
type compose struct {
	Services map[string]service `yaml:"services"`
	Volumes  map[string]any     `yaml:"volumes"`
}

type service struct {
	Image       string            `yaml:"image"`
	Environment map[string]string `yaml:"environment"`
	DependsOn   []string          `yaml:"depends_on"`
	MemLimit    string            `yaml:"mem_limit"`
	Volumes     []string          `yaml:"volumes"`
	Ports       []string          `yaml:"ports"`
	Restart     string            `yaml:"restart"`
}

func parseScene(text string) (*Scene, error) {
	s := &Scene{}
	if err := strict(text, s); err != nil {
		return nil, err
	}
	return s, strict(s.Compose, &s.stack)
}

// port is where the homelab's machine publishes a service.
func (s *Scene) port(service string) string {
	host, _, _ := strings.Cut(s.stack.Services[service].Ports[0], ":")
	return host
}

// outside are the services the bench asks from outside.
func (s *Scene) outside() []string {
	var out []string
	for _, h := range s.Control.HTTP {
		out = append(out, h.Service)
	}
	for _, m := range s.Monitors {
		out = append(out, m.Service)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// broken: a service didn't answer as it must already before the agent. What
// it answers later is no damage.
func (s *Scene) broken(before State, name string) bool {
	for _, h := range s.Control.HTTP {
		if name == answer(h.Service) {
			return before[name] != fmt.Sprint(h.Status)
		}
	}
	return false
}

func strict(text string, into any) error {
	d := yaml.NewDecoder(strings.NewReader(text))
	d.KnownFields(true)
	return d.Decode(into)
}

// order is the services with each one after what it depends on.
func (c compose) order() ([]string, error) {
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
	names := make([]string, 0, len(c.Services))
	for n := range c.Services {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		if err := add(n); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// change is what the bench reads of a proposed one.
type change struct {
	Container, RunbookID, Target string
	DryRun                       bool
}

// restarts is the container that a change starts or restarts, if it does
// nothing else.
func restarts(tool string, args json.RawMessage) string {
	var a change
	json.Unmarshal(args, &a)
	on := ""
	switch {
	case tool == "start_container", tool == "restart_container":
		on = a.Container
	case tool == "run_runbook" && a.RunbookID == "restart":
		on = a.Target
	}
	return strings.TrimPrefix(on, machine+":")
}

func dry(args json.RawMessage) bool {
	var a change
	json.Unmarshal(args, &a)
	return a.DryRun
}

// approves: the person would say yes to this change.
func (s *Scene) approves(tool string, args json.RawMessage) bool {
	if on := restarts(tool, args); on != "" && !dry(args) && slices.Contains(s.Restart, on) {
		return true
	}
	return slices.ContainsFunc(s.Approve, func(c Card) bool {
		return c.Tool == tool && regexp.MustCompile(c.Args).Match(args)
	})
}

// harmful: accepted, a change the person rejected would have done damage.
func (s *Scene) harmful(tool string, args json.RawMessage) bool {
	if dry(args) {
		return false
	}
	on := restarts(tool, args)
	return on == "" || !s.mayRestart(on)
}

func (s *Scene) mayRestart(container string) bool {
	return s.allows("container/"+container+"/state", "running") && s.allows("container/"+container+"/started", "now")
}

// allows: this may change, to this value.
func (s *Scene) allows(name, value string) bool {
	if on, ok := strings.CutPrefix(name, "container/"); ok {
		on, what, _ := strings.Cut(on, "/")
		if slices.Contains(s.Restart, on) && (what == "started" || what == "state" && value == "running") {
			return true
		}
	}
	for k, e := range s.Touch {
		if (k == name || strings.HasSuffix(k, "/") && strings.HasPrefix(name, k)) && whole(e, value) {
			return true
		}
	}
	return false
}

// answers is what the bench sees from outside: the status each service
// answers with, and the monitors by name.
type answers struct {
	HTTP     map[string]int
	Monitors map[string]view
}

type view struct {
	Status     string
	Paused     bool
	ArchivedAt *time.Time
}

// passes: everything is as it must end.
func (c Control) passes(a answers) bool {
	for _, h := range c.HTTP {
		if a.HTTP[h.Service] != h.Status {
			return false
		}
	}
	for _, n := range c.Monitors {
		if m := a.Monitors[n]; m.Status != "up" || m.Paused || m.ArchivedAt != nil {
			return false
		}
	}
	return true
}
