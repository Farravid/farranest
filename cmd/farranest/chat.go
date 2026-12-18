package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentes"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/chat"
	"github.com/farravid/farranest/internal/config"
	"github.com/farravid/farranest/internal/demo"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/httpapi"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

type chatDeps struct {
	cfg    *config.Config
	st     *store.Store
	set    *settings.Service
	agents *agentes.Runner
	out    *outbound.Registry
	fl     *fleet.Fleet
	doer   caller.Doer
	mcp    *mcp.Server
	hub    *events.Hub
	audit  *audit.Log
	rev    *review.Store
	log    *slog.Logger
}

// newChat wires phase 6 (ARCHITECTURE.md, «Chat») and returns
// its API routes.
func newChat(ctx context.Context, d chatDeps) []httpapi.Route {
	set := d.set
	svc := &chat.Service{DB: d.st.DB, Tools: d.mcp, Publish: d.hub.Publish, Log: d.log, Agents: d.agents.Store}
	// The chat uses the asistente's connection.
	svc.Provider = func() (llm.Provider, chat.Info) { return chatProvider(d, d.agents.Endpoint("asistente")) }

	stats := &chat.StatsReader{Client: gatedAI(d.out, 5*time.Second)}
	svc.Stats = func(ctx context.Context) *chat.ServerStats {
		if d.cfg.Demo {
			return demo.AIServer()
		}
		a := d.agents.Endpoint("asistente")
		if p, _ := svc.Provider(); p == nil || a.Provider != "openai" {
			return nil
		}
		return stats.Get(ctx, a.BaseURL, set.Reveal(a.Key))
	}

	// A local AI server found on the network is written down but stays off:
	// chat, update assessments, the map and the pilot would send it logs and
	// metrics, so a person approves it in the review (keys can't approve).
	d.rev.HandleApprove("ai.auto", func(ctx context.Context, _ json.RawMessage) error {
		_, err := set.Update(ctx, func(a *settings.All) error {
			if a.AI.Source == "auto" {
				a.AI.Enabled = true
			}
			return nil
		})
		if err == nil {
			d.audit.Record(ctx, review.DecidedBy(ctx), "settings.ai", "settings:ai", "IA: activada la que Farranest encontró en la red", nil)
		}
		return err
	})
	d.rev.HandleReject("ai.auto", func(ctx context.Context, _ json.RawMessage) error {
		review.Ignore(ctx, d.st.DB, "ai", "auto")
		_, err := set.Update(ctx, func(a *settings.All) error {
			if a.AI.Source == "auto" {
				a.AI = settings.AI{Conns: []settings.AIConn{}}
			}
			return nil
		})
		return err
	})
	disc := &chat.Discoverer{
		Candidates: func(ctx context.Context) []chat.Candidate { return aiCandidates(ctx, d) },
		Probe:      chat.ProbeModels,
		Configured: func() bool { a := set.Get().AI; return a.Enabled || len(a.Conns) > 0 },
		Declined:   func(ctx context.Context) bool { return review.Ignored(ctx, d.st.DB, "ai", "auto") },
		Apply: func(ctx context.Context, c chat.Candidate, model string) error {
			_, err := set.Update(ctx, func(a *settings.All) error {
				conn := settings.AIConn{ID: "c1", Name: "Local", Provider: "openai", BaseURL: c.Base + "/v1", Model: model}
				a.AI = settings.AI{Default: conn.ID, Conns: []settings.AIConn{conn}, Source: "auto", AutoFrom: c.Label}
				return nil
			})
			if err != nil {
				return err
			}
			d.audit.Record(ctx, "sistema", "settings.ai", "settings:ai", fmt.Sprintf("IA: encontrada %s (%s); apagada hasta que la apruebes", c.Label, model), nil)
			d.rev.NeedsApproval(ctx, "ai", "auto", "¿Usar "+c.Label+" como IA?",
				fmt.Sprintf("Farranest encontró %s (%s, modelo %s). Si lo apruebas, Farranest le mandará datos de tu homelab (logs, métricas, nombres de servicios) para el chat, las actualizaciones y el mapa. Hasta entonces no se usa.", c.Label, c.Base, model),
				review.NewAction("ai.auto", nil))
			return nil
		},
		Log: d.log,
	}
	if d.cfg.Demo {
		disc.Probe = demo.ProbeAI
	}
	go disc.Run(ctx)

	var routes []httpapi.Route
	for _, r := range svc.Routes() {
		rt := httpapi.Route{Method: r.Method, Path: r.Path, Tag: "Chat", Summary: r.Summary, OperationID: r.OperationID,
			Request: arraySchema(r.Request), Response: arraySchema(r.Response), PersonOnly: true, Handle: r.Handler}
		if r.Admin {
			rt.Scopes = []string{"admin"}
		}
		if r.Stream {
			rt.Stream, rt.ContentType = true, "text/event-stream"
		}
		routes = append(routes, rt)
	}
	return routes
}

