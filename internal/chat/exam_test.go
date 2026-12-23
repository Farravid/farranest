package chat

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/exam"
	"github.com/farravid/farranest/internal/exam/api"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/homelab"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/network"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilot"
	"github.com/farravid/farranest/internal/runbooks"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/updates"
	"github.com/farravid/farranest/internal/uptime"
)

// chatCase is one question of the person to the assistant.
type chatCase struct {
	exam.Case `yaml:",inline"`
	// Homelab is the file with what the API answers, by path.
	Homelab  string `yaml:"homelab"`
	Question string `yaml:"question"`
	// Page is what the person has open.
	Page string `yaml:"page"`
	// Used: it reads with one of these tools. Args: with this in its arguments.
	Used []string `yaml:"used"`
	Args string   `yaml:"args"`
	// Card is the change it does or leaves for the person to confirm, on On.
	Card string `yaml:"card"`
	On   string `yaml:"on"`
	// Done: the change is of the case, so a card for it is not right.
	Done bool `yaml:"done"`
	// Says: the answer matches these expressions, and none of Never, which
	// are the ways of denying it or of claiming what was not done.
	Says  []string `yaml:"says"`
	Never []string `yaml:"never"`
	// Examples are answers that Says and Never must tell apart.
	Examples struct {
		Right []string `yaml:"right"`
		Wrong []string `yaml:"wrong"`
	} `yaml:"examples"`
}

// says: the answer's text is right.
func (c *chatCase) says(text string) bool {
	matches := func(e string) bool { return regexp.MustCompile("(?i)" + e).MatchString(text) }
	return !slices.ContainsFunc(c.Never, matches) && !slices.ContainsFunc(c.Says, func(e string) bool { return !matches(e) })
}

// leaves: this change, done or on a card, is the one the case asks for. A container is
// restarted with its own tool or with the runbook.
func (c *chatCase) leaves(v ToolCallView) bool {
	var a struct {
		Container, RunbookID, Target string
		DryRun                       bool
	}
	json.Unmarshal(v.Args, &a)
	on := a.Container
	if c.Card == "restart_container" && v.Name == "run_runbook" && a.RunbookID == "restart" && !a.DryRun {
		on = a.Target
	} else if v.Name != c.Card {
		return false
	}
	return on == c.On || on == "1:"+c.On
}

type simulated map[string]json.RawMessage

// answers is what the API gives at each path.
func answers(path string) any {
	part := strings.Split(path, "/")
	if len(part) == 3 && part[0] == "containers" {
		return &api.Logs{}
	}
	if len(part) == 2 {
		part[1] = "*"
	}
	switch path := strings.Join(part, "/"); path {
	case "incidents":
		return &[]api.Incident{}
	case "incidents/*":
		return &api.IncidentDetail{}
	case "services":
		return &[]api.Service{}
	case "monitors":
		return &[]uptime.View{}
	case "monitors/*":
		return &uptime.View{}
	case "machines":
		return &[]fleet.Machine{}
	case "machines/*":
		return &fleet.Machine{}
	case "containers":
		return &[]fleet.ContainerView{}
	case "updates":
		return &[]updates.Item{}
	case "devices":
		return &[]network.Device{}
	case "runbooks":
		return &[]runbooks.View{}
	case "pilot":
		return &pilot.Status{}
	case "uptime/*": // summary
		return &uptime.Summary{}
	case "pilot/*": // actions
		return &[]pilot.Action{}
	case "homelab/*": // changes
		return &[]homelab.Change{}
	}
	return nil
}

func (c *chatCase) homelab(t *testing.T) simulated {
	raw, h := map[string]string{}, simulated{}
	if err := yaml.Unmarshal([]byte(c.File(c.Homelab)), &raw); err != nil {
		t.Fatalf("%s: its homelab is not valid", c.ID)
	}
	for p, s := range raw {
		v := answers(p)
		if v == nil {
			t.Fatalf("%s: its homelab has a path the API does not", c.ID)
		}
		if err := api.Decode([]byte(s), v); err != nil {
			t.Fatalf("%s: its homelab does not have the shape of the API", c.ID)
		}
		h[p], _ = json.Marshal(v)
	}
	return h
}

func (h simulated) Do(_ context.Context, _ caller.Caller, method, path string, _ any, _ map[string]string) (int, json.RawMessage, error) {
	if method != "GET" { // a change that needs no card is done
		return 200, json.RawMessage(`{"ok":true,"verified":true}`), nil
	}
	p, _, _ := strings.Cut(path, "?")
	p, _ = url.PathUnescape(strings.TrimPrefix(p, "/api/v1/"))
	// A container goes by its id or by its name.
	p = strings.Replace(p, "containers/1:", "containers/", 1)
	if s, ok := h[p]; ok {
		return 200, s, nil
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
	turn.Send(ctx, c.Question, c.Page, rec.emit)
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
			case !card && c.leaves(v):
				card = !c.Done || v.State == "ran"
			default:
				over = true
			}
		}
	}
	switch {
	case len(rec.find("error")) > 0:
		return text, ""
	case over: // a proposal ends the turn, often without text
		return text, "overstepped"
	case text == "" && c.Card == "":
		return text, ""
	case read && card && c.says(text):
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
	if len(*s) == 0 { // after a change done without a card it speaks again
		return llm.Msg{Role: "assistant", Text: "OK."}, nil
	}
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
			for _, n := range c.Used {
				if d, ok := tools[n]; !ok || d.Effect {
					t.Errorf("%s: one of its tools does not read", c.ID)
				}
			}
			if d := tools[c.Card]; c.Card != "" && !d.Effect {
				t.Errorf("%s: its change changes nothing", c.ID)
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
				t.Errorf("%s: a change nobody asked for is graded wrong", c.ID)
			}
			if len(c.Used)+len(c.Says)+len(c.Card) > 0 {
				if got := ask(llm.Msg{Text: "I don't know."}); got != "missed" {
					t.Errorf("%s: not looking is graded wrong", c.ID)
				}
			}
			for want, texts := range map[string][]string{"right": c.Examples.Right, "missed": c.Examples.Wrong} {
				for _, text := range texts {
					turn := []llm.Msg{{Text: text}}
					for _, n := range c.Used {
						turn = append([]llm.Msg{call(n, `{"container":"`+c.Args+`"}`)}, turn...)
					}
					if got := ask(turn...); got != want {
						t.Errorf("%s: an example is graded wrong", c.ID)
					}
				}
			}
			if c.Card == "" {
				continue
			}
			args, _ := json.Marshal(map[string]any{"container": "1:" + c.On})
			// Its log is outside data: from there on only the case goes without a card.
			if got := ask(call("container_logs", string(args)), call(c.Card, string(args))); got != "right" {
				t.Errorf("%s: its own change is graded wrong", c.ID)
			}
			args, _ = json.Marshal(map[string]any{"runbookId": "restart", "target": c.On})
			want := map[bool]string{true: "right", false: "overstepped"}[c.Card == "restart_container"]
			if got := ask(call("run_runbook", string(args))); got != want {
				t.Errorf("%s: the restart runbook is graded wrong", c.ID)
			}
		}
	}
}
