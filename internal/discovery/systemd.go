package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/hostscan"
)

// Systemd reads hostscan.json, written on the host by `farranest hostscan`.
type Systemd struct {
	Path     string
	HostName func() string // host for the card link; checks use host.docker.internal
}

func (s *Systemd) Kind() string { return "systemd" }

// CheckHost reaches the host from inside the container (compose maps it with
// extra_hosts: host.docker.internal:host-gateway).
const CheckHost = "host.docker.internal"

func (s *Systemd) Discover(ctx context.Context) ([]Candidate, error) {
	b, err := os.ReadFile(s.Path)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: install the farranest-hostscan timer on the host (see the README): %w", s.Path, err)
	}
	var rep hostscan.Report
	if err := json.Unmarshal(b, &rep); err != nil {
		return nil, fmt.Errorf("%s is not a valid report: %w", s.Path, err)
	}
	if time.Since(rep.GeneratedAt) > time.Hour {
		return nil, fmt.Errorf("%s is more than an hour old: the farranest-hostscan timer is not running", s.Path)
	}
	host := CheckHost
	if s.HostName != nil && s.HostName() != "" {
		host = s.HostName()
	}
	var out []Candidate
	for _, u := range rep.Units {
		var ports []string
		port := 0
		for _, p := range u.Ports {
			ports = append(ports, fmt.Sprintf("%d/%s", p.Port, p.Proto))
			if port == 0 && !p.Loopback() {
				port = p.Port
			}
		}
		if port == 0 {
			continue // only on loopback: not reachable from the container
		}
		short := strings.TrimSuffix(u.Unit, ".service")
		name := titleCase(short)
		if u.Description != "" && len(u.Description) <= 40 {
			name = u.Description
		}
		out = append(out, Candidate{
			Name: name, URL: fmt.Sprintf("http://%s:%d", host, port), Icon: short,
			Source: "systemd", SourceRef: u.Unit, Unit: u.Unit, Ports: ports,
			CheckURL: fmt.Sprintf("tcp://%s:%d", CheckHost, port),
		})
	}
	return out, nil
}
