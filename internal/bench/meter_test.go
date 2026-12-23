package bench

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/llm"
)

// Every answer adds up, and the model gets the same request as without it.
func TestCount(t *testing.T) {
	model := pretend(lines{Text: "one"}, lines{Text: "two"})
	defer model.Close()
	conn, tokens, stop, err := count(llm.Conn{Provider: llm.OpenAI, BaseURL: model.URL + "/v1/", Model: "script"})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	p, err := llm.New(conn, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"one", "two"} {
		got, err := p.Stream(context.Background(), llm.Request{Messages: []llm.Msg{{Role: "user", Text: want}}}, nil)
		if err != nil || got.Text != want {
			t.Errorf("%q, %v", got.Text, err)
		}
	}
	// The last answer is added when its connection ends.
	stop()
	if in, out := tokens(); in != 14 || out != 2 {
		t.Errorf("%d and %d tokens", in, out)
	}
}

// The errors that decide whether an attempt counts stay as they are.
func TestCountErrors(t *testing.T) {
	busy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "busy", http.StatusTooManyRequests) }))
	defer busy.Close()
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	for url, want := range map[string]string{busy.URL: "HTTP 429", gone.URL: "HTTP 502"} {
		conn, _, stop, err := count(llm.Conn{Provider: llm.OpenAI, BaseURL: url, Model: "m"})
		if err != nil {
			t.Fatal(err)
		}
		p, err := llm.New(conn, http.DefaultClient)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Stream(context.Background(), llm.Request{Messages: []llm.Msg{{Role: "user", Text: "x"}}}, nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %s: %v", want, err)
		}
		stop()
	}
}
