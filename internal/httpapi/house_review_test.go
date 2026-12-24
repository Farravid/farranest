package httpapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/housereview"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/schedule"
	"github.com/farravid/farranest/internal/uptime"
)

type quietAgent struct{}

func (quietAgent) Run(context.Context, perfiles.Call) (perfiles.Reply, error) {
	return perfiles.Reply{Text: `{"findings":[{"key":"F1","tell":true,"why":"nobody uses it","todo":""}],"also":[]}`}, nil
}
func (quietAgent) Correct(context.Context, perfiles.Correction) {}

func TestHouseReview(t *testing.T) {
	model := false
	c := newAgentsServer(t, func(s *Server) {
		s.HouseReview = &housereview.Service{Store: housereview.Store{S: s.Store}, Agents: quietAgent{}, AIOn: func() bool { return model },
			Gather: func(context.Context) housereview.House {
				return housereview.House{Monitors: []uptime.View{{ID: 4, Name: "old", Status: "retired"}}}
			},
			Series:   func(context.Context, int64, []string) ([]fleet.Point, error) { return nil, nil },
			Diagnose: func(context.Context, int64) ([]string, error) { return nil, nil },
			Logs: func(context.Context, int64, string, agentproto.LookLogsArgs) (agentproto.LookLogs, error) {
				return agentproto.LookLogs{}, nil
			},
			Daily: func() schedule.Daily { return s.Agents.Daily("review", time.UTC) }, Now: s.clock,
			Notify: func(notify.Notification) {}, PageURL: func(p string) string { return p }, Lang: func() string { return "en" }}
	})
	if resp, _ := c.do("POST", "/api/v1/house-review/run", nil, true); resp.StatusCode != 409 {
		t.Fatalf("without a model: %d", resp.StatusCode)
	}
	model = true
	if resp, _ := c.do("POST", "/api/v1/house-review/run", nil, true); resp.StatusCode != 202 {
		t.Fatalf("run: %d", resp.StatusCode)
	}
	var d map[string]any
	for range 200 {
		if _, d = c.do("GET", "/api/v1/house-review", nil, false); d["last"] != nil && d["running"] == false {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	fs, _ := d["findings"].([]any)
	if len(fs) != 1 || d["next"] == nil {
		t.Fatalf("%v", d)
	}
	f := fs[0].(map[string]any)
	if f["verdict"] != "tell" || f["why"] != "nobody uses it" {
		t.Fatalf("%v", f)
	}
	path := "/api/v1/house-review/findings/" + strings.TrimSpace(string(mustJSON(f["id"]))) + "/known"
	if resp, k := c.do("POST", path, nil, true); resp.StatusCode != 200 || k["knownAt"] == nil {
		t.Fatalf("known: %d %v", resp.StatusCode, k)
	}
	if resp, k := c.do("DELETE", path, nil, true); resp.StatusCode != 200 || k["knownAt"] != nil {
		t.Fatalf("not known: %d %v", resp.StatusCode, k)
	}
	if resp, _ := c.do("POST", "/api/v1/house-review/findings/99/known", nil, true); resp.StatusCode != 404 {
		t.Fatalf("a finding that is not there: %d", resp.StatusCode)
	}
	if _, a := c.do("GET", "/api/v1/agents/review", nil, false); a["schedule"].(map[string]any)["next"] == nil {
		t.Fatal("the agent does not say when it works")
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }
