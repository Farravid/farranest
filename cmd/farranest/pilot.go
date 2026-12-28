package main

import (
	"context"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentes"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/config"
	"github.com/farravid/farranest/internal/demo"
	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/homelab"
	"github.com/farravid/farranest/internal/hostcompose"
	"github.com/farravid/farranest/internal/httpapi"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilot"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/schedule"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

type pilotDeps struct {
	cfg     *config.Config
	st      *store.Store
	set     *settings.Service
	agents  *agentes.Runner
	out     *outbound.Registry
	fl      *fleet.Fleet
	disc    *discovery.Runner
	doer    caller.Doer
	hub     *events.Hub
	audit   *audit.Log
	rev     *review.Store
	marks   *handsoff.Marks
	disp    *notify.Dispatcher
	homelab *homelab.Service
	log     *slog.Logger
}

// newPilot wires phase 8 (ARCHITECTURE.md, phase 8, the autopilot).
func newPilot(ctx context.Context, d pilotDeps) *pilot.Pilot {
	set := d.set
	p := &pilot.Pilot{DB: d.st.DB, Doer: d.doer, ReadOnly: d.cfg.ReadOnly, Review: d.rev, HandsOff: d.marks, Audit: d.audit, Log: d.log,
		Settings: func() settings.Pilot { return set.Get().Pilot },
		Update: func(ctx context.Context, fn func(*settings.Pilot) error) (any, error) {
			prev, err := set.Update(ctx, func(a *settings.All) error { return fn(&a.Pilot) })
			return prev, err
		},
		Notify:    d.disp.Send,
		Publish:   d.hub.Publish,
		Subscribe: d.hub.Subscribe,
		PublicURL: func() string { return set.Get().General.PublicURL },
		Language:  func() string { return set.Get().General.Lang() },
		Labels: func(id string) map[string]string {
			mid, name := d.fl.ParseContainerID(id)
			for _, c := range d.fl.Containers(mid) {
				if c.Name == name {
					return c.Labels
				}
			}
			return nil
		},
		Composes: func() map[string]pilot.ComposeLoc {
			out := map[string]pilot.ComposeLoc{}
			for _, c := range d.fl.Containers(0) {
				wd := c.Labels["com.docker.compose.project.working_dir"]
				var files []string
				for _, f := range strings.Split(c.Labels["com.docker.compose.project.config_files"], ",") {
					if f = strings.TrimSpace(f); f == "" || wd == "" && !path.IsAbs(f) {
						continue
					}
					if !path.IsAbs(f) {
						f = path.Join(wd, f)
					}
					files = append(files, f)
				}
				if len(files) > 0 {
					out[fmt.Sprintf("%d:%s", c.MachineID, c.Name)] = pilot.ComposeLoc{MachineID: c.MachineID, Files: files, Service: c.Labels["com.docker.compose.service"]}
				}
			}
			return out
		},
		ComposeKept: func(ctx context.Context, loc pilot.ComposeLoc) (bool, bool) {
			hc := hostcompose.Client{Call: d.fl.Call}
			return pilot.KeptAny(loc.Files, func(f string) (bool, error) { return hc.HasService(ctx, loc.MachineID, f, loc.Service) })
		},
		LocalMachine: d.fl.LocalID,
		ProxyHosts: func() map[string]bool {
			out := map[string]bool{}
			for _, r := range d.disc.Routes() {
				out[strings.ToLower(r.Host)] = true
			}
			return out
		},
		Changes: func(ctx context.Context, since time.Time) []pilot.DigestChange {
			if d.homelab == nil {
				return nil
			}
			list, err := d.homelab.Changes(ctx, since, 200, "")
			if err != nil {
				return nil
			}
			out := make([]pilot.DigestChange, 0, len(list))
			for _, c := range list {
				out = append(out, pilot.DigestChange{At: c.At, Summary: c.Summary})
			}
			return out
		},
		// The pilot uses the AI only when it lives at home, unless the person
		// allowed an outside one.
		AI: func() (pilot.Suggester, pilot.AIInfo) {
			all := set.Get()
			a := d.agents.Endpoint("inventory")
			base := perfiles.Dest(a.Provider, a.BaseURL)
			if !a.Enabled || a.Model == "" || base == "" {
				return nil, pilot.AIInfo{}
			}
			model := a.Model
			local := outbound.IsLocal(urlHost(base))
			info := pilot.AIInfo{Available: true, Local: local, Model: &model}
			if !local && (!all.Pilot.AllowExternalAI || all.Airgap) {
				return nil, info
			}
			if d.cfg.Demo {
				return demo.PilotAI{}, info
			}
			return pilot.AISuggester{Agents: d.agents}, info
		},
	}
	p.AIDaily = func() schedule.Daily {
		return d.agents.Store.Daily("inventory", schedule.Location(set.Get().General.Timezone))
	}
	p.Init()
	if d.cfg.Demo {
		demo.SeedPilot(ctx, d.st.DB, d.rev, time.Now())
	}
	return p
}

func pilotRoutes(p *pilot.Pilot) []httpapi.Route {
	var out []httpapi.Route
	for _, r := range p.Routes() {
		out = append(out, httpapi.Route{Method: r.Method, Path: r.Path, Scopes: []string{r.Scope}, PersonOnly: r.PersonOnly, Tag: "Pilot",
			Summary: r.Summary, OperationID: r.OperationID, Request: arraySchema(r.Request), Response: arraySchema(r.Response), Handle: r.Handler})
	}
	return out
}
