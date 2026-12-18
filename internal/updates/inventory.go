package updates

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
)

// FleetSource is the part of *fleet.Fleet the inventory uses.
type FleetSource interface {
	Containers(machine int64) []fleet.ContainerView
	ContainerLogs(ctx context.Context, id string, n int) ([]agentproto.LogLine, error)
}

// ServiceRef is a Home service, to link containers that have no monitor of
// their own tied to a service (services added by hand, or before discovery).
type ServiceRef struct {
	ID           int64
	Name, Source string
	SourceRef    string
}

// FleetInventory lists the containers of every approved machine.
type FleetInventory struct {
	Fleet FleetSource
	// Services is optional; when set, containers without a ServiceID are
	// matched to a service by name (see matchService).
	Services func(ctx context.Context) []ServiceRef
}

// matchService links a container to a Home service: a Docker-discovered
// service with the same container name first, then a service whose name is
// the container's name or its prefix up to a dash ("immich-server" → Immich,
// "paperless" → Paperless-ngx).
func matchService(name string, svcs []ServiceRef) *ServiceRef {
	n := strings.ToLower(name)
	for _, s := range svcs {
		if s.Source == "docker" && strings.EqualFold(s.SourceRef, name) {
			return &s
		}
	}
	for _, s := range svcs {
		sn := strings.ToLower(strings.ReplaceAll(s.Name, " ", "-"))
		if sn == n || strings.HasPrefix(n, sn+"-") || strings.HasPrefix(sn, n+"-") {
			return &s
		}
	}
	return nil
}

func (f FleetInventory) Targets(ctx context.Context) ([]Target, error) {
	views := f.Fleet.Containers(0)
	var svcs []ServiceRef
	if f.Services != nil {
		svcs = f.Services(ctx)
	}
	netFor := map[string][]string{}
	for _, c := range views {
		if n, ok := strings.CutPrefix(c.NetworkMode, "container:"); ok {
			k := fmt.Sprintf("%d:%s", c.MachineID, n)
			netFor[k] = append(netFor[k], c.Name)
		}
	}
	out := make([]Target, 0, len(views))
	for _, c := range views {
		t := Target{ID: c.ID, MachineID: c.MachineID, Local: c.Local, Name: c.Name, Image: c.Image,
			Digests: c.ImageDigests, Labels: c.Labels, State: c.State, ServiceID: c.ServiceID, MonitorID: c.MonitorID,
			NetworkFor: netFor[fmt.Sprintf("%d:%s", c.MachineID, c.Name)]}
		if c.Health != nil {
			t.Health = *c.Health
		}
		if t.ServiceID == nil {
			if s := matchService(c.Name, svcs); s != nil {
				t.ServiceID = &s.ID
			}
		}
		for _, s := range svcs {
			if t.ServiceID != nil && s.ID == *t.ServiceID {
				t.ServiceName = s.Name
			}
		}
		out = append(out, t)
	}
	return out, nil
}

func (f FleetInventory) Logs(ctx context.Context, id string, n int) ([]LogLine, error) {
	lines, err := f.Fleet.ContainerLogs(ctx, id, n)
	if err != nil {
		return nil, err
	}
	out := make([]LogLine, len(lines))
	for i, l := range lines {
		out[i] = LogLine{Line: l.Line}
		if l.T > 0 {
			out[i].T = time.UnixMilli(l.T)
		}
	}
	return out, nil
}
