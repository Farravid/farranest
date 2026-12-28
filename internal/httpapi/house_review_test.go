package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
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

type quietAgent struct{ judge func() }

func (a quietAgent) Run(context.Context, perfiles.Call) (perfiles.Reply, error) {
	if a.judge != nil {
		a.judge()
	}
	return perfiles.Reply{Text: `{"findings":[{"key":"F1","tell":true,"why":"nobody uses it","todo":""}],"also":[]}`}, nil
}
func (quietAgent) Correct(context.Context, perfiles.Correction) {}

func TestHouseReview(t *testing.T) {
	var model, reading atomic.Bool
	judging, judge := make(chan struct{}), make(chan struct{})
	agent := quietAgent{judge: func() { close(judging); <-judge }}
	c := newAgentsServer(t, func(s *Server) {
		// Farranest asks whether there is a model after it reads the findings: the review ends right there.
		on := func() bool {
			if reading.CompareAndSwap(true, false) {
				close(judge)
				for s.HouseReview.Running() {
					time.Sleep(time.Millisecond)
				}
			}
			return model.Load()
		}
		s.HouseReview = &housereview.Service{Store: housereview.Store{S: s.Store}, Agents: agent, AIOn: on,
			Gather: func(context.Context) housereview.House {
				return housereview.House{Monitors: []uptime.View{{ID: 4, Name: "old", Status: "retired"}}}
			},
			Series:   func(context.Context, int64, []string) ([]fleet.Point, error) { return nil, nil },
			Diagnose: func(context.Context, int64) ([]string, []string, error) { return nil, nil, nil },
			Logs: func(context.Context, int64, string, agentproto.LookLogsArgs) (agentproto.LookLogs, error) {
				return agentproto.LookLogs{}, nil
			},
			Daily: func() schedule.Daily { return s.Agents.Daily("review", time.UTC) }, Now: s.clock,
			Notify: func(notify.Notification) {}, PageURL: func(p string) string { return p }, Lang: func() string { return "en" }}
	})
	if resp, _ := c.do("POST", "/api/v1/house-review/run", nil, true); resp.StatusCode != 409 {
		t.Fatalf("without a model: %d", resp.StatusCode)
	}
	model.Store(true)
	if resp, _ := c.do("POST", "/api/v1/house-review/run", nil, true); resp.StatusCode != 202 {
		t.Fatalf("run: %d", resp.StatusCode)
	}
	if resp, _ := c.do("POST", "/api/v1/house-review/run", nil, true); resp.StatusCode != 409 {
		t.Fatalf("a second one at once: %d", resp.StatusCode)
	}
	<-judging
	reading.Store(true)
	_, d := c.do("GET", "/api/v1/house-review", nil, false)
	if d["running"] != true {
		t.Fatalf("it gives as final what was read before the review ended: %v", d)
	}
	if _, d = c.do("GET", "/api/v1/house-review", nil, false); d["running"] != false || d["last"] == nil {
		t.Fatalf("it does not say that it ended: %v", d)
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

// Every route that gives log lines asks for the scope "logs". This one leaves them out without it, and says so.
func TestHouseReviewLogLinesNeedTheLogsScope(t *testing.T) {
	c := newAgentsServer(t, func(s *Server) {
		s.HouseReview = &housereview.Service{Store: housereview.Store{S: s.Store}, Agents: quietAgent{}, AIOn: func() bool { return true },
			Gather:   func(context.Context) housereview.House { return housereview.House{} },
			Series:   func(context.Context, int64, []string) ([]fleet.Point, error) { return nil, nil },
			Diagnose: func(context.Context, int64) ([]string, []string, error) { return nil, nil, nil },
			Logs: func(context.Context, int64, string, agentproto.LookLogsArgs) (agentproto.LookLogs, error) {
				return agentproto.LookLogs{}, nil
			},
			Daily: func() schedule.Daily { return s.Agents.Daily("review", time.UTC) }, Now: s.clock,
			Notify: func(notify.Notification) {}, PageURL: func(p string) string { return p }, Lang: func() string { return "en" }}
		if _, err := s.Store.DB.Exec(`INSERT INTO house_findings(kind,resource,name,level,title,detail,proof,verdict,why,todo,first_seen,last_seen)
			VALUES('log_errors','container:1:mail','mail',1,'t','d','ERROR mail to alex@example.com rejected by 192.0.2.7','tell','it says alex@example.com','write to alex@example.com',1,1)`); err != nil {
			t.Fatal(err)
		}
	})
	key := c.newKey("reader", []string{"read"}, false)
	if code, _ := c.bearer(key, "GET", "/api/v1/containers/1:mail/logs", nil); code != 403 {
		t.Fatalf("control: the log route answers %d", code)
	}
	code, body := c.bearer(key, "GET", "/api/v1/house-review", nil)
	if strings.Contains(string(mustJSON(body)), "alex@example.com") {
		t.Errorf("%d: a key without the scope logs reads a log line", code)
	}
	if x := body["findings"].([]any)[0].(map[string]any); x["needsScope"] != "logs" || x["title"] != "t" {
		t.Errorf("it does not say what is missing: %v", x)
	}
	_, body = c.bearer(c.newKey("logs", []string{"read", "logs"}, false), "GET", "/api/v1/house-review", nil)
	if x := body["findings"].([]any)[0].(map[string]any); x["needsScope"] != nil || !strings.Contains(fmt.Sprint(x["proof"], x["why"], x["todo"]), "alex@example.com") {
		t.Errorf("with the scope: %v", x)
	}
	_, x := c.bearer(c.newKey("admin", []string{"read", "admin"}, true), "POST", "/api/v1/house-review/findings/1/known", nil)
	if strings.Contains(string(mustJSON(x)), "alex@example.com") {
		t.Errorf("marking it as known gives the line: %v", x)
	}
}
