package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// refusing is a server that answers what refuse does not.
func refusing(t *testing.T, provider string, refuse func(body map[string]any) (int, string)) Provider {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body map[string]any
		json.NewDecoder(req.Body).Decode(&body)
		if code, words := refuse(body); code != 0 {
			http.Error(w, words, code)
			return
		}
		io.WriteString(w, "data: {\"type\":\"content_block_start\",\"content_block\":{\"type\":\"text\",\"text\":\"ok\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	t.Cleanup(srv.Close)
	return mustNew(t, Conn{Provider: provider, BaseURL: srv.URL, Model: "m"})
}

// Some Anthropic models only reason when asked to: a lot asks for it, and a
// model that has no adaptive thinking answers without.
func TestAnthropicThinksWhenAskedALot(t *testing.T) {
	ask := func(p Provider, reasoning string) error {
		_, _, err := answer(context.Background(), p, Request{System: "s", Messages: []Msg{{Role: "user", Text: "u"}}, Reasoning: reasoning})
		return err
	}
	var last map[string]any
	p := refusing(t, Anthropic, func(b map[string]any) (int, string) { last = b; return 0, "" })
	for _, level := range []string{"", ReasoningLow, ReasoningHigh} {
		if err := ask(p, level); err != nil {
			t.Fatal(err)
		}
		th, _ := last["thinking"].(map[string]any)
		if (th["type"] == "adaptive") != (level == ReasoningHigh) {
			t.Errorf("%q: thinking %v", level, last["thinking"])
		}
	}
	n := 0
	p = refusing(t, Anthropic, func(b map[string]any) (int, string) {
		if n++; b["thinking"] != nil {
			return 400, "adaptive thinking is not supported on this model"
		}
		return 0, ""
	})
	if err := ask(p, ReasoningHigh); err != nil || n != 2 {
		t.Errorf("a model without it: %v, %d requests", err, n)
	}
}

// After a refused option, what the server says next is what the caller needs to
// know, unless it is another refusal.
func TestErrorAfterARefusedOption(t *testing.T) {
	image := []Image{{Mime: "image/png", Data: []byte("png")}}
	for name, c := range map[string]struct {
		first  string // what the server refuses first, and its words
		code   int
		second string
		want   string
	}{
		"images":           {"effort", 400, "image input is not supported", "image"},
		"key":              {"effort", 401, "bad key", "401"},
		"rate":             {"effort", 429, "slow down", "429"},
		"another refusal":  {"effort", 400, "bad request", "first refusal"},
		"images, no room":  {"limit", 400, "image input is not supported", "image"},
		"key, no room":     {"limit", 401, "bad key", "401"},
		"refusal, no room": {"limit", 400, "bad request", "first refusal"},
	} {
		p := refusing(t, OpenAI, func(b map[string]any) (int, string) {
			if c.first == "effort" && b["reasoning_effort"] != nil || c.first == "limit" && b["max_tokens"].(float64) > 4000 {
				return 400, "first refusal: tokens"
			}
			return c.code, c.second
		})
		r := Request{System: "s", Messages: []Msg{{Role: "user", Text: "u", Images: image}}, MaxTokens: 50}
		if c.first == "effort" {
			r.Reasoning = ReasoningLow
		}
		_, _, err := answer(context.Background(), p, r)
		if err == nil || !strings.Contains(err.Error(), c.want) || errors.Is(err, ErrNoImages) != (c.want == "image") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A conversation that does not fit is told apart from any other failure, however
// the server says it. One that counts tokens is asked once more without the room to
// reason, which may be what did not fit.
func TestTooLong(t *testing.T) {
	ask := func(p Provider) error {
		_, err := p.Stream(context.Background(), Request{Messages: []Msg{{Role: "user", Text: "u"}}, Reasoning: ReasoningLow}, nil)
		return err
	}
	for name, c := range map[string]struct {
		code  int
		words string
		want  bool
	}{
		"llama.cpp":  {400, `{"error":{"message":"the request exceeds the available context size, try increasing it"}}`, true},
		"vLLM":       {400, `{"message":"This model's maximum context length is 8192 tokens. However, you requested 9000 tokens"}`, true},
		"Anthropic":  {400, `{"error":{"message":"prompt is too long: 210000 tokens > 200000 maximum"}}`, true},
		"by size":    {413, "too big", true},
		"on failure": {500, "context size has been exceeded", true},
		"LM Studio":  {400, `{"error":"Trying to keep the first 15857 tokens when context the overflows. However, the model is loaded with context length of only 4096 tokens, which is not enough."}`, true},
		"no time":    {500, `{"error":{"message":"rpc error: code = DeadlineExceeded desc = context deadline exceeded"}}`, false},
		"max tokens": {400, "max_tokens is too large", false},
		"key":        {401, "maximum context", false},
	} {
		n := 0
		err := ask(refusing(t, OpenAI, func(map[string]any) (int, string) { n++; return c.code, c.words }))
		if errors.Is(err, ErrTooLong) != c.want || c.want && n > 2 {
			t.Errorf("%s: %v after %d requests", name, err, n)
		}
	}
	for provider, line := range map[string]string{
		OpenAI:    `data: {"error":{"message":"Context size has been exceeded."}}`,
		Anthropic: `data: {"type":"error","error":{"message":"prompt is too long"}}`,
	} {
		srv := sseServer(t, func(*http.Request, map[string]any) {}, line)
		if err := ask(mustNew(t, Conn{Provider: provider, BaseURL: srv.URL, Model: "m"})); !errors.Is(err, ErrTooLong) {
			t.Errorf("%s, halfway: %v", provider, err)
		}
	}
}
