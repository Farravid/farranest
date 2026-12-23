package llm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestUnreached(t *testing.T) {
	const reasoned = "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"hm\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n"
	cases := []struct {
		name  string
		serve http.HandlerFunc // nil: nobody listens
		want  bool
	}{
		{"nobody listens", nil, true},
		{"loading the model", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "loading", 503) }, true},
		{"proxy tired of waiting", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "timeout", 504) }, false},
		{"empty answer", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("data: [DONE]\n\n")) }, false},
		{"only reasoned", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(reasoned)) }, false},
		{"error while answering", func(w http.ResponseWriter, _ *http.Request) {
			w.Write([]byte("data: {\"error\":{\"message\":\"out of memory\"}}\n\n"))
		}, false},
		{"cut halfway", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "1000")
			w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"The\"}}]}\n\n"))
		}, false},
		{"out of time", func(_ http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body) // the server only notices the client leaving once the body is read
			<-r.Context().Done()
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(c.serve)
			if c.serve == nil {
				srv.Close()
			} else {
				defer srv.Close()
			}
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			_, _, err := Complete(ctx, mustNew(t, Conn{Provider: OpenAI, BaseURL: srv.URL, Model: "m"}), "", "hello", 50)
			if err == nil {
				t.Fatal("no error")
			}
			if got := Unreached(err); got != c.want {
				t.Fatalf("Unreached(%v) = %v", err, got)
			}
		})
	}
}
