package updates

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/exam"
	"github.com/farravid/farranest/internal/exam/api"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/uptime"
)

// afterCase is a container that was updated, as Farranest finds it when the
// verification ends ("after") or a day later ("24h").
type afterCase struct {
	exam.Case `yaml:",inline"`
	Name      string `yaml:"name"`
	Image     string `yaml:"image"`
	From      string `yaml:"from"`
	To        string `yaml:"to"`
	// Before and Checks are what the agent said before updating.
	Before   string   `yaml:"before"`
	Checks   []string `yaml:"checks"`
	State    string   `yaml:"state"`
	Health   string   `yaml:"health"`
	Monitor  string   `yaml:"monitor"`
	Baseline float64  `yaml:"baseline"`
	// Logs are "<time since the update>[/<repeated every>] <line>".
	Logs []string `yaml:"logs"`
}

var (
	examUpdated = time.Date(2026, 12, 3, 5, 12, 0, 0, time.UTC)
	afterPhases = map[string]time.Duration{"after": 10 * time.Minute, "24h": 24 * time.Hour}
)

const examMonitor = int64(7)

// afterHost is the container and Farranest's own API for one case.
type afterHost struct {
	c     *afterCase
	t     Target
	run   Run
	lines []LogLine
}

func timedLogs(t *testing.T, specs []string, window time.Duration) []LogLine {
	var out []LogLine
	for _, s := range specs {
		when, line, _ := strings.Cut(s, " ")
		at, every, repeated := strings.Cut(when, "/")
		from, err := time.ParseDuration(at)
		step := window
		if repeated && err == nil {
			step, err = time.ParseDuration(every)
		}
		if err != nil || line == "" || step <= 0 || from >= window {
			t.Fatal("a log line has no time")
		}
		for d := from; d < window; d += step {
			out = append(out, LogLine{T: examUpdated.Add(d), Line: line})
			if !repeated {
				break
			}
		}
	}
	slices.SortStableFunc(out, func(a, b LogLine) int { return a.T.Compare(b.T) })
	return out
}

func (h *afterHost) Targets(context.Context) ([]Target, error) { return []Target{h.t}, nil }

func (h *afterHost) Logs(_ context.Context, _ string, n int) ([]LogLine, error) {
	return h.lines[max(0, len(h.lines)-n):], nil
}

func (h *afterHost) Do(_ context.Context, _ caller.Caller, method, path string, _ any, _ map[string]string) (int, json.RawMessage, error) {
	path, query, _ := strings.Cut(path, "?")
	path, _ = url.PathUnescape(path)
	q, _ := url.ParseQuery(query)
	var v any
	switch {
	case method != "GET":
		return 403, json.RawMessage(`{"error":"read only"}`), nil
	case path == "/api/v1/updates/"+h.t.ID:
		state := StUpToDate
		if h.run.EndedAt == nil {
			state = StInProgress
		}
		v = struct {
			Item
			History []Run `json:"history"`
		}{Item{ContainerID: h.t.ID, Name: h.c.Name, MachineID: 1, Image: h.t.Image, CurrentTag: h.c.To, State: state, Source: "gitops"}, []Run{h.run}}
	case path == "/api/v1/containers":
		ct := fleet.ContainerView{ID: h.t.ID, MachineID: 1, Name: h.c.Name, Image: h.t.Image, State: h.c.State, MonitorID: h.t.MonitorID}
		if h.c.Health != "" {
			ct.Health = &h.c.Health
		}
		v = []fleet.ContainerView{ct}
	case path == "/api/v1/containers/"+h.t.ID+"/logs":
		lines := []api.Line{}
		for _, l := range h.lines {
			if strings.Contains(strings.ToLower(l.Line), strings.ToLower(q.Get("q"))) {
				at := l.T.UnixMilli()
				lines = append(lines, api.Line{T: &at, Line: l.Line})
			}
		}
		v = api.Logs{Container: h.c.Name, Lines: lines[max(0, len(lines)-100):], Untrusted: true}
	case path == "/api/v1/monitors/7" && h.t.MonitorID != nil:
		v = uptime.View{Config: uptime.Config{ID: examMonitor, Name: h.c.Name, Type: "docker", Target: h.c.Name}, Status: uptime.Status(h.c.Monitor)}
	case path == "/api/v1/homelab/changes":
		v = []any{}
	default:
		return 404, json.RawMessage(`{"error":"not found"}`), nil
	}
	b, err := api.Encode(v)
	return 200, b, err
}

