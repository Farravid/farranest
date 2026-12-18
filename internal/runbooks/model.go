// Package runbooks runs named, deterministic actions (ARCHITECTURE.md,
// «Runbooks»). A runbook acts only through caller.Doer: every step is an
// in-process API call made as whoever launched it, so it passes the same
// scopes, audit, idempotency and approvals as any request. There is no step
// that runs a command.
package runbooks

import (
	"fmt"
	"strings"
)

type Runbook struct {
	ID          string
	Name        string
	Description string
	// Scope is an extra permission the runbook demands on top of what its
	// steps need (never destructive).
	Scope string
	Steps []Step
}

// Step holds exactly one action.
type Step struct {
	Maintenance   *MaintenanceStep
	Container     *ContainerStep
	WaitContainer *WaitContainerStep
	Verify        *VerifyStep
}

type MaintenanceStep struct {
	Monitors []string
	Minutes  int
	// IDs name the monitors, since two can share a name.
	IDs []int64
}

type ContainerStep struct {
	Machine string // name or id; empty: the hub's own host
	Name    string
	Action  string // restart
}

type WaitContainerStep struct {
	Machine string
	Name    string
	Timeout int // seconds
}

type VerifyStep struct {
	Monitors []string
	Timeout  int // seconds
	IDs      []int64
}

var scopes = []string{"read", "logs", "restart", "update", "admin"}

func (s *Step) Type() string {
	switch {
	case s.Maintenance != nil:
		return "maintenance"
	case s.Container != nil:
		return "container"
	case s.WaitContainer != nil:
		return "wait_container"
	case s.Verify != nil:
		return "verify"
	}
	return ""
}

// stepScope is the permission a step needs.
func (s *Step) stepScope() string {
	if s.Maintenance != nil || s.Container != nil {
		return "restart"
	}
	return "read"
}

// Scopes is everything a caller must hold to run the runbook: the union of
// its steps' permissions plus the declared scope.
func (rb *Runbook) Scopes() []string {
	set := map[string]bool{"read": true}
	for i := range rb.Steps {
		set[rb.Steps[i].stepScope()] = true
	}
	if rb.Scope != "" {
		set[rb.Scope] = true
	}
	out := []string{}
	for _, sc := range scopes {
		if set[sc] {
			out = append(out, sc)
		}
	}
	return out
}

// MainScope is the most demanding permission, shown in the API ("restart", …).
func (rb *Runbook) MainScope() string {
	sc := rb.Scopes()
	return sc[len(sc)-1]
}

func machineText(m string) string {
	if m == "" {
		return "el host de Farranest"
	}
	return m
}

// Summary describes a step in plain words.
func (s *Step) Summary() string {
	switch {
	case s.Maintenance != nil:
		return fmt.Sprintf("Abrir mantenimiento de %d min para %s", s.Maintenance.Minutes, strings.Join(s.Maintenance.Monitors, ", "))
	case s.Container != nil:
		return fmt.Sprintf("Reiniciar el contenedor %s en %s", s.Container.Name, machineText(s.Container.Machine))
	case s.WaitContainer != nil:
		return fmt.Sprintf("Esperar a que %s esté en marcha y sano (hasta %d s)", s.WaitContainer.Name, s.WaitContainer.Timeout)
	case s.Verify != nil:
		verb := "responde"
		if len(s.Verify.Monitors) > 1 {
			verb = "responden"
		}
		return fmt.Sprintf("Cerrar el mantenimiento y comprobar que %s %s (hasta %d s)", strings.Join(s.Verify.Monitors, ", "), verb, s.Verify.Timeout)
	}
	return ""
}
