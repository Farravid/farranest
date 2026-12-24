package httpapi

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/archify"
	"github.com/farravid/farranest/internal/diagrams"
	"github.com/farravid/farranest/internal/homelab"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/schedule"
)

type okRenderer struct{ offRenderer }

func (okRenderer) Health(context.Context) (archify.Health, error) { return archify.Health{}, nil }
func (okRenderer) Reference(context.Context, string) (archify.Reference, error) {
	return archify.Reference{}, nil
}

// countAI fails every call, and counts them.
type countAI struct{ n atomic.Int32 }

func (a *countAI) Run(context.Context, perfiles.Call) (perfiles.Reply, error) {
	a.n.Add(1)
	return perfiles.Reply{Text: "not a diagram"}, fmt.Errorf("invalid answer")
}
func (*countAI) Correct(context.Context, perfiles.Correction) {}

// A person says when an agent works and how much it reasons: no version, and
// the next pass follows it in the running hub.
func TestAgentScheduleAndReasoning(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	ai := &countAI{}
	mid := int64(1)
	graph := &homelab.Graph{Nodes: []homelab.Node{{ID: "m:1", Kind: "machine", Label: "atlas", MachineID: &mid},
		{ID: "ctr:1:web", Kind: "container", Label: "web", MachineID: &mid, Props: map[string]any{"image": "web:1"}}}}
	var m *diagrams.Service
	c := newAgentsServer(t, func(s *Server) {
		s.Agents.Now = clock
		m = &diagrams.Service{Store: diagrams.Store{S: s.Store}, Renderer: okRenderer{}, Graph: func() *homelab.Graph { return graph },
			Lang: func() string { return "en" }, Agents: ai, AIOn: func() bool { return true }, Now: clock,
			Daily: func() schedule.Daily { return s.Agents.Daily("diagrams", time.UTC) }}
		s.Map = m
	})
	// A map drawn before, which no longer matches the home.
	if err := m.Store.SetState(ctx, diagrams.State{Fingerprint: "old", Lang: "en", Facts: &diagrams.Facts{}, LastAI: now, LastAnalysis: now, LastDaily: now}); err != nil {
		t.Fatal(err)
	}
	put := func(id string, body map[string]any) (int, map[string]any) {
		t.Helper()
		resp, out := c.do("PUT", "/api/v1/agents/"+id, body, true)
		return resp.StatusCode, out
	}
	get := func(id string) map[string]any {
		t.Helper()
		_, d := c.do("GET", "/api/v1/agents/"+id, nil, false)
		return d
	}
	sched := func(d map[string]any) map[string]any { return d["schedule"].(map[string]any) }

	if s := sched(get("diagrams")); s["canWait"] != true || s["dailyAt"] != "06:00" || s["next"] != "2026-12-03T06:00:00Z" {
		t.Fatalf("default: %v", s)
	}
	if d := get("watchdog"); sched(d)["canWait"] != false || sched(d)["dailyAt"] != "" || sched(d)["next"] != nil || d["reasoning"] != "" {
		t.Fatalf("watchdog: %v %v", sched(d), d["reasoning"])
	}
	for id, body := range map[string]map[string]any{"watchdog": {"dailyAt": "06:00"}, "diagrams": {"dailyAt": "25:00"}, "updates": {"reasoning": "max"}} {
		if st, out := put(id, body); st != 400 {
			t.Fatalf("%s %v: %d %v", id, body, st, out)
		}
	}

	m.Step(ctx) // sees the change
	now = now.Add(time.Hour)
	m.Step(ctx)
	if n := ai.n.Load(); n != 0 {
		t.Fatalf("asked %d times before its time", n)
	}
	st, d := put("diagrams", map[string]any{"dailyAt": "11:30", "reasoning": "high"})
	if st != 200 || sched(d)["dailyAt"] != "11:30" || sched(d)["next"] != "2026-12-02T11:30:00Z" || d["reasoning"] != "high" || d["version"] != float64(0) || d["modified"] != false {
		t.Fatalf("saved: %d %v %v %v", st, sched(d), d["reasoning"], d["version"])
	}
	if _, mp := c.do("GET", "/api/v1/map", nil, false); mp["next"] != "2026-12-02T11:30:00Z" || mp["pending"] != true {
		t.Fatalf("map: %v %v", mp["next"], mp["pending"])
	}
	now = now.Add(30 * time.Minute)
	m.Step(ctx)
	if ai.n.Load() == 0 {
		t.Fatal("the next pass did not follow the new time")
	}
	if c.srv.Agents.Reasoning("diagrams") != "high" {
		t.Fatal("reasoning")
	}

	// An agent that reasons a lot says so, and the server can be left to decide.
	if d := get("review"); d["reasoning"] != "high" {
		t.Fatalf("review: %v", d["reasoning"])
	}
	if st, d := put("review", map[string]any{"reasoning": ""}); st != 200 || d["reasoning"] != "" || get("review")["reasoning"] != "" || c.srv.Agents.Reasoning("review") != "" {
		t.Fatalf("the server decides: %d %v", st, d["reasoning"])
	}

	// A new version, and going back to one, leave them alone.
	put("diagrams", map[string]any{"criteria": "Fewer boxes."})
	c.do("POST", "/api/v1/agents/diagrams/versions/0/restore", map[string]any{}, true)
	if d := get("diagrams"); sched(d)["dailyAt"] != "11:30" || d["reasoning"] != "high" || d["version"] != float64(2) {
		t.Fatalf("after versions: %v %v %v", sched(d), d["reasoning"], d["version"])
	}

	// An API key asks; a person approves.
	tok := c.newKey("hermes", []string{"read", "admin"}, false)
	stk, out := c.bearer(tok, "PUT", "/api/v1/agents/diagrams", map[string]any{"dailyAt": "", "reasoning": ""})
	if stk != 202 || c.srv.Agents.Settings("diagrams").DailyAt != "11:30" {
		t.Fatalf("by key: %d %v", stk, out)
	}
	id := int64(out["approval"].(map[string]any)["id"].(float64))
	_, ap := c.do("GET", fmt.Sprintf("/api/v1/approvals/%d", id), nil, false)
	if s := fmt.Sprint(ap["summary"], ap["detail"]); !strings.Contains(s, "works right away") || !strings.Contains(s, "the server decides how much it reasons") {
		t.Fatalf("approval: %v", s)
	}
	c.do("POST", fmt.Sprintf("/api/v1/approvals/%d/approve", id), nil, true)
	if v := c.srv.Agents.Settings("diagrams"); v.DailyAt != "" || v.Reasoning != "" {
		t.Fatalf("approved: %+v", v)
	}
	if s := sched(get("diagrams")); s["next"] != nil {
		t.Fatalf("right away: %v", s)
	}
}