// judgeAfter is the production review of a case with the agents a.
func judgeAfter(t *testing.T, phase string, c *afterCase, a perfiles.Runner, use func(caller.Doer)) (string, error) {
	ctx := context.Background()
	m, _ := setup(t, newWorld(), nil)
	m.Log = slog.New(slog.DiscardHandler) // as in reviewCase
	end := examUpdated.Add(afterPhases[phase])
	id := "1:" + c.Name
	h := &afterHost{c: c, t: gitTarget(id, c.Image+":"+c.To), lines: timedLogs(t, c.Logs, afterPhases[phase])}
	h.t.State, h.t.Health = c.State, c.Health
	if c.Monitor != "" {
		mon := examMonitor
		h.t.MonitorID = &mon
	}
	m.Inventory, m.Agents, m.Unit = h, a, time.Second
	m.Now = func() time.Time { return end }
	m.MonitorStatus = func(int64) (string, bool) { return c.Monitor, c.Monitor != "" }
	if c.Before != "" {
		m.saveReview(ctx, id, c.To, Review{Verdict: "proceed", Text: c.Before, Checks: c.Checks, By: "ai", At: examUpdated.Add(-time.Hour)})
	}
	ended := examUpdated
	h.run = Run{ID: 1, ContainerID: id, Name: c.Name, From: Version{Tag: c.From}, To: Version{Tag: c.To}, Mode: "compose", State: RSucceeded,
		StartedAt: examUpdated.Add(-2 * time.Minute), EndedAt: &ended, ErrorBaseline: c.Baseline}
	when := "in the last 24 hours"
	if phase == "after" {
		h.run.State, h.run.EndedAt, when = RVerifying, nil, "during verification"
	}
	if use != nil {
		use(h)
	}
	x := &exec{m: m, run: &h.run, it: Item{ContainerID: id, Name: c.Name, Image: h.t.Image}, t: h.t}
	verdict, _, _, err := m.ask(ctx, phase, x.factsAfter(ctx, examUpdated, when), runAbout(h.run))
	return verdict, err
}

func examAfter(t *testing.T, phase string) {
	exam.Run(t, exam.Exam{Name: "updates-" + phase, Order: []string{"ok", "review", "broken"}, Agent: "updates", Modes: []string{phase}}, func(t *testing.T, m *exam.Model, c *afterCase) string {
		verdict, _ := judgeAfter(t, phase, c, m, m.Use)
		return verdict
	})
}

// TestExamAfter and TestExamDay measure the update agent's two reviews
// after an update (internal/exam/README.md).
func TestExamAfter(t *testing.T) { examAfter(t, "after") }
func TestExamDay(t *testing.T)   { examAfter(t, "24h") }

func TestExamAfterFacts(t *testing.T) {
	for phase, window := range afterPhases {
		for _, group := range []string{exam.Adjustment, exam.Reserved} {
			cases, err := exam.Load[afterCase](group, "updates-"+phase)
			if err != nil {
				t.Fatal(err)
			}
			for i := range cases {
				c := &cases[i]
				t.Run(phase+"/"+c.ID, func(t *testing.T) {
					t.Parallel()
					var facts string
					_, err := judgeAfter(t, phase, c, perfiles.Func(func(_ context.Context, _, user string) (string, error) {
						facts = user
						return "", errors.New("only the facts")
					}), nil)
					if err == nil {
						t.Fatal("no answer was expected")
					}
					for _, l := range c.Logs {
						_, line, _ := strings.Cut(l, " ")
						if !strings.Contains(line, "<<<") && !strings.Contains(facts, line) {
							t.Errorf("a log line does not reach the agent")
						}
					}
					for _, q := range c.Quotes {
						if !strings.Contains(facts, q) {
							t.Errorf("the agent does not get a quote")
						}
					}
					if c.Before != "" && !strings.Contains(facts, c.Before) {
						t.Error("what was said before")
					}
					if phase != "after" {
						return
					}
					// What the verification fails by itself never gets here.
					n := 0
					for _, l := range timedLogs(t, c.Logs, window) {
						if errLine.MatchString(l.Line) {
							n++
						}
					}
					if c.State != "running" || c.Health == "unhealthy" || c.Monitor == "down" || float64(n)/window.Minutes() > max(3, 2*c.Baseline) {
						t.Error("the verification fails it before the agent")
					}
				})
			}
		}
	}
}
