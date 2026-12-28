package httpapi

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/mcp"
)

func TestHandsOffEveryPath(t *testing.T) {
	c := newServerWith(t, func(_ context.Context, s *Server) { s.HandsOff = &handsoff.Marks{DB: s.Store.DB} })
	c.setup()
	_, svc := c.do("POST", "/api/v1/services", map[string]any{"name": "Photos", "url": "https://photos.example.com"}, true)
	path := fmt.Sprintf("/api/v1/services/%.0f", svc["id"])
	mark := fmt.Sprintf("/api/v1/hands-off/service/%.0f", svc["id"])
	name := func() string {
		var n string
		c.srv.Store.DB.QueryRow(`SELECT name FROM services WHERE id=?`, svc["id"]).Scan(&n)
		return n
	}
	key := c.newKey("hermes", []string{"read", "admin"}, false)
	if st, _ := c.bearer(key, "PUT", mark, nil); st != 403 {
		t.Fatalf("a key marks: %d", st)
	}
	if st, _ := c.do("PUT", mark, nil, true); st.StatusCode != 204 {
		t.Fatalf("mark: %d", st.StatusCode)
	}
	if st, _ := c.do("PUT", "/api/v1/hands-off/service/99", nil, true); st.StatusCode != 404 {
		t.Fatalf("nothing to mark: %d", st.StatusCode)
	}
	if n := name(); n != "Photos" {
		t.Fatal(n)
	}

	// An agent, and the assistant without a card, change nothing.
	sam := caller.Caller{Kind: "user", Name: "sam", Actor: "sam", UserID: 1, Via: "chat", Scopes: []string{"read", "admin"}, Unasked: true}
	st, b, err := c.srv.Do(context.Background(), sam, "PATCH", path, map[string]any{"name": "By the assistant"}, nil)
	if err != nil || st != 409 || !strings.Contains(string(b), "hands_off") {
		t.Fatalf("the assistant without asking: %d %s %v", st, b, err)
	}
	if n := name(); n != "Photos" {
		t.Fatal(n)
	}

	// In the chat the call asks for a card, and with it the change is made.
	a := newAssistant(c)
	a.mcp.HandsOff = c.srv.HandsOff
	args := map[string]any{"serviceId": svc["id"], "name": "With a card"}
	v := a.mcp.Judge(context.Background(), a.who, "edit_service", args, mcp.Case{Said: []string{"rename Photos"}})
	if v.Class != mcp.Ask || v.InCase || !strings.Contains(v.Says, "hands off") {
		t.Fatalf("%+v", v)
	}
	sam.Unasked = false
	if st, b, _ := c.srv.Do(context.Background(), sam, "PATCH", path, map[string]any{"name": "With a card"}, nil); st != 200 || name() != "With a card" {
		t.Fatalf("with a card: %d %s", st, b)
	}

	// Over MCP the same tool leaves an approval, which says why and is applied.
	who := caller.Caller{Kind: "apikey", Name: "hermes", Actor: "hermes", KeyID: 1, Scopes: []string{"read", "admin"}}
	res, err := a.mcp.Invoke(context.Background(), who, "edit_service", map[string]any{"serviceId": svc["id"], "name": "By key"})
	if err != nil || res.IsError || name() != "With a card" {
		t.Fatalf("over MCP: %v %+v", err, res)
	}
	stk, ap := c.bearer(key, "PATCH", path, map[string]any{"name": "By key"})
	if stk != 202 || name() != "With a card" {
		t.Fatalf("by key: %d %v", stk, ap)
	}
	id := int64(ap["approval"].(map[string]any)["id"].(float64))
	if _, det := c.do("GET", fmt.Sprintf("/api/v1/approvals/%d", id), nil, false); !strings.Contains(fmt.Sprint(det["detail"]), "With a card") {
		t.Fatalf("the approval does not say why it asks: %v", det)
	}
	c.do("POST", fmt.Sprintf("/api/v1/approvals/%d/approve", id), map[string]any{}, true)
	if n := name(); n != "By key" {
		t.Fatalf("approved and not applied: %s", n)
	}

	// What is not marked stays as it was, and so does the person's own hand.
	_, other := c.do("POST", "/api/v1/services", map[string]any{"name": "Other", "url": "https://other.example.com"}, true)
	if st, _ := c.bearer(key, "PATCH", fmt.Sprintf("/api/v1/services/%.0f", other["id"]), map[string]any{"name": "Free"}); st != 200 {
		t.Fatalf("another service: %d", st)
	}
	if st, _ := c.do("PATCH", path, map[string]any{"name": "Mine"}, true); st.StatusCode != 200 || name() != "Mine" {
		t.Fatalf("the person: %d", st.StatusCode)
	}
	if st, _ := c.do("DELETE", mark, nil, true); st.StatusCode != 204 {
		t.Fatalf("unmark: %d", st.StatusCode)
	}
	if st, _ := c.bearer(key, "PATCH", path, map[string]any{"name": "Free"}); st != 200 {
		t.Fatalf("without the mark: %d", st)
	}
}

