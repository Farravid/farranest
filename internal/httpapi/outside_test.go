package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/outside"
	"github.com/farravid/farranest/internal/secrets"
)

func TestOutsideServers(t *testing.T) {
	desc := "Searches"
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     json.RawMessage
			Method string
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &m)
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"tools": []any{
			map[string]any{"name": "search", "description": desc, "annotations": map[string]any{"readOnlyHint": true}}}}})
	}))
	defer mcpSrv.Close()
	c := newServerWith(t, func(_ context.Context, s *Server) {
		var key [32]byte
		key[3] = 1
		box, _ := secrets.New(secrets.Keys{Seal: key})
		s.Outside = &outside.Service{DB: s.Store.DB, Box: box, Out: s.Out}
	})
	c.setup()
	e := skillsEnv{c, newAssistant(c)}

	st, v := e.send("POST", "/settings/ai/outside", map[string]any{"name": "Web", "url": mcpSrv.URL + "/k-in-the-path", "token": "tok-secret"})
	if st != 201 || v["hasToken"] != true || v["error"] != "" || strings.Contains(fmt.Sprint(v), "tok-secret") {
		t.Fatalf("%d %v", st, v)
	}
	if a := fmt.Sprint(e.last()); !strings.Contains(a, "New outside server “Web”") || strings.Contains(a, "k-in-the-path") || strings.Contains(a, "tok-secret") {
		t.Fatalf("%s", a)
	}
	path := fmt.Sprintf("/settings/ai/outside/%v", v["id"])
	tool := v["tools"].([]any)[0].(map[string]any)
	if tool["state"] != outside.Off {
		t.Fatalf("%v", tool)
	}
	choose := map[string]any{"name": "search", "mark": tool["mark"], "agents": []string{"assistant"}}
	desc = "Searches and more"
	if st, v = e.send("POST", path+"/test", nil); st != 200 {
		t.Fatalf("%d %v", st, v)
	}
	if st, v = e.send("PUT", path+"/tool", choose); st != 409 || v["error"] != "tool_changed" {
		t.Fatalf("approved what nobody saw: %d %v", st, v)
	}
	_, list := e.send("GET", "/settings/ai/outside", nil)
	tool = list["servers"].([]any)[0].(map[string]any)["tools"].([]any)[0].(map[string]any)
	choose["mark"] = tool["mark"]
	if st, v = e.send("PUT", path+"/tool", choose); st != 200 || v["tools"].([]any)[0].(map[string]any)["state"] != outside.On {
		t.Fatalf("%d %v", st, v)
	}
	if st, _ = e.send("PUT", path, map[string]any{"name": "Web", "url": "http://127.0.0.1:1/mcp"}); st != 400 {
		t.Fatalf("the token went to another address: %d", st)
	}
	if st, _ = e.send("DELETE", path, nil); st != 200 {
		t.Fatal(st)
	}
	if st, _ = e.send("DELETE", path, nil); st != 404 {
		t.Fatal(st)
	}
}
