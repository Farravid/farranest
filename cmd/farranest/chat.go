package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentes"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/chat"
	"github.com/farravid/farranest/internal/demo"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilot"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
)

// newChat wires phase 6 (docs/architecture/chat.md) and returns the chat and a start
// func that looks for an AI on the network; it calls the API, so it runs after AddRoutes.
func newChat(ctx context.Context, d deps) (*chat.Service, func(context.Context)) {
	set := d.set
	svc := &chat.Service{DB: d.st.DB, Tools: d.tools, Publish: d.hub.Publish, PublishTo: d.hub.PublishTo, Ctx: ctx, Log: d.log, Agents: d.agents.Store}
	svc.Notify = func(n notify.Notification) {
		n.Click = d.disp.PageURL(n.Click)
		d.disp.Send(n)
	}
	svc.House = func(ctx context.Context, c caller.Caller, page string) string {
		now := time.Now()
		if tz, err := time.LoadLocation(set.Get().General.Timezone); err == nil && set.Get().General.Timezone != "" {
			now = now.In(tz)
		}
		return chat.House(ctx, d.doer, c, page, now)
	}
	// The chat uses the asistente's connection.
	svc.Provider = func() (llm.Provider, chat.Info) { return chatProvider(d, d.agents.Endpoint("assistant")) }

	stats := &chat.StatsReader{Client: gatedAI(d.out, 5*time.Second)}
	svc.Stats = func(ctx context.Context) *chat.ServerStats {
		if d.cfg.Demo {
			return demo.AIServer()
		}
		a := d.agents.Endpoint("assistant")
		if p, _ := svc.Provider(); p == nil || a.Provider != "openai" {
			return nil
		}
		return stats.Get(ctx, a.BaseURL, set.Reveal(settings.FieldAIKey, a.Key))
	}

	// A local AI server found on the network is written down but stays off:
	// chat, update assessments, the map and the pilot would send it logs and
	// metrics, so a person approves it in the review (keys can't approve).
	found := func(a settings.AI, data json.RawMessage) bool {
		var c settings.AIConn
		json.Unmarshal(data, &c)
		now, ok := a.Conn(a.Default)
		return ok && a.Source == "auto" && now.BaseURL == c.BaseURL && now.Model == c.Model
	}
	d.rev.HandleApprove("ai.auto", func(ctx context.Context, data json.RawMessage) error {
		_, err := set.Update(ctx, func(a *settings.All) error {
			if !found(a.AI, data) {
				return pilot.NotNow{Msg: "This card no longer matches the AI connection you have. Reject it, which deletes nothing, and turn the AI on in Settings → AI"}
			}
			a.AI.Enabled = true
			return nil
		})
		if err == nil {
			d.audit.Record(ctx, review.DecidedBy(ctx), "settings.ai", "settings:ai", "AI: turned on the one Farranest found on the network", nil)
		}
		return err
	})
	d.rev.HandleReject("ai.auto", func(ctx context.Context, data json.RawMessage) error {
		review.Ignore(ctx, d.st.DB, "ai", "auto")
		_, err := set.Update(ctx, func(a *settings.All) error {
			if found(a.AI, data) && len(a.AI.Conns) == 1 {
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
			conn := settings.AIConn{ID: "c1", Name: "Local", Provider: "openai", BaseURL: c.Base + "/v1", Model: model}
			_, err := set.Update(ctx, func(a *settings.All) error {
				if a.AI.Enabled || len(a.AI.Conns) > 0 {
					return errors.New("the AI was set up meanwhile")
				}
				a.AI = settings.AI{Default: conn.ID, Conns: []settings.AIConn{conn}, Source: "auto", AutoFrom: c.Label}
				return nil
			})
			if err != nil {
				return err
			}
			d.audit.Record(ctx, "system", "settings.ai", "settings:ai", fmt.Sprintf("AI: found %s (%s); off until you approve it", c.Label, model), nil)
			d.rev.NeedsApproval(ctx, "ai", "auto", fmt.Sprintf("Use %s as the AI?", c.Label),
				fmt.Sprintf("Farranest found %s (%s, model %s). If you approve it, Farranest will send it data from your homelab (logs, metrics, service names) for the chat, the updates and the map. Until then it is not used.", c.Label, c.Base, model),
				review.NewAction("ai.auto", conn))
			return nil
		},
		Log: d.log,
	}
	if d.cfg.Demo {
		disc.Probe = demo.ProbeAI
	}

	return svc, func(ctx context.Context) { go disc.Run(ctx) }
}

// aiCandidates lists the servers on the network that may be an AI endpoint:
// containers and systemd units of every machine, then Home's services.
func aiCandidates(ctx context.Context, d deps) []chat.Candidate {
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
			label := fmt.Sprintf("%s running on %s", kind, m.Name)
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
				add("http://"+net.JoinHostPort(host, strconv.Itoa(p)), fmt.Sprintf("%s running on %s", kind, m.Name))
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
			// The probe does not go through the gate that keeps airgap mode.
			if d.out.Airgap() && !outbound.IsLocal(u.Hostname()) {
				continue
			}
			add(u.Scheme+"://"+u.Host, fmt.Sprintf("%s running on %s", kind, u.Hostname()))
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

// aiTester is "Test" of a connection of Settings › AI: the chat's client,
// so the same switch, airgap and gate apply.
func aiTester(d deps) func(context.Context, settings.AIConn) settings.AITest {
	return func(ctx context.Context, c settings.AIConn) settings.AITest {
		p, info := chatProvider(d, perfiles.Conn(d.set.Get().AI.Enabled, c))
		return chat.Test(ctx, p, info)
	}
}

// chatProvider is the chat's client for endpoint a (key sealed), or nil
// with the reason (chat.Open).
func chatProvider(d deps, a perfiles.Endpoint) (llm.Provider, chat.Info) {
	p, info := chat.Open(a, d.set.Get().Airgap, func(s string) string { return d.set.Reveal(settings.FieldAIKey, s) }, func(c llm.Conn) (llm.Provider, error) {
		if d.cfg.Demo {
			return demo.ChatProvider{}, nil
		}
		c.Usage = agentes.Paid(c.Provider, c.BaseURL)
		return llm.New(c, gatedAI(d.out, perfiles.TimeToReason(perfiles.Timeout("assistant", "chat"), d.agents.Store.Reasoning("assistant"))))
	})
	info.Paid = agentes.Paid(a.Provider, a.BaseURL)
	if a.Default {
		info.Source = d.set.Get().AI.Source
	}
	if d.cfg.Demo && p != nil {
		info.Provider = "demo"
	}
	return p, info
}
