package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/farravid/farranest/internal/agentes"
	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/config"
	"github.com/farravid/farranest/internal/demo"
	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/homelab"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/proxmox"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

type homelabDeps struct {
	cfg    *config.Config
	st     *store.Store
	set    *settings.Service
	agents *agentes.Runner
	out    *outbound.Registry
	fl     *fleet.Fleet
	disc   *discovery.Runner
	doer   caller.Doer
	hub    *events.Hub
	audit  *audit.Log
	rev    *review.Store
	marks  *handsoff.Marks
	log    *slog.Logger
}

// newHomelab wires phase 7 (ARCHITECTURE.md, «Homelab facts»). It starts after
// AddRoutes, because it calls the API.
func newHomelab(d homelabDeps) *homelab.Service {
	if d.cfg.Demo {
		demo.SeedRoutes(d.disc)
	}
	svc := &homelab.Service{DB: d.st.DB, Publish: d.hub.Publish, Subscribe: d.hub.Subscribe, Doer: d.doer, Review: d.rev, HandsOff: d.marks, Log: d.log,
		Audit: func(ctx context.Context, actor, action, target, summary string) {
			d.audit.Record(ctx, actor, action, target, summary, nil)
		},
		Facts: func(ctx context.Context) (homelab.Facts, error) { return homelabFacts(ctx, d) }}
	d.rev.HandleUndo("homelab.parents", svc.UndoParents)
	return svc
}

// homelabFacts gathers what the map is built from: the fleet directly, the
// rest through the API as Farranest itself (read only).
func homelabFacts(ctx context.Context, d homelabDeps) (homelab.Facts, error) {
	f := homelab.Facts{Now: time.Now(), Containers: map[int64][]fleet.ContainerView{}, Units: map[int64][]agentproto.Unit{}, Monitors: map[int64]homelab.Monitor{}}
	f.Machines = d.fl.Machines()
	for _, m := range f.Machines {
		f.Containers[m.ID] = d.fl.Containers(m.ID)
		if u, err := d.fl.Units(m.ID); err == nil {
			f.Units[m.ID] = u
		}
	}
	f.Egress = d.fl.Egress(ctx)
	f.Routes = d.disc.Routes()
	get := func(path string, out any) {
		st, body, err := d.doer.Do(ctx, caller.System("read"), "GET", path, nil, nil)
		if err == nil && st == 200 {
			json.Unmarshal(body, out)
		}
	}
	var devs []struct {
		MAC, IP, Name, Hostname, Vendor, Group string
		Online                                 bool
		LastSeen                               time.Time
	}
	get("/api/v1/devices?filter=all", &devs)
	for _, x := range devs {
		f.Devices = append(f.Devices, homelab.Device{MAC: x.MAC, IP: x.IP, Name: x.Name, Hostname: x.Hostname, Vendor: x.Vendor, Group: x.Group, Online: x.Online, LastSeen: x.LastSeen})
	}
	var scanner struct {
		Subnets []string `json:"subnets"`
	}
	get("/api/v1/network/scanner", &scanner)
	f.Subnets = scanner.Subnets
	var svcs []struct {
		ID                                 int64
		Name, URL, Icon, Source, SourceRef string
		MonitorID                          *int64
	}
	get("/api/v1/services", &svcs)
	for _, s := range svcs {
		f.Services = append(f.Services, homelab.InicioService{ID: s.ID, Name: s.Name, URL: s.URL, Icon: s.Icon, Source: s.Source, SourceRef: s.SourceRef, MonitorID: s.MonitorID})
	}
	var mons []struct {
		ID          int64
		Name        string
		Status      string
		LastMessage string
		ParentIDs   []int64
	}
	get("/api/v1/monitors?all=1", &mons)
	for _, m := range mons {
		f.Monitors[m.ID] = homelab.Monitor{ID: m.ID, Name: m.Name, Status: m.Status, Message: m.LastMessage, ParentIDs: m.ParentIDs}
	}
	return f, nil
}

// machineRefs gives the Proxmox module the machines it links to its guests.
func machineRefs(ms []fleet.NamedMachine) []proxmox.MachineRef {
	out := make([]proxmox.MachineRef, 0, len(ms))
	for _, m := range ms {
		out = append(out, proxmox.MachineRef{ID: m.ID, Name: m.Name, Hostname: m.Hostname, MonitorID: m.MonitorID, Power: m.Power, PowerSet: m.PowerSet, MACs: m.MACs, ContestedMACs: m.ContestedMACs})
	}
	return out
}
