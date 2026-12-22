package httpapi

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/caller"
)

// Stopping ends the open tabs, not the actions in progress.
func TestStoppingEndsTheLiveStreams(t *testing.T) {
	stopping, stop := context.WithCancel(context.Background())
	defer stop()
	acting, acted := make(chan struct{}), make(chan error, 1)
	c := newServerWith(t, func(_ context.Context, s *Server) {
		s.Stopping = stopping
		s.AddRoutes(Route{Method: "POST", Path: "/api/v1/slow", Scopes: []string{"read"}, OperationID: "slow", Tag: "System", Stream: true, ContentType: "text/event-stream",
			Handle: func(_ http.ResponseWriter, r *http.Request, _ caller.Caller) {
				close(acting)
				select {
				case <-r.Context().Done():
				case <-time.After(300 * time.Millisecond):
				}
				acted <- r.Context().Err()
			}})
	})
	c.setup()
	resp, err := c.hc.Get(c.base + "/api/v1/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	go c.do("POST", "/api/v1/slow", nil, true)
	<-acting
	stop()
	ended := make(chan string, 1)
	go func() { b, _ := io.ReadAll(resp.Body); ended <- string(b) }()
	select {
	case got := <-ended:
		if !strings.Contains(got, ": connected") {
			t.Fatalf("stream: %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the event stream is still open")
	}
	if err := <-acted; err != nil {
		t.Fatalf("the action in progress was cut: %v", err)
	}
}