// Who runs the change reads the id as the mark does, so none of its spellings
// gets past it.
func TestHandsOffEverySpelling(t *testing.T) {
	c, host, local := newFleetServer(t)
	c.srv.HandsOff = &handsoff.Marks{DB: c.srv.Store.DB, Containers: func() []handsoff.Container {
		return []handsoff.Container{{ID: fmt.Sprintf("%d:web", local), MachineID: local, Name: "web", Local: true}}
	}}
	c.setup()
	key := c.newKey("hermes", []string{"read", "restart", "admin"}, false)
	if st, out := c.bearer(key, "POST", "/api/v1/containers/web/restart", nil); st != 200 || len(host.actions) != 1 {
		t.Fatalf("without the mark: %d %v", st, out)
	}
	mark := func(kind, ref string) {
		t.Helper()
		if err := c.srv.HandsOff.Set(context.Background(), kind, ref, "sam"); err != nil {
			t.Fatal(err)
		}
	}
	mark("container", fmt.Sprintf("%d:web", local))
	for _, id := range []string{"%d:web", "0%d:web", "+%d:web", "%d%%3Aweb", "web", "0:web", "%%77eb"} {
		if strings.Contains(id, "%d") {
			id = fmt.Sprintf(id, local)
		} else {
			id = strings.ReplaceAll(id, "%%", "%")
		}
		if st, out := c.bearer(key, "POST", "/api/v1/containers/"+id+"/restart", nil); st != 202 {
			t.Errorf("restarting %s: %d %v", id, st, out)
		}
	}
	if len(host.actions) != 1 {
		t.Fatalf("it was restarted: %v", host.actions)
	}

	_, svc := c.do("POST", "/api/v1/services", map[string]any{"name": "Photos", "url": "https://photos.example.com"}, true)
	mark("service", fmt.Sprintf("%.0f", svc["id"]))
	for _, id := range []string{"%.0f", "0%.0f", "+%.0f"} {
		if st, out := c.bearer(key, "PATCH", "/api/v1/services/"+fmt.Sprintf(id, svc["id"]), map[string]any{"name": "By key"}); st != 202 {
			t.Errorf("editing %s: %d %v", id, st, out)
		}
	}
}

// Linking something else to what is marked changes it too.
func TestHandsOffLinks(t *testing.T) {
	c := newServerWith(t, func(_ context.Context, s *Server) { s.HandsOff = &handsoff.Marks{DB: s.Store.DB} })
	c.setup()
	service := func(name string) float64 {
		_, v := c.do("POST", "/api/v1/services", map[string]any{"name": name, "url": "https://" + name + ".example.com"}, true)
		return v["id"].(float64)
	}
	monitor := func(name string) float64 {
		_, v := c.do("POST", "/api/v1/monitors", map[string]any{"name": name, "type": "push", "intervalSeconds": 60}, true)
		return v["id"].(float64)
	}
	kept, free := service("kept"), service("free")
	keptMon, freeMon := monitor("kept"), monitor("free")
	c.do("PUT", fmt.Sprintf("/api/v1/hands-off/service/%.0f", kept), nil, true)
	c.do("PUT", fmt.Sprintf("/api/v1/hands-off/monitor/%.0f", keptMon), nil, true)
	key := c.newKey("hermes", []string{"read", "admin"}, false)
	for _, r := range []struct {
		method, path string
		body         map[string]any
		held         bool
	}{
		{"PATCH", fmt.Sprintf("/api/v1/monitors/%.0f", freeMon), map[string]any{"serviceId": kept}, true},
		{"PATCH", fmt.Sprintf("/api/v1/services/%.0f", free), map[string]any{"monitorId": keptMon}, true},
		{"POST", "/api/v1/monitors", map[string]any{"name": "new", "type": "push", "intervalSeconds": 60, "serviceId": kept}, true},
		{"POST", "/api/v1/services", map[string]any{"name": "new", "url": "https://new.example.com", "monitorId": keptMon}, true},
		{"PATCH", fmt.Sprintf("/api/v1/monitors/%.0f", freeMon), map[string]any{"serviceId": free}, false},
		{"PATCH", fmt.Sprintf("/api/v1/services/%.0f", free), map[string]any{"monitorId": freeMon}, false},
		{"PATCH", fmt.Sprintf("/api/v1/services/%.0f", free), map[string]any{"monitorId": 0}, false},
	} {
		st, out := c.bearer(key, r.method, r.path, r.body)
		if r.held != (st == 202) || !r.held && st != 200 {
			t.Errorf("%s %s %v: %d %v", r.method, r.path, r.body, st, out)
		}
	}
}
