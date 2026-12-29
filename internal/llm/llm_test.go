package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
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
				if body["max_tokens"] != float64(50+reasoningRoom) || body["tools"] != nil || body["temperature"] != float64(0) {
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

// A model that reasons can spend the whole limit before it answers: it is asked
// again with more room, and starts with it from then on.
func TestReasoningGetsRoom(t *testing.T) {
	type reply struct{ thought, call, answer string }
	for provider, r := range map[string]reply{
		OpenAI: {
			thought: `data: {"choices":[{"delta":{"reasoning_content":"hmm"}}]}` + "\n\n" + `data: {"choices":[{"delta":{},"finish_reason":"length"}],"usage":{"prompt_tokens":10,"completion_tokens":50}}`,
			call:    `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"x","arguments":"{\"b"}}]},"finish_reason":"length"}],"usage":{"prompt_tokens":10,"completion_tokens":50}}`,
			answer:  `data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":60}}`,
		},
		Anthropic: {
			thought: `data: {"type":"message_start","message":{"usage":{"input_tokens":10}}}` + "\n\n" + `data: {"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":50}}` + "\n\n" + `data: {"type":"message_stop"}`,
			call: `data: {"type":"message_start","message":{"usage":{"input_tokens":10}}}` + "\n\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"a","name":"x"}}` +
				"\n\n" + `data: {"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":50}}` + "\n\n" + `data: {"type":"message_stop"}`,
			answer: `data: {"type":"message_start","message":{"usage":{"input_tokens":10}}}` + "\n\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":"ok"}}` +
				"\n\n" + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":60}}` + "\n\n" + `data: {"type":"message_stop"}`,
		},
	} {
		serve := func(replies ...string) (Provider, *[]float64) {
			limits := &[]float64{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				var body map[string]any
				json.NewDecoder(req.Body).Decode(&body)
				*limits = append(*limits, body["max_tokens"].(float64))
				io.WriteString(w, replies[min(len(*limits), len(replies))-1]+"\n\n")
			}))
			t.Cleanup(srv.Close)
			return mustNew(t, Conn{Provider: provider, BaseURL: srv.URL, Model: "m"}), limits
		}
		ask := func(p Provider, max int, reasoning string) (string, Usage, error) {
			return answer(context.Background(), p, Request{System: "s", Messages: []Msg{{Role: "user", Text: "u"}}, MaxTokens: max, Reasoning: reasoning})
		}
		// The room goes in the first request: no answer is thrown away.
		p, limits := serve(r.answer)
		if out, _, err := ask(p, 50, ""); err != nil || out != "ok" || !slices.Equal(*limits, []float64{4050}) {
			t.Errorf("%s: %q %v, limits %v", provider, out, err, *limits)
		}
		// Asked to reason a lot, it gets more, however large the answer may be.
		for _, max := range []int{50, 32000} {
			p, limits = serve(r.answer)
			if _, _, err := ask(p, max, ReasoningHigh); err != nil || !slices.Equal(*limits, []float64{float64(max + moreRoom)}) {
				t.Errorf("%s, reasoning a lot: %v, limits %v", provider, err, *limits)
			}
		}
		// Asked not to reason, it gets the room only if it reasons all the same.
		for name, first := range map[string]string{"thought": r.thought, "half a tool call": r.call} {
			p, limits := serve(first, r.answer)
			out, u, err := ask(p, 50, ReasoningOff)
			if err != nil || out != "ok" || u != (Usage{20, 110}) {
				t.Errorf("%s, %s: %q %+v %v", provider, name, out, u, err)
			}
			ask(p, 50, ReasoningOff)
			if !slices.Equal(*limits, []float64{50, 4050, 4050}) {
				t.Errorf("%s, %s: limits %v", provider, name, *limits)
			}
		}
		// Never an endless retry, and a limit with room is asked once.
		p, limits = serve(r.thought)
		if _, _, err := ask(p, 50, ReasoningOff); !errors.Is(err, ErrOnlyReasoned) || len(*limits) != 2 {
			t.Errorf("%s: %v after %v", provider, err, *limits)
		}
		p, limits = serve(r.thought)
		if _, _, err := ask(p, 16000, ""); !errors.Is(err, ErrOnlyReasoned) || len(*limits) != 1 {
			t.Errorf("%s, large limit: %v after %v", provider, err, *limits)
		}
	}
}

func TestReasoningRetryFails(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n++; n > 1 {
			http.Error(w, "the context is 4096 tokens", http.StatusBadRequest)
			return
		}
		io.WriteString(w, `data: {"choices":[{"delta":{},"finish_reason":"length"}]}`+"\n\n")
	}))
	defer srv.Close()
	_, _, err := answer(context.Background(), mustNew(t, Conn{Provider: OpenAI, BaseURL: srv.URL, Model: "m"}),
		Request{System: "s", Messages: []Msg{{Role: "user", Text: "u"}}, MaxTokens: 50, Reasoning: ReasoningOff})
	if !errors.Is(err, ErrOnlyReasoned) || !strings.Contains(err.Error(), "4096") {
		t.Fatalf("both reasons: %v", err)
	}
}

