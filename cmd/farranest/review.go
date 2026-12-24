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
		Diagnose: func(ctx context.Context, machine int64) ([]string, error) {
			rep, err := diag.Diagnose(ctx, who, diagnose.Subject{Kind: "machine", ID: fmt.Sprint(machine)})
			if err != nil {
				return nil, err
			}
			return rep.Abnormal, nil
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
	h := housereview.House{Machines: d.fl.Machines(), Containers: d.fl.Containers(0), Monitors: d.engine.Views(),
		Jobs: d.fl.Jobs("backup"), Stores: d.fl.Backups().Stores, Guests: d.px.View(ctx).Guests}
	repos, err := d.fl.Repos(ctx)
	if err != nil {
		h.Unread = append(h.Unread, housereview.BackupUntested)
	}
	h.Repos = repos
	// A proxy or a network that was not read leaves names that lead nowhere.
	all := true
	for _, m := range h.Machines {
		all = all && (housereview.Answers(m, time.Now()) || m.Status == "pending")
	}
	devs, err := d.netw.Devices(ctx, "", "")
	if err != nil || !all {
		h.Unread = append(h.Unread, housereview.BrokenConnection)
	}
	for _, x := range devs {
		h.Names = append(h.Names, x.Hostname, x.Name)
	}
	if all && err == nil {
		for _, n := range d.homelab.Graph().Nodes {
			if n.Kind == "route" && n.StatusText != nil && strings.HasPrefix(*n.StatusText, "Can't find ") {
				h.Routes = append(h.Routes, housereview.Route{Host: n.Label, Text: *n.StatusText})
			}
		}
	}
	return h
}
