package chat

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// Each look for an AI server used to leave its connection open for good.
func TestProbeModelsLeavesNoConnection(t *testing.T) {
	var idle atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":[{"id":"qwen3:8b"}]}`))
	}))
	srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateIdle {
			idle.Add(1)
		}
	}
	srv.Start()
	for range 2 {
		if ids, err := ProbeModels(context.Background(), srv.URL); err != nil || len(ids) != 1 {
			t.Fatal(ids, err)
		}
	}
	srv.Close() // waits for the requests to end
	if n := idle.Load(); n != 0 {
		t.Fatalf("%d connections kept open", n)
	}
}
