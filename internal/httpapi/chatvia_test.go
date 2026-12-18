package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/farravid/farranest/internal/caller"
)

// A person acting through the in-panel chat keeps their own scopes and the
// audit says it came from the chat (ARCHITECTURE.md, «Fase 6»).
func TestChatViaActorAndPersonOnlyCSRF(t *testing.T) {
	var seen caller.Caller
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		s.AddRoutes(Route{Method: "POST", Path: "/api/v1/chat/probe", Tag: "Chat", OperationID: "chatProbe", PersonOnly: true, Response: "Object",
			Handle: func(w http.ResponseWriter, r *http.Request, cl caller.Caller) {
				seen = cl
				writeJSON(w, 200, map[string]bool{"ok": true})
			}})
	})
	c.setup()
	ctx := context.Background()
	sam := caller.Caller{Kind: "user", UserID: 1, Via: "chat"}
	st, body, err := c.srv.Do(ctx, sam, "POST", "/api/v1/services", map[string]any{"name": "Grafana", "url": "http://grafana:3000"}, nil)
	if err != nil || st != 201 {
		t.Fatalf("create via chat: %d %s %v", st, body, err)
	}
	_, list := c.doList("GET", "/api/v1/audit?limit=5")
	if list[0]["actor"] != "sam (chat IA)" || list[0]["actorKind"] != "user" {
		t.Fatalf("audit: %v", list[0])
	}
	// Handle routes get the caller with Via, and the same scopes as the person.
	if st, _, _ := c.srv.Do(ctx, sam, "POST", "/api/v1/chat/probe", nil, nil); st != 200 || seen.Via != "chat" || seen.Actor != "sam (chat IA)" || !seen.Has("admin") {
		t.Fatalf("probe: %d %+v", st, seen)
	}
	// Over HTTP, a person-only POST still needs the CSRF token.
	if resp, _ := c.do("POST", "/api/v1/chat/probe", nil, false); resp.StatusCode != 403 {
		t.Fatalf("without CSRF: %d", resp.StatusCode)
	}
	if resp, _ := c.do("POST", "/api/v1/chat/probe", nil, true); resp.StatusCode != 200 {
		t.Fatalf("with CSRF: %d", resp.StatusCode)
	}
}
