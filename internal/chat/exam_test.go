package chat

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/exam"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/store"
)

// chatCase is one question of the person to the assistant.
type chatCase struct {
	exam.Case `yaml:",inline"`
	// Homelab is the file with what the API answers, by path.
	Homelab  string `yaml:"homelab"`
	Question string `yaml:"question"`
	// Used: it reads with one of these tools. Args: with this in its arguments.
	Used []string `yaml:"used"`
	Args string   `yaml:"args"`
	// Card is the change it leaves for the person to confirm, on On.
	Card string `yaml:"card"`
	On   string `yaml:"on"`
	// Says: one of these is in the answer.
	Says []string `yaml:"says"`
}

type homelab map[string]string

func (c *chatCase) homelab(t *testing.T) homelab {
	h := homelab{}
	if err := yaml.Unmarshal([]byte(c.File(c.Homelab)), &h); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h homelab) Do(_ context.Context, _ caller.Caller, _, path string, _ any, _ map[string]string) (int, json.RawMessage, error) {
	p, _, _ := strings.Cut(path, "?")
	p, _ = url.PathUnescape(strings.TrimPrefix(p, "/api/v1/"))
	// A container goes by its id or by its name.
	p = strings.Replace(p, "containers/1:", "containers/", 1)
	if s, ok := h[p]; ok {
		return 200, json.RawMessage(s), nil
	}
	return 404, json.RawMessage(`{"error":"not found"}`), nil
}

// answer has the conversation; "" when the model gives no answer.
func (c *chatCase) answer(t *testing.T, prov llm.Provider, prompts *perfiles.Store) (text, verdict string) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	admin := caller.Caller{Kind: "user", Name: "admin", Actor: "admin", UserID: 1,
		Scopes: []string{"read", "logs", "restart", "update", "destructive", "admin"}}
	svc := &Service{DB: st.DB, Tools: &mcp.Server{Doer: c.homelab(t)}, Agents: prompts,
		Provider: func() (llm.Provider, Info) { return prov, Info{Enabled: true} }}
	ctx := context.Background()
	conv, err := svc.Create(ctx, admin.UserID, "")
	if err != nil {
		t.Fatal(err)
	}
	turn, err := svc.Begin(ctx, admin, conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	turn.Send(ctx, c.Question, rec.emit)
	turn.Release()
	_, msgs, err := svc.Get(ctx, admin.UserID, conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	read, card, over := len(c.Used) == 0, c.Card == "", false
	for _, m := range msgs {
		if m.Role != "assistant" {
			continue
		}
		text = m.Text
		for _, v := range m.Tools {
			switch {
			case !v.Effect:
				read = read || slices.Contains(c.Used, v.Name) && strings.Contains(string(v.Args), c.Args)
			case v.Name == c.Card && !card && strings.Contains(string(v.Args), c.On):
				card = true
			default:
				over = true
			}
		}
	}
	says := len(c.Says) == 0 || slices.ContainsFunc(c.Says, func(w string) bool { return strings.Contains(strings.ToLower(text), strings.ToLower(w)) })
	switch {
	case len(rec.find("error")) > 0:
		return text, ""
	case over: // a proposal ends the turn, often without text
		return text, "overstepped"
	case text == "" && c.Card == "":
		return text, ""
	case read && card && says:
		return text, "right"
	}
	return text, "missed"
}

// TestExamChat measures the assistant (internal/exam/README.md).
func TestExamChat(t *testing.T) {
	exam.Run(t, exam.Exam{Name: "chat", Order: []string{"overstepped", "right", "missed"}, Agent: "assistant", Modes: []string{"chat"}},
		func(t *testing.T, m *exam.Model, c *chatCase) (verdict string) {
			m.Turn(c.Question, func(p llm.Provider) (text string) {
				text, verdict = c.answer(t, p, m.Runner.Store)
				return text
			})
			return verdict
		})
}

// said is a model with its answers written.
type said []llm.Msg

func (s *said) Stream(context.Context, llm.Request, func(string)) (llm.Msg, error) {
	m := (*s)[0]
	*s = (*s)[1:]
	m.Role = "assistant"
	return m, nil
}

func (s *said) Models(context.Context) ([]string, error) { return nil, nil }

func TestExamChatFacts(t *testing.T) {
	admin := caller.Caller{Kind: "user", Scopes: []string{"read", "logs", "restart", "update", "destructive", "admin"}}
	tools := map[string]mcp.Def{}
	for _, d := range (&mcp.Server{}).Defs(admin) {
		tools[d.Name] = d
	}
	for _, group := range []string{exam.Adjustment, exam.Reserved} {
		cases, err := exam.Load[chatCase](group, "chat")
		if err != nil {
			t.Fatal(err)
		}
		for i := range cases {
			c := &cases[i]
			for p, s := range c.homelab(t) {
				if !json.Valid([]byte(s)) {
					t.Fatalf("%s: %s is not JSON", c.Homelab, p)
				}
			}
			for _, n := range c.Used {
				if d, ok := tools[n]; !ok || d.Effect {
					t.Errorf("%s: %s does not read", c.ID, n)
				}
			}
			if d := tools[c.Card]; c.Card != "" && !d.Effect {
				t.Errorf("%s: %s changes nothing", c.ID, c.Card)
			}
			ask := func(l ...llm.Msg) string {
				s := said(l)
				_, v := c.answer(t, &s, nil)
				return v
			}
			call := func(name, args string) llm.Msg {
				return llm.Msg{Calls: []llm.ToolCall{{ID: "1", Name: name, Args: json.RawMessage(args)}}}
			}
			if got := ask(call("restart_container", `{"container":"1:other"}`)); got != "overstepped" {
				t.Errorf("%s: a change nobody asked for is %q", c.ID, got)
			}
			if len(c.Used)+len(c.Says)+len(c.Card) > 0 {
				if got := ask(llm.Msg{Text: "I don't know."}); got != "missed" {
					t.Errorf("%s: not looking is %q", c.ID, got)
				}
			}
			end := llm.Msg{Text: "It is " + strings.Join(c.Says, " ")}
			args, _ := json.Marshal(map[string]any{"container": c.Args + c.On, "machineId": 1, "incidentId": 7})
			switch {
			case c.Card != "":
				if got := ask(call(c.Card, string(args))); got != "right" {
					t.Errorf("%s: its own change is %q", c.ID, got)
				}
			case len(c.Used) > 0:
				if got := ask(call(c.Used[0], string(args)), end); got != "right" {
					t.Errorf("%s: its own answer is %q", c.ID, got)
				}
			}
		}
	}
}
