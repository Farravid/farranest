package httpapi

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/updates"
)

// A person acting through the in-panel chat keeps their own scopes and the
// audit says it came from the chat (ARCHITECTURE.md).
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

// The chat's card shows a title, not the diff, and a host fix is written and
// brought up at once: confirming it in the chat does not apply it.
func TestChatCannotApplyHostFix(t *testing.T) {
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		s.Updates = &updates.Manager{DB: s.Store.DB}
	})
	c.setup()
	ctx := context.Background()
	if _, err := c.srv.Store.DB.ExecContext(ctx, `INSERT INTO update_fixes(id,run_id,container_id,state,created_at,data) VALUES(5,1,'1:app','proposed',1,?)`,
		`{"hostLocation":{"machineId":1,"path":"/opt/appdata/app/compose.yaml","service":"app"}}`); err != nil {
		t.Fatal(err)
	}
	sam := caller.Caller{Kind: "user", UserID: 1, Via: "chat"}
	st, body, err := c.srv.Do(ctx, sam, "POST", "/api/v1/updates/fixes/5/pr", nil, nil)
	if err != nil || st != 409 || !strings.Contains(string(body), "apply_from_update") {
		t.Fatalf("chat applying a host fix: %d %s %v", st, body, err)
	}
}

// A chat turn goes on without its page, but not past the session it was asked from.
func TestChatEndsWithItsSession(t *testing.T) {
	c := newServer(t)
	c.setup()
	ctx := context.Background()
	var session, user int64
	if err := c.srv.Store.DB.QueryRow(`SELECT id,user_id FROM sessions ORDER BY id DESC LIMIT 1`).Scan(&session, &user); err != nil {
		t.Fatal(err)
	}
	sam := caller.Caller{Kind: "user", UserID: user, SessionID: session, Via: "chat"}
	if st, _, err := c.srv.Do(ctx, sam, "GET", "/api/v1/monitors", nil, nil); err != nil || st != 200 {
		t.Fatalf("signed in: %d %v", st, err)
	}
	c.srv.Store.DB.Exec(`DELETE FROM sessions WHERE id=?`, session)
	if _, _, err := c.srv.Do(ctx, sam, "GET", "/api/v1/monitors", nil, nil); err != errSessionGone {
		t.Fatalf("signed out: %v", err)
	}
	sam.SessionID = 0 // a proxy signs them in: there is no session to look at
	if st, _, err := c.srv.Do(ctx, sam, "GET", "/api/v1/monitors", nil, nil); err != nil || st != 200 {
		t.Fatalf("by proxy: %d %v", st, err)
	}
}