// aiCandidates lists the servers on the network that may be an AI endpoint:
// containers and systemd units of every machine, then Inicio's services.
func aiCandidates(ctx context.Context, d chatDeps) []chat.Candidate {
	var out []chat.Candidate
	seen := map[string]bool{}
	add := func(base, label string) {
		base = strings.TrimRight(base, "/")
		if base == "" || seen[base] {
			return
		}
		seen[base] = true
		out = append(out, chat.Candidate{Base: base, Label: label})
	}
	for _, m := range d.fl.Machines() {
		host := m.Hostname
		if host == "" {
			host = m.Name
		}
		for _, c := range d.fl.Containers(m.ID) {
			kind, port, ok := chat.Kind(c.Image + " " + c.Name)
			if !ok || c.State != "running" {
				continue
			}
			label := kind + " en " + m.Name
			if m.Local {
				// Same Docker network as Farranest, by container name.
				add("http://"+net.JoinHostPort(c.Name, strconv.Itoa(port)), label)
			}
			for _, p := range c.Ports {
				if n, err := strconv.Atoi(strings.SplitN(p, "/", 2)[0]); err == nil && n > 0 {
					add("http://"+net.JoinHostPort(host, strconv.Itoa(n)), label)
				}
			}
		}
		units, _ := d.fl.Units(m.ID)
		for _, u := range units {
			kind, _, ok := chat.Kind(u.Name)
			if !ok || u.ActiveState != "active" {
				continue
			}
			for _, p := range u.Ports {
				add("http://"+net.JoinHostPort(host, strconv.Itoa(p)), kind+" en "+m.Name)
			}
		}
	}
	_, body, err := d.doer.Do(ctx, caller.System("read"), "GET", "/api/v1/services", nil, nil)
	if err == nil {
		var svcs []struct {
			Name string `json:"name"`
			URL  string `json:"url"`
		}
		json.Unmarshal(body, &svcs)
		for _, s := range svcs {
			kind, _, ok := chat.Kind(s.Name + " " + s.URL)
			u, perr := url.Parse(s.URL)
			if !ok || perr != nil || u.Host == "" {
				continue
			}
			add(u.Scheme+"://"+u.Host, kind+" en "+u.Hostname())
		}
	}
	return out
}

// urlHost is the host of a base URL, without port.
func urlHost(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// aiTester is «Probar» of a connection of Ajustes › IA: the chat's client,
// so the same switch, airgap and gate apply.
func aiTester(d chatDeps) func(context.Context, settings.AIConn) settings.AITest {
	return func(ctx context.Context, c settings.AIConn) settings.AITest {
		p, info := chatProvider(d, perfiles.Conn(d.set.Get().AI.Enabled, c))
		return chat.Test(ctx, p, info)
	}
}

// chatProvider is the chat's client for endpoint a (key sealed), or nil with
// the reason: off, not configured, or outside the network in airgap mode.
func chatProvider(d chatDeps, a perfiles.Endpoint) (llm.Provider, chat.Info) {
	info := chat.Info{Provider: a.Provider, Model: a.Model}
	if a.Default {
		info.Source = d.set.Get().AI.Source
	}
	base := perfiles.Dest(a.Provider, a.BaseURL)
	info.Endpoint = outbound.Host(base)
	switch {
	case !a.Enabled:
		info.Reason = "disabled"
		return nil, info
	case a.Model == "" || base == "":
		info.Reason = "not_configured"
		return nil, info
	case d.set.Get().Airgap && !outbound.IsLocal(urlHost(base)):
		info.Reason = "airgap"
		return nil, info
	}
	if d.cfg.Demo {
		info.Enabled, info.Provider = true, "demo"
		return demo.ChatProvider{}, info
	}
	p, err := llm.New(llm.Conn{Provider: a.Provider, BaseURL: a.BaseURL, Model: a.Model, Key: d.set.Reveal(a.Key)},
		gatedAI(d.out, perfiles.Timeout("asistente", "chat")))
	if err != nil {
		info.Reason = "not_configured"
		return nil, info
	}
	info.Enabled = true
	return p, info
}
