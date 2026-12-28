package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentes"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/memory"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilot"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/vigilante"
)

// newAgents is the runner every AI agent calls through (ARCHITECTURE.md,
// "Agents and profiles"): the connection of Settings › AI it chose, behind
// the AI gate (airgap and "Outgoing connections"), and its activity.
func newAgents(set *settings.Service, prof *perfiles.Store, out *outbound.Registry) *agentes.Runner {
	return &agentes.Runner{Store: prof, Reveal: set.Reveal,
		AI:   func() settings.AI { return set.Get().AI },
		HTTP: func(timeout time.Duration) *http.Client { return gatedAI(out, timeout) }}
}

// aiDestinations lists, for "Outgoing connections", the servers of the
// connections of Settings › AI: the default one as "ai", the others under
// "ai:<host:port>", where the AI gate counts their last contact.
func aiDestinations(set *settings.Service) []outbound.Destination {
	a := set.Get().AI
	def, _ := a.Conn(a.Default)
	base := perfiles.Dest(def.Provider, def.BaseURL)
	seen := map[string]bool{}
	var out []outbound.Destination
	if base != "" {
		seen[outbound.Host(base)] = true
		out = append(out, outbound.Destination{ID: "ai", Destination: outbound.Host(base), Purpose: fmt.Sprintf("AI: connection “%s” (the default one)", def.Name),
			Module: "ai", Optional: !outbound.IsLocal(urlHost(base)), Enabled: a.Enabled})
	}
	for _, c := range a.Conns {
		dest := perfiles.Dest(c.Provider, c.BaseURL)
		host := outbound.Host(dest)
		if dest == "" || seen[host] {
			continue
		}
		seen[host] = true
		out = append(out, outbound.Destination{ID: "ai:" + host, Destination: host, Purpose: fmt.Sprintf("AI: connection “%s”", c.Name),
			Module: "ai", Optional: !outbound.IsLocal(urlHost(dest)), Enabled: a.Enabled})
	}
	return out
}

// newVigilante gives the agents their tools (the MCP server to read, the
// pilot to act) and wires the vigilante to the pilot (ARCHITECTURE.md,
// "Agents and profiles" and "Watchdog"): while it has an incident
// in hand the pilot's rule waits; a person's "no" to an action an agent
// asked for is a correction of that agent; the brake goes to its activity.
func newVigilante(st *store.Store, doer caller.Doer, agents *agentes.Runner, prof *perfiles.Store, tools *mcp.Server, pl *pilot.Pilot, mem *memory.Memory,
	fl *fleet.Fleet, hub *events.Hub, log *slog.Logger) *vigilante.Vigilante {
	agents.Tools, agents.Pilot = tools, pl
	v := &vigilante.Vigilante{DB: st.DB, Doer: doer, Agents: agents, Subscribe: hub.Subscribe, Publish: hub.Publish,
		LocalMachine: fl.LocalID, Log: log,
		On: func() bool { e := agents.Endpoint(vigilante.Agent); return e.Enabled && e.Model != "" }}
	pl.Defer = v.Defer
	pl.Verified = func(ctx context.Context, id int64) { go mem.Learn(context.WithoutCancel(ctx), id) }
	pl.Unfixed = mem.Failed
	pl.Overridden = func(ctx context.Context, a *pilot.Action, kind, by string) {
		summary := fmt.Sprintf("Undid “%s”", a.Title)
		if kind == "rejected" {
			summary = fmt.Sprintf("Rejected “%s”", a.Title)
		}
		prof.CorrectAction(ctx, a.ID, "action_"+kind, by, summary, "/agents")
	}
	pl.OnBrake = func(ctx context.Context, source, _ string) {
		id := strings.TrimPrefix(source, "agent:")
		p, ok := perfiles.Get(id)
		if !ok {
			return
		}
		prof.Record(ctx, perfiles.Activity{Agent: id, Mode: p.Modes[0].ID, Link: "/agents/" + id, Model: perfiles.ByRules, Verdict: "braked",
			Subject: fmt.Sprintf("Brake: its last %d automatic actions fixed nothing", pilot.BrakeAfter)})
	}
	return v
}
