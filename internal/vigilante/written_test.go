package vigilante

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentes"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilot"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
)

// house is doer with what the pilot reads and does.
type house struct {
	*doer
	restarted []string
}

func (h *house) Do(ctx context.Context, c caller.Caller, method, path string, body any, hd map[string]string) (int, json.RawMessage, error) {
	switch method + " " + path {
	case "GET /api/v1/incidents":
		b, _ := json.Marshal([]map[string]any{{"id": 1, "monitorId": 10, "monitorName": "sonarr", "startedAt": h.now}})
		return 200, b, nil
	case "GET /api/v1/runbooks":
		return 200, json.RawMessage(`[{"id":"restart"}]`), nil
	case "POST /api/v1/runbooks/restart/run":
		h.restarted = append(h.restarted, body.(map[string]any)["target"].(string))
		return 200, json.RawMessage(`{"id":1}`), nil
	}
	return h.doer.Do(ctx, c, method, path, body, hd)
}

type model func(llm.Request) llm.Msg

func (m model) Stream(_ context.Context, r llm.Request, _ func(string)) (llm.Msg, error) {
	return m(r), nil
}

// The watchdog, its agent and the pilot together: a restart the model only
// writes is not lost behind a good diagnosis. Either it calls it in the end, or
// the pilot's own rule decides.
func TestRestartWrittenAsText(t *testing.T) {
	const args = `{"runbookId":"restart","target":"1:gluetun"}`
	formats := map[string]string{
		"hermes":            "<tool_call>\n{\"name\":\"run_runbook\",\"arguments\":" + args + "}\n</tool_call>",
		"bare JSON (llama)": `{"name": "run_runbook", "parameters": ` + args + `}`,
		"JSON in a block":   "```json\n{\"name\": \"run_runbook\", \"arguments\": " + args + "}\n```",
		"tag in a block":    "```\n<tool_call>\n{\"name\":\"run_runbook\",\"arguments\":" + args + "}\n</tool_call>\n```",
		"mistral":           `[TOOL_CALLS][{"name": "run_runbook", "arguments": ` + args + `}]`,
		"prose, same line":  `gluetun is down, I restart it. <tool_call>{"name":"run_runbook","arguments":` + args + `}</tool_call>`,
		"GLM":               "<tool_call>run_runbook\n<arg_key>runbookId</arg_key>\n<arg_value>restart</arg_value>\n<arg_key>target</arg_key>\n<arg_value>1:gluetun</arg_value>\n</tool_call>",
	}
	const qwen = "<tool_call>\n<function=run_runbook>\n<parameter=runbookId>\nrestart\n</parameter>\n<parameter=target>\n1:gluetun\n</parameter>\n</function>\n</tool_call>"
	written := formats["hermes"]
	const diagnosis = `{"summary":"gluetun gives no network","cause":"gluetun","confidence":"high","evidence":["a"],"recommendation":"restart gluetun"}`
	call := llm.Msg{Role: "assistant", Calls: []llm.ToolCall{{ID: "c", Name: "run_runbook", Args: json.RawMessage(args)}}}
	say := func(text string) llm.Msg { return llm.Msg{Role: "assistant", Text: text} }
	type story struct {
		answers []llm.Msg
		state   string
		want    string
	}
	stories := map[string]story{
		"forgotten": {[]llm.Msg{say(written), say(diagnosis)}, "done", "1:sonarr"},
		// Naming it to say no is not asking for it: the rule stays held back.
		"declined":      {[]llm.Msg{say("The disk is full: I do not ask for run_runbook."), say(diagnosis)}, "done", ""},
		"written again": {[]llm.Msg{say(written)}, "failed", "1:sonarr"},
	}
	for name, text := range map[string]string{"before": qwen + "\n" + diagnosis, "after": diagnosis + "\n" + qwen} {
		stories["beside a valid diagnosis, "+name] = story{[]llm.Msg{say(text), call, say(diagnosis)}, "done", "1:gluetun"}
	}
	for name, text := range formats {
		stories[name] = story{[]llm.Msg{say(text), call, say(diagnosis)}, "done", "1:gluetun"}
	}
	for name, c := range stories {
		t.Run(name, func(t *testing.T) {
			v, _, now := setup(t)
			ctx := context.Background()
			h := &house{doer: v.Doer.(*doer)}
			hub := events.NewHub()
			set := settings.DefaultPilot()
			set.Paused, set.UseAI = false, false
			set.Policies["runbooks.on_alert"] = "auto"
			pl := &pilot.Pilot{DB: v.DB, Doer: h, Review: review.New(v.DB, hub), Audit: audit.New(v.DB, hub),
				Settings: func() settings.Pilot { return set }, Notify: func(notify.Notification) {}, Now: func() time.Time { return *now }, Defer: v.Defer}
			pl.Init()
			prof := &perfiles.Store{DB: v.DB}
			prof.Load(ctx)
			n := 0
			v.Doer = h
			v.Agents = &agentes.Runner{Store: prof, Tools: &mcp.Server{Doer: h}, Pilot: pl,
				AI: func() settings.AI {
					return settings.AI{Enabled: true, Default: "c1", Conns: []settings.AIConn{{ID: "c1", Provider: "openai", BaseURL: "http://ai.home.arpa/v1", Model: "m"}}}
				},
				Reveal: func(_, s string) string { return s },
				HTTP:   func(time.Duration) *http.Client { return http.DefaultClient },
				Provider: func(llm.Conn, *http.Client) (llm.Provider, error) {
					return model(func(llm.Request) llm.Msg { n++; return c.answers[min(n, len(c.answers))-1] }), nil
				}}
			v.Opened(ctx, 1)
			v.Flush(ctx)
			pl.Detect(ctx)
			if vs := For(ctx, v.DB, 1); len(vs) != 1 || vs[0].State != c.state {
				t.Errorf("diagnosis: %+v", vs)
			}
			if strings.Join(h.restarted, " ") != c.want {
				t.Errorf("restarted %v, want %s", h.restarted, c.want)
			}
		})
	}
}
