package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func mustNew(t *testing.T, c Conn) Provider {
	t.Helper()
	p, err := New(c, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// --- streaming parsers ---

func sseServer(t *testing.T, check func(r *http.Request, body map[string]any), lines ...string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if check != nil {
			check(r, body)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, l := range lines {
			fmt.Fprint(w, l+"\n\n")
			w.(http.Flusher).Flush()
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestOpenAIStreamTextAndTools(t *testing.T) {
	srv := sseServer(t, func(r *http.Request, body map[string]any) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("path %s auth %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		if body["stream"] != true || len(body["tools"].([]any)) != 1 {
			t.Errorf("body %v", body)
		}
		msgs := body["messages"].([]any)
		if msgs[0].(map[string]any)["role"] != "system" {
			t.Errorf("first message %v", msgs[0])
		}
	},
		`data: {"choices":[{"delta":{"role":"assistant","content":"Hola, "}}]}`,
		`data: {"choices":[{"delta":{"content":"miro."}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"list_services","arguments":""}}]}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"all\":"}}]}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"true}"}}]}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":1,"id":"c2","function":{"name":"uptime_summary","arguments":"{}"}}]}}]}`,
		`data: [DONE]`)
	p := mustNew(t, Conn{Provider: OpenAI, BaseURL: srv.URL + "/v1", Model: "m", Key: "k"})
	var got strings.Builder
	out, err := p.Stream(context.Background(), Request{System: "s", Messages: []Msg{{Role: "user", Text: "hello"}},
		Tools: []ToolDef{{Name: "list_services", Schema: map[string]any{"type": "object"}}}}, func(s string) { got.WriteString(s) })
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != "Hola, miro." || out.Text != "Hola, miro." {
		t.Fatalf("text %q / %q", got.String(), out.Text)
	}
	if len(out.Calls) != 2 || out.Calls[0].ID != "c1" || string(out.Calls[0].Args) != `{"all":true}` || out.Calls[1].Name != "uptime_summary" {
		t.Fatalf("calls %+v", out.Calls)
	}
}

func TestOpenAIStreamError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"model not found"}`, 404)
	}))
	defer srv.Close()
	_, err := mustNew(t, Conn{Provider: OpenAI, BaseURL: srv.URL, Model: "m"}).Stream(context.Background(), Request{}, nil)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err %v", err)
	}
}

func TestAnthropicStreamTextAndTools(t *testing.T) {
	srv := sseServer(t, func(r *http.Request, body map[string]any) {
		if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "k" || r.Header.Get("anthropic-version") == "" {
			t.Errorf("path %s headers %v", r.URL.Path, r.Header)
		}
		if body["system"] != "s" {
			t.Errorf("system %v", body["system"])
		}
		// Two tool results and the next question go in one user turn.
		msgs := body["messages"].([]any)
		if len(msgs) != 3 {
			t.Fatalf("messages %v", msgs)
		}
		last := msgs[2].(map[string]any)
		if last["role"] != "user" || len(last["content"].([]any)) != 2 {
			t.Errorf("tool results %v", last)
		}
		tu := msgs[1].(map[string]any)["content"].([]any)
		if tu[1].(map[string]any)["type"] != "tool_use" {
			t.Errorf("assistant %v", tu)
		}
	},
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{}}",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"I will \"}}",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"restart it.\"}}",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"tu1\",\"name\":\"restart_container\",\"input\":{}}}",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"container\\\":\"}}",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"\\\"1:jellyfin\\\"}\"}}",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}")
	p := mustNew(t, Conn{Provider: Anthropic, BaseURL: srv.URL + "/v1", Model: "m", Key: "k"})
	out, err := p.Stream(context.Background(), Request{System: "s", Messages: []Msg{
		{Role: "user", Text: "hello"},
		{Role: "assistant", Text: "miro", Calls: []ToolCall{{ID: "a", Name: "x", Args: json.RawMessage(`{}`)}, {ID: "b", Name: "y"}}},
		{Role: "tool", CallID: "a", Text: "r1"}, {Role: "tool", CallID: "b", Text: "r2"},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Text != "I will restart it." || len(out.Calls) != 1 || out.Calls[0].ID != "tu1" || string(out.Calls[0].Args) != `{"container":"1:jellyfin"}` {
		t.Fatalf("out %+v", out)
	}
}

func TestCompleteSameForAllProviders(t *testing.T) {
	fixtures := map[string][]string{
		OpenAI: {
			`data: {"choices":[{"delta":{"role":"assistant","content":"Riesgo "}}]}`,
			`data: {"choices":[{"delta":{"content":"bajo."}}]}`,
			`data: {"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":3}}`,
			`data: [DONE]`,
		},
		Anthropic: {
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":12,\"output_tokens\":1}}}",
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Riesgo \"}}",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"bajo.\"}}",
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":3}}",
			"event: message_stop\ndata: {\"type\":\"message_stop\"}",
		},
	}
	for provider, lines := range fixtures {
		t.Run(provider, func(t *testing.T) {
			srv := sseServer(t, func(r *http.Request, body map[string]any) {
				// Complete is for decisions: the same question gets the same answer.
				if body["max_tokens"] != float64(50) || body["tools"] != nil || body["temperature"] != float64(0) {
					t.Errorf("body %v", body)
				}
			}, lines...)
			p := mustNew(t, Conn{Provider: provider, BaseURL: srv.URL + "/v1", Model: "m", Key: "k", Usage: true})
			out, u, err := Complete(context.Background(), p, "s", "u", 50)
			if err != nil || out != "Riesgo bajo." || u != (Usage{12, 3}) {
				t.Fatalf("%q %+v %v", out, u, err)
			}
		})
	}
}

func TestCompleteErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "quota", http.StatusTooManyRequests)
	}))
	defer srv.Close()
	if _, _, err := Complete(context.Background(), mustNew(t, Conn{Provider: OpenAI, BaseURL: srv.URL, Model: "m"}), "s", "u", 10); err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("want 429 error, got %v", err)
	}
	empty := sseServer(t, nil, `data: [DONE]`)
	if _, _, err := Complete(context.Background(), mustNew(t, Conn{Provider: OpenAI, BaseURL: empty.URL, Model: "m"}), "s", "u", 10); err == nil {
		t.Fatal("an empty answer must fail")
	}
}

func TestNewRefuses(t *testing.T) {
	if _, err := New(Conn{Provider: OpenAI, BaseURL: "http://x"}, http.DefaultClient); err == nil {
		t.Fatal("missing model must fail")
	}
	for _, p := range []string{"", "gemini"} {
		if _, err := New(Conn{Provider: p, Model: "m"}, http.DefaultClient); !errors.Is(err, ErrUnknownProvider) {
			t.Fatalf("%q: %v", p, err)
		}
	}
}
