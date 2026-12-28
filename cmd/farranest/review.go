package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentes"
	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/appedit"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/diagnose"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/homelab"
	"github.com/farravid/farranest/internal/housereview"
	"github.com/farravid/farranest/internal/network"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/proxmox"
	"github.com/farravid/farranest/internal/schedule"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/uptime"
	"github.com/farravid/farranest/internal/vigilante"
)

type reviewDeps struct {
	st      *store.Store
	set     *settings.Service
	agents  *agentes.Runner
	doer    caller.Doer
	fl      *fleet.Fleet
	engine  *uptime.Engine
	px      *proxmox.Service
	homelab *homelab.Service
	netw    *network.Service
	disp    *notify.Dispatcher
	log     *slog.Logger
}

// newReview wires the house review (internal/housereview).
func newReview(d reviewDeps) *housereview.Service {
	who := caller.Agent(housereview.Agent, "read", "logs")
	diag := diagnose.New(d.doer, time.Now)
	return &housereview.Service{
		Store:  housereview.Store{S: d.st},
		Gather: func(ctx context.Context) housereview.House { return gatherHouse(ctx, d) },
		Series: func(ctx context.Context, machine int64, keys []string) ([]fleet.Point, error) {
			out, err := d.fl.Series(ctx, machine, "30d", keys)
			return out.Points, err
		},
		Logs: func(ctx context.Context, machine int64, container string, q agentproto.LookLogsArgs) (agentproto.LookLogs, error) {
			if container != "" {
				return d.fl.LookContainerLogs(ctx, container, q)
			}
			return d.fl.LookLogs(ctx, machine, q)
		},
		Health: func(ctx context.Context, container string) (*agentproto.LookHealth, error) {
			l, err := d.fl.LookContainer(ctx, container)
			return l.Health, err
		},
		Diagnose: func(ctx context.Context, machine int64) (abnormal, unread []string, err error) {
			rep, err := diag.Diagnose(ctx, who, diagnose.Subject{Kind: "machine", ID: fmt.Sprint(machine)})
			if err != nil {
				return nil, nil, err
			}
			return rep.Abnormal, rep.Unread, nil
		},
		Remedies: func(ctx context.Context, machine int64) (out []housereview.Remedy) {
			for _, r := range vigilante.Remedies(ctx, d.doer, who, machine) {
				out = append(out, housereview.Remedy{ID: r.ID, Name: r.Name, Title: r.Title})
			}
			return out
		},
		PrepareEdit: func(ctx context.Context, container string, in *appedit.Input) (string, error) {
			return vigilante.PrepareEdit(ctx, d.doer, who, container, in)
		},
		PrepareCommand: func(ctx context.Context, machine int64, command, why string) (string, string, string, string, error) {
			p, err := vigilante.PrepareCommand(ctx, d.doer, who, machine, command, why)
			return p.Machine, p.SHA256, p.Seen, p.Why, err
		},
		Agents: d.agents,
		AIOn:   func() bool { e := d.agents.Endpoint(housereview.Agent); return e.Enabled && e.Model != "" },
		Daily: func() schedule.Daily {
			return d.agents.Store.Daily(housereview.Agent, schedule.Location(d.set.Get().General.Timezone))
		},
		Notify:  d.disp.Send,
		PageURL: d.disp.PageURL,
		Lang:    func() string { return d.set.Get().General.Lang() },
		Log:     d.log,
	}
}

func gatherHouse(ctx context.Context, d reviewDeps) housereview.House {
	backups, px := d.fl.Backups(), d.px.View(ctx)
	h := housereview.House{Machines: d.fl.Machines(), Containers: d.fl.Containers(0), Monitors: d.engine.Views(),
		Jobs: backups.Jobs, Stores: backups.Stores, BackupErrors: backups.Errors, Proxmox: px.State, Guests: px.Guests}
	for _, a := range px.Ambiguous {
		h.Unlinked = append(h.Unlinked, a.MachineID)
	}
	var err error
	if h.Repos, err = d.fl.Repos(ctx); err != nil {
		h.ReposUnread = "The backup repositories could not be read"
	}
	devs, err := d.netw.Devices(ctx, "", "")
	if err != nil {
		h.NamesUnread = "The devices of the network could not be read"
	}
	for _, x := range devs {
		h.Names = append(h.Names, x.Hostname, x.Name)
	}
	// What a route leads to may be on a machine that does not answer.
	h.RoutesUnread = h.NamesUnread
	for _, m := range h.Machines {
		if !housereview.Answers(m, time.Now()) && m.Status != "pending" {
			h.RoutesUnread = "The routes of the proxy may lead to a machine that does not answer"
		}
	}
	for _, n := range d.homelab.Graph().Nodes {
		if n.Kind == "route" && n.StatusText != nil && strings.HasPrefix(*n.StatusText, "Can't find ") {
			h.Routes = append(h.Routes, housereview.Route{Host: n.Label, Text: *n.StatusText})
		}
	}
	return h
}