// A tool call that arrived whole is kept even if the server says "length", and
// a finish_reason that is not a string doesn't lose the text.
func TestWholeAnswersAreKept(t *testing.T) {
	for name, line := range map[string]string{
		"call":  `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"x","arguments":"{}"}}]},"finish_reason":"length"}]}`,
		"other": `data: {"choices":[{"delta":{"content":"ok"},"finish_reason":0}]}`,
	} {
		n := 0
		srv := sseServer(t, func(*http.Request, map[string]any) { n++ }, line, `data: [DONE]`)
		out, err := mustNew(t, Conn{Provider: OpenAI, BaseURL: srv.URL, Model: "m"}).Stream(context.Background(), Request{MaxTokens: 50}, nil)
		if err != nil || n != 1 || (len(out.Calls) != 1 && out.Text != "ok") {
			t.Errorf("%s: %+v %v after %d requests", name, out, err, n)
		}
	}
}

// A server that refuses an option works without it, and is not offered it again.
func TestRefusedOptions(t *testing.T) {
	full := Request{System: "s", Messages: []Msg{{Role: "user", Text: "u"}}, MaxTokens: 50, Temperature: Zero(), Reasoning: ReasoningLow, Schema: map[string]any{"type": "object"}}
	for _, provider := range []string{OpenAI, Anthropic} {
		for refused, words := range map[string]string{"temperature": "temperature is deprecated", "effort": "bad request", "schema": "bad request", "limit": "max_tokens: 4050 > 4000", "": ""} {
			var seen []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				var body map[string]any
				json.NewDecoder(req.Body).Decode(&body)
				conf, _ := body["output_config"].(map[string]any)
				has := map[string]bool{
					"temperature": body["temperature"] == float64(0),
					"effort":      body["reasoning_effort"] != nil || conf["effort"] != nil,
					"schema":      body["response_format"] != nil || conf["format"] != nil,
					"limit":       body["max_tokens"].(float64) > 4000,
				}
				seen = append(seen, fmt.Sprint(has[refused]))
				if has[refused] {
					http.Error(w, words, 400)
					return
				}
				io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"type\":\"content_block_start\",\"content_block\":{\"type\":\"text\",\"text\":\"ok\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n")
			}))
			p := mustNew(t, Conn{Provider: provider, BaseURL: srv.URL, Model: "m"})
			for range 2 {
				if out, _, err := answer(context.Background(), p, full); err != nil || out != "ok" {
					t.Errorf("%s without %s: %q %v", provider, refused, out, err)
				}
			}
			if n := len(seen); refused != "" && (n < 3 || seen[n-1] != "false" || seen[n-2] != "false") {
				t.Errorf("%s, %s: %v", provider, refused, seen)
			}
			srv.Close()
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no such model", 404) }))
	defer srv.Close()
	if _, _, err := answer(context.Background(), mustNew(t, Conn{Provider: OpenAI, BaseURL: srv.URL, Model: "m"}), full); err == nil || !strings.Contains(err.Error(), "no such model") {
		t.Errorf("another failure stays as it was: %v", err)
	}
}

// A stream that ends cleanly before its end mark is a cut answer.
func TestStreamCutWithoutEndIsAnError(t *testing.T) {
	for provider, line := range map[string]string{
		OpenAI:    `data: {"choices":[{"delta":{"content":"half a"},"finish_reason":null}]}`,
		Anthropic: `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"half a"}}`,
	} {
		srv := sseServer(t, nil, line)
		p := mustNew(t, Conn{Provider: provider, BaseURL: srv.URL, Model: "m", Key: "k"})
		if out, err := p.Stream(context.Background(), Request{}, nil); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("%s: %q %v", provider, out.Text, err)
		}
	}
	// Some servers send no [DONE]: the finish_reason is enough.
	srv := sseServer(t, nil, `data: {"choices":[{"delta":{"content":"all"},"finish_reason":"stop"}]}`)
	if _, err := mustNew(t, Conn{Provider: OpenAI, BaseURL: srv.URL, Model: "m"}).Stream(context.Background(), Request{}, nil); err != nil {
		t.Error(err)
	}
}

func TestAnErrorHidesTheKeyItRepeats(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprintf(w, "Incorrect API key provided: %s%s", strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), r.Header.Get("X-Api-Key"))
	}))
	defer srv.Close()
	for _, provider := range []string{OpenAI, Anthropic} {
		p := mustNew(t, Conn{Provider: provider, BaseURL: srv.URL + "/v1", Model: "m", Key: "made-up-0123456789"})
		_, err := p.Stream(context.Background(), Request{Messages: []Msg{{Role: "user", Text: "hi"}}}, func(string) {})
		if err == nil || !strings.HasSuffix(err.Error(), "provided: ‹hidden›") {
			t.Errorf("%s: %v", provider, err)
		}
	}
}
