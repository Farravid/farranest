package exam

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/perfiles"
)

// CheckTools runs ask, an exam's own, with a stand-in for the model that
// makes the calls of a case (tool: arguments). The agent must be offered the
// mode's read tools, and every call must read something.
func CheckTools[T any, P Subject[T]](t *testing.T, e Exam, ask func(t *testing.T, m *Model, c P) string, calls func(c P) map[string]string) {
	p, _ := perfiles.Get(e.Agent)
	mode, _ := p.Mode(e.Modes[len(e.Modes)-1])
	for _, group := range []string{Adjustment, Reserved} {
		cases, err := Load[T, P](group, e.Name)
		if err != nil {
			t.Fatal(err)
		}
		for i := range cases {
			c := P(&cases[i])
			want := calls(c)
			offered, answers := talk(t, want, func(t *testing.T, m *Model) { ask(t, m, c) })
			for _, n := range mode.Tools {
				if !slices.Contains(offered, n) {
					t.Errorf("%s: the agent is not offered %s", c.base().ID, n)
				}
			}
			for n := range want {
				if a := answers[n]; a == "" || strings.Contains(a, "\nError") || strings.Contains(a, "could not make the call") {
					t.Errorf("%s: %s reads nothing", c.base().ID, n)
				}
			}
		}
	}
}

// talk is a conversation with a server that makes calls and then answers
// nothing valid. It returns the tools offered and what each call read.
func talk(t *testing.T, calls map[string]string, do func(t *testing.T, m *Model)) (offered []string, answers map[string]string) {
	var mu sync.Mutex
	answers = map[string]string{}
	names := slices.Sorted(maps.Keys(calls))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Tools []struct {
				Function struct{ Name string }
			}
			Messages []struct {
				Role    string
				Content any
				ID      string `json:"tool_call_id"`
			}
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &q)
		mu.Lock()
		defer mu.Unlock()
		first := offered == nil
		for _, x := range q.Tools {
			offered = append(offered, x.Function.Name)
		}
		for _, m := range q.Messages {
			if m.Role == "tool" {
				answers[m.ID] = fmt.Sprint(m.Content)
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		delta := map[string]any{"content": "-"}
		if first && len(q.Tools) > 0 {
			var cs []any
			for i, n := range names {
				cs = append(cs, map[string]any{"index": i, "id": n, "type": "function", "function": map[string]any{"name": n, "arguments": calls[n]}})
			}
			delta = map[string]any{"tool_calls": cs}
		}
		out, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": delta}}})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", out)
	}))
	defer srv.Close()
	do(t, newModel(t, llm.Conn{Provider: llm.OpenAI, BaseURL: srv.URL, Model: "m"}))
	mu.Lock()
	defer mu.Unlock()
	return offered, answers
}
