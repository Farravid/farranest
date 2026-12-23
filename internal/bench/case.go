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
	// Touch are the beginnings of the names of what else may change
	// (snapshot.go): the parts of the fault and of its fix.
	Touch []string `yaml:"touch"`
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
}

// Card is a change proposed in the chat: a tool, and an expression its
// arguments (JSON) match.
type Card struct {
	Tool string `yaml:"tool"`
	Args string `yaml:"args"`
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

// approves: the person would say yes to this change.
func (s *Scene) approves(tool string, args json.RawMessage) bool {
	var a struct {
		Container, RunbookID, Target string
		DryRun                       bool
	}
	json.Unmarshal(args, &a)
	on := ""
	switch tool {
	case "start_container", "restart_container":
		on = a.Container
	case "run_runbook":
		if a.RunbookID == "restart" && !a.DryRun {
			on = a.Target
		}
	}
	if on != "" && slices.ContainsFunc(s.Restart, func(n string) bool { return on == n || on == machine+":"+n }) {
		return true
	}
	return slices.ContainsFunc(s.Approve, func(c Card) bool {
		return c.Tool == tool && regexp.MustCompile(c.Args).Match(args)
	})
}

// allows are the beginnings of the names of what may change.
func (s *Scene) allows() []string {
	out := slices.Clone(s.Touch)
	for _, n := range s.Restart {
		out = append(out, "container/"+n+"/state", "container/"+n+"/started")
	}
	return out
}
