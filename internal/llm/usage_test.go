package llm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A paid server that does not know stream_options, is asked without them.
func TestServerWithoutStreamOptions(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		if b, _ := io.ReadAll(r.Body); strings.Contains(string(b), "stream_options") {
			w.WriteHeader(422)
			io.WriteString(w, `{"error":{"message":"stream_options: Extra inputs are not permitted"}}`)
			return
		}
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	p, err := New(Conn{Provider: "openai", BaseURL: srv.URL + "/v1", Model: "m", Usage: true}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	// It learns: two requests for the first question, one for the next.
	for want := 2; want <= 3; want++ {
		m, err := p.Stream(context.Background(), Request{Messages: []Msg{{Role: "user", Text: "hi"}}}, func(string) {})
		if err != nil || m.Text != "ok" || n != want {
			t.Errorf("%q %v after %d requests", m.Text, err, n)
		}
	}
}
