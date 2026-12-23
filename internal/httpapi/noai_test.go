package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentes"
	"github.com/farravid/farranest/internal/ai"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/chat"
	"github.com/farravid/farranest/internal/demo"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/upd"
	"github.com/farravid/farranest/internal/updates"
	"github.com/farravid/farranest/internal/versions"
)

// noAI fails the test when anything sends a request to an AI server.
type noAI struct{ t *testing.T }

func (n noAI) RoundTrip(r *http.Request) (*http.Response, error) {
	n.t.Errorf("request to an AI server: %s %s", r.Method, r.URL)
	return nil, errors.New("no AI here")
}

type noTools struct{}

func (noTools) Defs(caller.Caller) []mcp.Def { return nil }
func (noTools) Judge(context.Context, caller.Caller, string, map[string]any, mcp.Case) mcp.Verdict {
	return mcp.Verdict{Class: mcp.Ask}
}
func (noTools) Invoke(context.Context, caller.Caller, string, map[string]any) (mcp.Result, error) {
	return mcp.Result{}, errors.New("no tools")
}

// anyNotes has release notes for every version, so the updates would ask
// the AI if they were allowed to.
type anyNotes struct{}

func (anyNotes) Notes(_ context.Context, _, tag string) (*upd.ReleaseNotes, error) {
	return &upd.ReleaseNotes{Title: tag, Body: "Bug fixes."}, nil
}

// Farranest works whole without AI: updates are judged by the heuristic,
// the chat says it isn't there, every agent is off, and nothing reaches an
// AI server, even with a connection saved while the switch is off.
func TestAppWithoutAI(t *testing.T) {
	hc := &http.Client{Transport: noAI{t}}
	host := &oneContainer{image: "ghcr.io/paperless-ngx/paperless-ngx:2.19"}
	world := demo.NewUpdatesWorld(time.Now())
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		s.Agents = &perfiles.Store{DB: s.Store.DB}
		if err := s.Agents.Load(ctx); err != nil {
			t.Fatal(err)
		}
		agents := &agentes.Runner{Store: s.Agents, Reveal: s.Settings.Reveal,
			AI:   func() settings.AI { return s.Settings.Get().AI },
			HTTP: func(time.Duration) *http.Client { return hc }}
		s.Review = review.New(s.Store.DB, s.Hub)
		m := &updates.Manager{DB: s.Store.DB, Settings: func() settings.Updates { return s.Settings.Get().Updates },
			Inventory: host, Registry: world, Notes: anyNotes{}, Assessor: ai.NewAssessor(ai.Options{Agents: agents}),
			Doer: s, Publish: s.Hub.Publish, Review: s.Review,
			InPlace: func() upd.InPlace { return host },
			Infer:   versions.Infer, Select: versions.Select, Classify: versions.Classify,
			AllowedWithoutApproval: versions.AllowedWithoutApproval, Eligible: versions.Eligible, IsDatabase: versions.IsDatabase,
			Unit: time.Millisecond, PollEvery: 2 * time.Millisecond}
		s.Updates = m
		m.Start(ctx)
		svc := &chat.Service{DB: s.Store.DB, Tools: noTools{}, Agents: s.Agents,
			Provider: func() (llm.Provider, chat.Info) {
				return chat.Open(agents.Endpoint("assistant"), s.Settings.Get().Airgap, func(k string) string { return s.Settings.Reveal(settings.FieldAIKey, k) },
					func(c llm.Conn) (llm.Provider, error) { return llm.New(c, hc) })
			}}
		for _, r := range svc.Routes() {
			s.AddRoutes(Route{Method: r.Method, Path: r.Path, Tag: "Chat", Summary: r.Summary, OperationID: r.OperationID,
				PersonOnly: true, Stream: r.Stream, Handle: r.Handler})
		}
	})
	c.setup()

	// A new install: no AI at all.
	if _, st := c.do("GET", "/api/v1/chat/status", nil, false); st["enabled"] != false || st["reason"] != "not_configured" {
		t.Fatalf("chat status, new install: %v", st)
	}
	_, conv := c.do("POST", "/api/v1/chat/conversations", map[string]any{}, true)
	if resp, out := c.do("POST", fmt.Sprintf("/api/v1/chat/conversations/%v/messages", conv["id"]), map[string]any{"text": "hello"}, true); resp.StatusCode != 409 || out["error"] != "ai_not_configured" {
		t.Fatalf("chat send, new install: %d %v", resp.StatusCode, out)
	}

	// A connection saved, the switch off: still nobody calls it.
	c.srv.Settings.Update(context.Background(), func(a *settings.All) error {
		a.AI = settings.AI{Default: "c1", Conns: []settings.AIConn{{ID: "c1", Name: "Local", Provider: "openai", BaseURL: "http://ia.home.arpa:8080/v1", Model: "qwen"}}}
		a.Updates.Enabled, a.Updates.MinAgeDays = true, 0
		return nil
	})
	if _, st := c.do("GET", "/api/v1/chat/status", nil, false); st["enabled"] != false || st["reason"] != "disabled" {
		t.Fatalf("chat status, AI off: %v", st)
	}
	if resp, out := c.do("POST", fmt.Sprintf("/api/v1/chat/conversations/%v/messages", conv["id"]), map[string]any{"text": "hello"}, true); resp.StatusCode != 409 || out["error"] != "ai_disabled" {
		t.Fatalf("chat send, AI off: %d %v", resp.StatusCode, out)
	}
	_, list := c.doList("GET", "/api/v1/agents")
	if len(list) != len(perfiles.All) {
		t.Fatalf("%d agents", len(list))
	}
	for _, a := range list {
		if a["model"].(map[string]any)["enabled"] != false {
			t.Fatalf("%s is on: %v", a["id"], a["model"])
		}
	}

	// The major (3.0.0) has notes and is what the AI would read.
	c.do("PUT", "/api/v1/updates/1:paperless/policy", map[string]any{"kind": "semver", "constraint": ">=2.19", "auto": "patch", "minAgeDays": 0}, true)
	if resp, out := c.do("POST", "/api/v1/updates/check", nil, true); resp.StatusCode != 202 {
		t.Fatalf("check: %d %v", resp.StatusCode, out)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, it := c.do("GET", "/api/v1/updates/1:paperless", nil, false)
		if a, ok := it["assessment"].(map[string]any); ok {
			if a["by"] != "heuristic" {
				t.Fatalf("assessed by %v", a["by"])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never assessed: %v", it)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
