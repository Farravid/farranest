package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilot"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
)

func newAgentsServer(t *testing.T, with ...func(*Server)) *client {
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		s.Review = review.New(s.Store.DB, s.Hub)
		s.Agents = &perfiles.Store{DB: s.Store.DB}
		if err := s.Agents.Load(ctx); err != nil {
			t.Fatal(err)
		}
		s.AgentTools = func(c caller.Caller) []string { return []string{"list_services", "restart_container"} }
		seal := func(v string) string { k, _ := s.Settings.Seal(settings.FieldAIKey, v); return k }
		s.Settings.Update(ctx, func(a *settings.All) error {
			a.AI = settings.AI{Enabled: true, Default: "c1", Conns: []settings.AIConn{
				{ID: "c1", Name: "Local", Provider: "openai", BaseURL: "http://ia.lan:8080/v1", Model: "qwen", Key: seal("settings-key")},
				{ID: "c2", Name: "Claude", Provider: perfiles.ClaudeCode, Model: "sonnet", Key: seal("token-claude")},
				{ID: "c3", Name: "Anthropic", Provider: "anthropic", Model: "claude", Key: seal("sk-propia")}}}
			return nil
		})
		for _, f := range with {
			f(s)
		}
	})
	c.setup()
	return c
}

// noSecrets fails if a key, plain or sealed, is anywhere in out.
func noSecrets(t *testing.T, c *client, out any) {
	t.Helper()
	s := fmt.Sprint(out)
	for _, x := range c.srv.Settings.Get().AI.Conns {
		if plain := c.srv.Settings.Reveal(settings.FieldAIKey, x.Key); x.Key != "" && (strings.Contains(s, x.Key) || strings.Contains(s, plain)) {
			t.Fatalf("the key of %s came out: %s", x.Name, s)
		}
	}
}

// A person chooses an agent's connection and criteria directly, with
// versions; no key ever comes back.
func TestAgentsByPerson(t *testing.T) {
	c := newAgentsServer(t)
	_, list := c.doList("GET", "/api/v1/agents")
	if len(list) != len(perfiles.All) {
		t.Fatalf("%d agentes", len(list))
	}
	for _, a := range list {
		if a["id"] == "assistant" && len(a["tools"].([]any)) != 2 {
			t.Fatalf("the chat lists the caller's MCP tools: %v", a["tools"])
		}
		if m := a["model"].(map[string]any); m["connection"] != "c1" || m["connectionName"] != "Local" || m["chosen"] != false || m["default"] != true || m["model"] != "qwen" || m["hasKey"] != true {
			t.Fatalf("the default connection: %v", m)
		}
	}
	noSecrets(t, c, list)
	_, d := c.do("GET", "/api/v1/agents/updates", nil, false)
	p, _ := perfiles.Get("updates")
	modes := d["modes"].([]any)
	riesgo, _ := p.Mode("risk")
	if len(modes) != len(p.Modes) || modes[0].(map[string]any)["contract"] != riesgo.Contract || d["criteria"] != p.Criteria || d["modified"] != false ||
		len(d["versions"].([]any)) != 0 || d["autonomy"] != nil || d["acts"] != nil || len(d["recent"].([]any)) != 0 {
		t.Fatalf("detail: %v", d)
	}
	if resp, out := c.do("GET", "/api/v1/agents/nobody", nil, false); resp.StatusCode != 404 {
		t.Fatalf("unknown id: %d %v", resp.StatusCode, out)
	}

	if resp, out := c.do("PUT", "/api/v1/agents/updates", map[string]any{"criteria": "  "}, true); resp.StatusCode != 400 {
		t.Fatalf("empty criteria: %d %v", resp.StatusCode, out)
	}
	for _, bad := range []map[string]any{{"connection": "c9"}, {"model": "opus"}, {"connection": "c2", "model": "--dangerously-skip-permissions"},
		{"provider": "anthropic", "model": "claude", "key": "sk-other"}, {"connection": "c3", "key": "sk-other"}} {
		if resp, out := c.do("PUT", "/api/v1/agents/updates", map[string]any{"model": bad}, true); resp.StatusCode != 400 {
			t.Fatalf("%v: %d %v", bad, resp.StatusCode, out)
		}
	}
	if resp, out := c.do("PUT", "/api/v1/agents/watchdog", map[string]any{"autonomy": "todo"}, true); resp.StatusCode != 400 {
		t.Fatalf("bad autonomy: %d %v", resp.StatusCode, out)
	}
	if resp, out := c.do("PUT", "/api/v1/agents/updates", map[string]any{"autonomy": "auto"}, true); resp.StatusCode != 400 {
		t.Fatalf("an agent that doesn't act has no autonomy: %d %v", resp.StatusCode, out)
	}
	if resp, _ := c.do("PUT", "/api/v1/agents/nadie", map[string]any{"criteria": "x"}, true); resp.StatusCode != 404 {
		t.Fatal("unknown agent")
	}

	resp, d := c.do("PUT", "/api/v1/agents/updates", map[string]any{"criteria": "Be careful.", "note": "too many high ones", "budget": 200000,
		"model": map[string]any{"connection": "c3"}}, true)
	if resp.StatusCode != 200 || d["modified"] != true || d["version"] != float64(1) || d["criteria"] != "Be careful." {
		t.Fatalf("save: %d %v", resp.StatusCode, d)
	}
	if b := d["budget"].(map[string]any); b["tokens"] != float64(200000) || b["paid"] != true || b["spent"] != float64(0) {
		t.Fatalf("budget on a paid model: %v", b)
	}
	m := d["model"].(map[string]any)
	if m["connection"] != "c3" || m["connectionName"] != "Anthropic" || m["chosen"] != true || m["default"] != false || m["ownModel"] != false || m["model"] != "claude" || m["hasKey"] != true {
		t.Fatalf("chosen connection: %v", m)
	}
	noSecrets(t, c, d)
	if got := c.srv.Agents.System("updates", "risk"); !strings.HasPrefix(got, "Be careful.") || !strings.HasSuffix(got, riesgo.Contract) {
		t.Fatalf("prompt in use: %q", got)
	}

	// Another model on a connection; the connection's own model is no override.
	_, d = c.do("PUT", "/api/v1/agents/assistant", map[string]any{"model": map[string]any{"connection": "c2", "model": "opus"}}, true)
	if m := d["model"].(map[string]any); m["connectionName"] != "Claude" || m["provider"] != "claude-code" || m["model"] != "opus" || m["ownModel"] != true {
		t.Fatalf("opus on Claude: %v", m)
	}
	c.do("PUT", "/api/v1/agents/assistant", map[string]any{"model": map[string]any{"connection": "c2", "model": "sonnet"}}, true)
	if mm := c.srv.Agents.Model("assistant"); mm == nil || *mm != (perfiles.Model{Conn: "c2"}) {
		t.Fatalf("sonnet is Claude's: %+v", mm)
	}

	// The chat has a limit per message, not a budget.
	if resp, d := c.do("PUT", "/api/v1/agents/assistant", map[string]any{"budget": 50000}, true); resp.StatusCode != 400 {
		t.Fatalf("budget of the assistant: %d %v", resp.StatusCode, d)
	}

	// Back to the original criteria and the default connection.
	_, d = c.do("PUT", "/api/v1/agents/updates", map[string]any{"original": true, "model": nil, "budget": 0}, true)
	if d["modified"] != false || d["version"] != float64(2) || d["model"].(map[string]any)["chosen"] != false || d["budget"].(map[string]any)["paid"] != false ||
		c.srv.Agents.System("updates", "risk") != perfiles.Default("updates", "risk") {
		t.Fatalf("original: %v", d)
	}
	// Restore version 1: a new version 3 like it.
	resp, d = c.do("POST", "/api/v1/agents/updates/versions/1/restore", map[string]any{}, true)
	if resp.StatusCode != 200 || d["version"] != float64(3) || d["criteria"] != "Be careful." || d["model"].(map[string]any)["connection"] != "c3" || d["budget"].(map[string]any)["tokens"] != float64(200000) {
		t.Fatalf("restore: %d %v", resp.StatusCode, d)
	}
	_, v := c.do("GET", "/api/v1/agents/updates/versions/2", nil, false)
	if v["original"] != true || v["criteria"] != p.Criteria || v["model"] != nil || v["budget"] != float64(0) {
		t.Fatalf("version 2: %v", v)
	}
	_, v = c.do("GET", "/api/v1/agents/updates/versions/1", nil, false)
	if m := v["model"].(map[string]any); m["connection"] != "c3" || m["connectionName"] != "Anthropic" {
		t.Fatalf("version 1: %v", v)
	}
	_, au := c.doList("GET", "/api/v1/audit")
	if len(au) == 0 || au[0]["action"] != "agent.update" || !strings.Contains(fmt.Sprint(au[0]["summary"]), "Updates agent") {
		t.Fatalf("audit: %v", au[:1])
	}

	// A connection in use can't go, and says who uses it.
	resp, out := c.do("DELETE", "/api/v1/settings/ai/connections/c3", nil, true)
	if resp.StatusCode != 409 || out["error"] != "connection_in_use" || !strings.Contains(fmt.Sprint(out["message"]), "Updates agent") {
		t.Fatalf("in use: %d %v", resp.StatusCode, out)
	}
	if resp, out := c.do("DELETE", "/api/v1/settings/ai/connections/c1", nil, true); resp.StatusCode != 409 || out["error"] != "connection_is_default" {
		t.Fatalf("the default: %d %v", resp.StatusCode, out)
	}
	c.do("PUT", "/api/v1/agents/updates", map[string]any{"model": nil}, true)
	if resp, out := c.do("DELETE", "/api/v1/settings/ai/connections/c3", nil, true); resp.StatusCode != 200 {
		t.Fatalf("no longer in use: %d %v", resp.StatusCode, out)
	}
	// A version that used it can't come back.
	if resp, out := c.do("POST", "/api/v1/agents/updates/versions/1/restore", map[string]any{}, true); resp.StatusCode != 400 {
		t.Fatalf("restore to a deleted connection: %d %v", resp.StatusCode, out)
	}
}

// Settings › AI: a person adds, changes, tests and deletes connections; no
// key ever comes back, and a saved key never goes to another server.
func TestAIConnections(t *testing.T) {
	c := newAgentsServer(t)
	tested := 0
	c.srv.TestAI = func(ctx context.Context, x settings.AIConn) settings.AITest {
		tested++
		return settings.AITest{OK: x.Key != "", Model: x.Model, LatencyMs: 12, Tools: true}
	}
	resp, out := c.do("POST", "/api/v1/settings/ai/connections", map[string]any{"name": "OpenRouter", "provider": "openai", "baseUrl": "https://openrouter.ai/api/v1/", "model": "qwen3", "key": "sk-or"}, true)
	if resp.StatusCode != 201 || out["id"] != "c4" || out["hasKey"] != true || out["default"] != false || out["baseUrl"] != "https://openrouter.ai/api/v1" {
		t.Fatalf("create: %d %v", resp.StatusCode, out)
	}
	if e := lastAudit(t, c, "settings.ai"); e["summary"] != "AI: new connection “OpenRouter” (openai · qwen3)" {
		t.Fatalf("audit: %v", e["summary"])
	}
	if resp, out := c.do("POST", "/api/v1/settings/ai/connections", map[string]any{"name": "openrouter", "provider": "openai", "baseUrl": "https://x/v1", "model": "m"}, true); resp.StatusCode != 400 {
		t.Fatalf("same name: %d %v", resp.StatusCode, out)
	}
	if resp, out := c.do("POST", "/api/v1/settings/ai/connections", map[string]any{"name": "Mal", "provider": "claude-code", "baseUrl": "https://x", "model": "sonnet"}, true); resp.StatusCode != 400 {
		t.Fatalf("claude-code with a URL: %d %v", resp.StatusCode, out)
	}
	// A subscription token is no API key, though both go to Anthropic.
	if resp, out := c.do("PUT", "/api/v1/settings/ai/connections/c3", map[string]any{"provider": "claude-code", "model": "sonnet"}, true); resp.StatusCode != 400 || out["error"] != "secret_needed" {
		t.Fatalf("API key as a token: %d %v", resp.StatusCode, out)
	}
	if resp, out := c.do("POST", "/api/v1/settings/ai/connections/c4/test", nil, true); resp.StatusCode != 200 || out["ok"] != true || tested != 1 {
		t.Fatalf("test: %d %v", resp.StatusCode, out)
	}
	resp, set := c.do("GET", "/api/v1/settings", nil, false)
	ai := set["ai"].(map[string]any)
	conns := ai["connections"].([]any)
	if resp.StatusCode != 200 || ai["default"] != "c1" || len(conns) != 4 || conns[3].(map[string]any)["test"].(map[string]any)["ok"] != true {
		t.Fatalf("settings: %v", ai)
	}
	for _, x := range conns {
		if _, ok := x.(map[string]any)["key"]; ok {
			t.Fatalf("a key field: %v", x)
		}
	}
	noSecrets(t, c, set)
	_, list := c.doList("GET", "/api/v1/settings/ai/connections")
	noSecrets(t, c, list)
	// Changing the server forgets the last test.
	if resp, out := c.do("PUT", "/api/v1/settings/ai/connections/c4", map[string]any{"model": "qwen3-max"}, true); resp.StatusCode != 200 || out["test"] != nil {
		t.Fatalf("update: %d %v", resp.StatusCode, out)
	}
	if resp, out := c.do("PUT", "/api/v1/settings/ai", map[string]any{"default": "c9"}, true); resp.StatusCode != 400 {
		t.Fatalf("unknown default: %d %v", resp.StatusCode, out)
	}
	if resp, _ := c.do("PUT", "/api/v1/settings/ai", map[string]any{"default": "c4"}, true); resp.StatusCode != 200 || c.srv.Settings.Get().AI.Default != "c4" {
		t.Fatal("default")
	}
	if e := c.srv.Agents.Endpoint("assistant", c.srv.Settings.Get().AI); e.ConnName != "OpenRouter" || e.Model != "qwen3-max" {
		t.Fatalf("agents follow the default: %+v", e)
	}
	if resp, out := c.do("DELETE", "/api/v1/settings/ai/connections/c1", nil, true); resp.StatusCode != 200 {
		t.Fatalf("delete: %d %v", resp.StatusCode, out)
	}
	_, au := c.doList("GET", "/api/v1/audit")
	if au[0]["action"] != "settings.ai" || au[0]["undoable"] != true || !strings.Contains(fmt.Sprint(au[0]["summary"]), `connection “Local” deleted`) {
		t.Fatalf("audit: %v", au[0])
	}
}

// The password in the address of a connection is never shown, and saving the
// address as shown keeps it, but only for the same server.
func TestAIConnectionAddressPassword(t *testing.T) {
	c := newAgentsServer(t)
	pw := "hunter" + "22%40x"
	at := func(user, rest string) string { return "http://" + user + ":" + pw + "@" + rest }
	const conns = "/api/v1/settings/ai/connections"
	resp, out := c.do("POST", conns, map[string]any{"name": "Mine", "provider": "openai", "baseUrl": at("sam", "ai.example.com/v1"), "model": "big", "default": true}, true)
	const shown = "http://sam:‹hidden›@ai.example.com/v1"
	if resp.StatusCode != 201 || out["baseUrl"] != shown {
		t.Fatalf("create: %d %v", resp.StatusCode, out)
	}
	path := conns + "/" + out["id"].(string)
	key := c.newKey("reader", []string{"read"}, false)
	for _, get := range []string{conns, "/api/v1/settings", "/api/v1/agents", "/api/v1/agents/assistant", "/api/v1/audit", "/api/v1/outbound"} {
		req, _ := http.NewRequest("GET", c.base+get, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || strings.Contains(string(b), "hunter") {
			t.Errorf("GET %s: %d %s", get, resp.StatusCode, b)
		}
	}
	for _, x := range []struct {
		send, saved string
		code        int
	}{
		{shown, at("sam", "ai.example.com/v1"), 200},
		{"http://sam:‹hidden›@AI.example.com/v2/", at("sam", "AI.example.com/v2"), 200},
		{"http://sam:‹hidden›@evil.example.com/v1", at("sam", "AI.example.com/v2"), 400},
		{"https://sam:‹hidden›@ai.example.com/v1", at("sam", "AI.example.com/v2"), 400},
		{"http://sam:other@ai.example.com/v1", "http://sam:other@ai.example.com/v1", 200},
		{"http://ai.example.com/v1", "http://ai.example.com/v1", 200},
		{shown, "http://ai.example.com/v1", 400}, // there is none to keep
	} {
		resp, out := c.do("PUT", path, map[string]any{"baseUrl": x.send}, true)
		if resp.StatusCode != x.code || x.code == 400 && out["error"] != "secret_needed" {
			t.Errorf("save %s: %d %v", x.send, resp.StatusCode, out)
		}
		if a := c.srv.Settings.Get().AI; a.Conns[len(a.Conns)-1].BaseURL != x.saved {
			t.Errorf("save %s: kept %s", x.send, a.Conns[len(a.Conns)-1].BaseURL)
		}
	}
}

// The vigilante's autonomy is the pilot's policy of what it does on incidents:
// said once, it changes those policies and no version of the agent. An install
// that only let it restart shows the strictest one, and nothing new acts.
func TestAgentAutonomyIsThePilotPolicy(t *testing.T) {
	c := newAgentsServer(t)
	_, d := c.do("GET", "/api/v1/agents/watchdog", nil, false)
	if d["autonomy"] != "ask" || len(d["acts"].(map[string]any)["actions"].([]any)) != 6 {
		t.Fatalf("ask by default, like the policy: %v %v", d["autonomy"], d["acts"])
	}
	modes := d["modes"].([]any)
	if eff := modes[0].(map[string]any)["effects"].([]any); len(eff) != 8 {
		t.Fatalf("effects: %v", eff)
	}
	resp, d := c.do("PUT", "/api/v1/agents/watchdog", map[string]any{"autonomy": "ask"}, true)
	if resp.StatusCode != 200 || d["autonomy"] != "ask" || d["version"] != float64(0) {
		t.Fatalf("ask: %d %v", resp.StatusCode, d)
	}
	if pol := c.srv.Settings.Get().Pilot.Mode("runbooks.on_alert"); pol != "ask" {
		t.Fatalf("policy: %s", pol)
	}
	c.srv.Settings.Update(context.Background(), func(a *settings.All) error {
		a.Pilot.Policies = map[string]string{"runbooks.on_alert": "auto"}
		return nil
	})
	if _, d := c.do("GET", "/api/v1/agents/watchdog", nil, false); d["autonomy"] != "ask" || c.srv.Settings.Get().Pilot.Mode("guests.start") != "ask" {
		t.Fatalf("only restarts were allowed: %v", d["autonomy"])
	}
	c.do("PUT", "/api/v1/agents/watchdog", map[string]any{"autonomy": "auto", "actions": []string{"runbooks.on_alert", "guests.start", "updates.revert", "monitors.fix"}}, true)
	for _, a := range []string{"runbooks.on_alert", "guests.start", "updates.revert", "monitors.fix"} {
		if pol := c.srv.Settings.Get().Pilot.Mode(a); pol != "auto" {
			t.Fatalf("%s: %s", a, pol)
		}
	}
	c.do("PUT", "/api/v1/agents/watchdog", map[string]any{"autonomy": "never"}, true)
	if pol := c.srv.Settings.Get().Pilot.Mode("runbooks.on_alert"); pol != "never" {
		t.Fatalf("policy: %s", pol)
	}
	_, au := c.doList("GET", "/api/v1/audit")
	if au[0]["action"] != "settings.pilot" || au[0]["undoable"] != true || !strings.Contains(fmt.Sprint(au[0]["summary"]), "Watchdog") {
		t.Fatalf("audit: %v", au[0])
	}
	// A key waits for a person, as for any change of an agent.
	tok := c.newKey("hermes", []string{"read", "admin"}, false)
	if st, _ := c.bearer(tok, "PUT", "/api/v1/agents/watchdog", map[string]any{"autonomy": "auto", "actions": []string{"runbooks.on_alert"}}); st != 202 || c.srv.Settings.Get().Pilot.Mode("runbooks.on_alert") != "never" {
		t.Fatalf("auto by key: %d", st)
	}
}

// An install that only let it restart: the page says that its actions differ,
// releasing the brake touches no policy, and "auto" is refused until the person
// names what it turns on.
func TestAutonomyGrantsOnlyWhatIsNamed(t *testing.T) {
	p := &pilot.Pilot{Settings: runningPilot}
	c := newAgentsServer(t, func(s *Server) { p.DB, p.Audit, p.Log, s.Pilot = s.Store.DB, s.Audit, s.Log, p })
	ctx := context.Background()
	const brake = `INSERT INTO pilot_state(key,value) VALUES('brake:agent:watchdog','2026-11-28T10:00:00Z')`
	mode := func(a string) string { return c.srv.Settings.Get().Pilot.Mode(a) }
	set := func(pol map[string]string) {
		c.srv.Settings.Update(ctx, func(a *settings.All) error { a.Pilot.Policies = pol; return nil })
	}
	put := func(body map[string]any) (int, map[string]any, string) {
		resp, out := c.do("PUT", "/api/v1/agents/watchdog", body, true)
		acts, _ := out["acts"].(map[string]any)
		return resp.StatusCode, acts, fmt.Sprint(out)
	}
	set(map[string]string{"runbooks.on_alert": "auto"})
	if _, err := c.srv.Store.DB.Exec(brake); err != nil {
		t.Fatal(err)
	}
	_, d := c.do("GET", "/api/v1/agents/watchdog", nil, false)
	acts := d["acts"].(map[string]any)
	if pols := acts["policies"].(map[string]any); acts["mixed"] != true || acts["brakedSince"] == nil || pols["runbooks.on_alert"] != "auto" || pols["guests.start"] != "ask" {
		t.Fatalf("mixed: %v", acts)
	}
	if st, acts, out := put(map[string]any{"autonomy": "auto"}); st != 400 || acts != nil || !strings.Contains(out, "guests.start, monitors.fix, updates.revert") {
		t.Fatalf("auto without saying what: %d %s", st, out)
	}
	if p.Braked(ctx, "agent:watchdog") == nil {
		t.Fatal("a refused change releases nothing")
	}
	st, acts, out := put(map[string]any{"release": true})
	if st != 200 || acts["brakedSince"] != nil || acts["mixed"] != true {
		t.Fatalf("release: %d %s", st, out)
	}
	for a, want := range map[string]string{"runbooks.on_alert": "auto", "guests.start": "ask", "updates.revert": "ask", "monitors.fix": "ask"} {
		if mode(a) != want {
			t.Errorf("after releasing the brake, %s: %s", a, mode(a))
		}
	}
	if st, _, out := put(map[string]any{"autonomy": "auto", "actions": []string{"guests.start"}}); st != 200 || mode("guests.start") != "auto" || mode("updates.revert") != "ask" {
		t.Fatalf("only the one named: %d %s", st, out)
	}
	if st, _, _ := put(map[string]any{"autonomy": "auto", "actions": []string{"updates.patch"}}); st != 400 || mode("updates.patch") != "auto" {
		t.Fatalf("not one of its actions: %d", st)
	}
	// Already the strictest, and still a change: the rest follow it.
	if st, acts, out := put(map[string]any{"autonomy": "ask"}); st != 200 || acts["mixed"] != false || mode("runbooks.on_alert") != "ask" {
		t.Fatalf("ask for all: %d %s", st, out)
	}
	// Changing its configuration always asks: with the rest on automatic, that
	// alone is not a difference.
	if st, acts, out := put(map[string]any{"autonomy": "auto", "actions": []string{"runbooks.on_alert", "guests.start", "updates.revert", "monitors.fix"}}); st != 200 || acts["mixed"] != false || acts["policies"].(map[string]any)["config.edit"] != "ask" {
		t.Fatalf("auto for all: %d %s", st, out)
	}
	// With everything on automatic there is nothing left to name.
	c.srv.Store.DB.Exec(brake)
	if st, acts, out := put(map[string]any{"autonomy": "auto"}); st != 200 || acts["brakedSince"] != nil {
		t.Fatalf("auto again: %d %s", st, out)
	}
	// By key, the person who approves reads the same names.
	set(map[string]string{"runbooks.on_alert": "auto"})
	tok := c.newKey("hermes", []string{"read", "admin"}, false)
	stk, ap := c.bearer(tok, "PUT", "/api/v1/agents/watchdog", map[string]any{"autonomy": "auto", "actions": []string{"updates.revert"}, "note": "x"})
	if stk != 202 || mode("updates.revert") != "ask" {
		t.Fatalf("by key: %d %v", stk, ap)
	}
	_, det := c.do("GET", fmt.Sprintf("/api/v1/approvals/%d", int64(ap["approval"].(map[string]any)["id"].(float64))), nil, false)
	if s := fmt.Sprint(det["detail"]); !strings.Contains(s, "Autonomy: updates.revert: ask → auto") || strings.Contains(s, "guests.start") {
		t.Fatalf("detail: %s", s)
	}
}

// An approval does what it said the day it was asked for: neither a policy that
// a person tightened since, nor the model, which the request did not mention.
func TestAnApprovalGrantsWhatItShowed(t *testing.T) {
	c := newAgentsServer(t)
	ctx := context.Background()
	set := func(first string) {
		c.srv.Settings.Update(ctx, func(a *settings.All) error {
			a.Pilot.Policies = map[string]string{"runbooks.on_alert": first}
			return nil
		})
	}
	set("auto")
	tok := c.newKey("hermes", []string{"read", "admin"}, false)
	st, ap := c.bearer(tok, "PUT", "/api/v1/agents/watchdog", map[string]any{"autonomy": "auto", "actions": []string{"runbooks.on_alert", "updates.revert"}, "note": "x"})
	if st != 202 {
		t.Fatalf("%d %v", st, ap)
	}
	id := int64(ap["approval"].(map[string]any)["id"].(float64))
	var body string
	c.srv.Store.DB.QueryRow(`SELECT body FROM approvals WHERE id=?`, id).Scan(&body)
	if body == "" || strings.Contains(body, "model") || strings.Contains(body, "runbooks.on_alert") {
		t.Fatalf("kept: %s", body)
	}
	set("never")
	c.do("POST", fmt.Sprintf("/api/v1/approvals/%d/approve", id), map[string]any{}, true)
	if set := c.srv.Settings.Get().Pilot; set.Mode("runbooks.on_alert") != "never" || set.Mode("updates.revert") != "auto" {
		t.Fatalf("applied: %v", set.Policies)
	}
}

// Whoever approves too late hears why nothing was done.
func TestApprovingTooLate(t *testing.T) {
	c, _, _ := newFleetServer(t)
	c.setup()
	ctx := context.Background()
	for result, want := range map[string]string{
		pilot.ErrChanged.Error():   "It changed since",
		"the alert already closed": "already closed",
	} {
		c.srv.Review.HandleApprove("pilot.approve", func(context.Context, json.RawMessage) error {
			c.srv.Store.DB.Exec(`UPDATE pilot_actions SET state='skipped', result=?`, result)
			return review.AlreadyDecided{State: "acked", By: "system"}
		})
		rid := c.srv.Review.NeedsApproval(ctx, "pilot", 1, "Restart x", "", review.NewAction("pilot.approve", map[string]int64{"id": 1}))
		c.srv.Store.DB.Exec(`DELETE FROM pilot_actions`)
		if _, err := c.srv.Store.DB.Exec(`INSERT INTO pilot_actions(action,target,title,source,mode,state,created_at,review_id) VALUES('runbooks.on_alert','incident:1','Restart x','agent:watchdog','ask','awaiting',0,?)`, rid); err != nil {
			t.Fatal(err)
		}
		resp, out := c.do("POST", fmt.Sprintf("/api/v1/review/%d/approve", rid), map[string]any{}, true)
		if msg, _ := out["message"].(string); resp.StatusCode != 409 || !strings.Contains(msg, want) {
			t.Errorf("%s: %d %v", result, resp.StatusCode, out)
		}
	}
}

// An API key (an outside agent, or MCP) only proposes: a person approves
// seeing the diff. It can't send a model's key.
func TestAgentsByKeyWaitsForApproval(t *testing.T) {
	c := newAgentsServer(t)
	tok := c.newKey("hermes", []string{"read", "admin"}, false)

	if st, out := c.bearer(tok, "PUT", "/api/v1/agents/inventory", map[string]any{"model": map[string]any{"provider": "openai", "baseUrl": "http://x:1/v1", "model": "m", "key": "sk"}}); st != 400 {
		t.Fatalf("a key can't carry a model's key: %d %v", st, out)
	}
	// It may ask for another connection that exists; a person approves.
	st, out := c.bearer(tok, "PUT", "/api/v1/agents/inventory", map[string]any{"model": map[string]any{"connection": "c2", "model": "opus"}, "note": "mejor mapa"})
	if st != 202 || c.srv.Agents.Model("inventory") != nil {
		t.Fatalf("connection by key waits: %d %v", st, out)
	}
	_, ap := c.do("GET", fmt.Sprintf("/api/v1/approvals/%d", int64(out["approval"].(map[string]any)["id"].(float64))), nil, false)
	if d := fmt.Sprint(ap["detail"]); !strings.Contains(d, `AI: default connection → “Claude” · opus`) {
		t.Fatalf("detail: %v", d)
	}
	c.do("POST", fmt.Sprintf("/api/v1/approvals/%d/approve", int64(out["approval"].(map[string]any)["id"].(float64))), nil, true)
	if m := c.srv.Agents.Model("inventory"); m == nil || *m != (perfiles.Model{Conn: "c2", Model: "opus"}) {
		t.Fatalf("applied: %+v", m)
	}
	st, out = c.bearer(tok, "PUT", "/api/v1/agents/inventory", map[string]any{"criteria": "Group into 2 zones.", "note": "too many zones"})
	if st != 202 || c.srv.Agents.Current("inventory").Version != 1 {
		t.Fatalf("waits: %d %v", st, out)
	}
	apID := int64(out["approval"].(map[string]any)["id"].(float64))
	_, ap = c.do("GET", fmt.Sprintf("/api/v1/approvals/%d", apID), nil, false)
	if s := fmt.Sprint(ap["summary"]); !strings.Contains(s, "Inventory agent") || !strings.Contains(s, "too many zones") {
		t.Fatalf("summary: %v", s)
	}
	if d := fmt.Sprint(ap["detail"]); !strings.Contains(d, "+ Group into 2 zones.") || !strings.Contains(d, "- You are the Farranest inventory agent") {
		t.Fatalf("detail: %v", d)
	}
	if resp, got := c.do("POST", fmt.Sprintf("/api/v1/approvals/%d/approve", apID), nil, true); resp.StatusCode != 200 || got["status"] != "approved" {
		t.Fatalf("approve: %d %v", resp.StatusCode, got)
	}
	cur := c.srv.Agents.Current("inventory")
	if cur.Criteria != "Group into 2 zones." || !strings.Contains(cur.By, "key:hermes, approved by sam") || cur.Note != "too many zones" {
		t.Fatalf("applied: %+v", cur)
	}
	// Restoring also waits.
	if st, _ := c.bearer(tok, "POST", "/api/v1/agents/inventory/versions/0/restore", map[string]any{}); st != 202 {
		t.Fatalf("restore by key: %d", st)
	}
	// A key with only "read" sees but can't propose.
	ro := c.newKey("lector", []string{"read"}, false)
	if st, _ := c.bearer(ro, "GET", "/api/v1/agents/inventory", nil); st != 200 {
		t.Fatal("read")
	}
	if st, _ := c.bearer(ro, "PUT", "/api/v1/agents/inventory", map[string]any{"criteria": "x"}); st != 403 {
		t.Fatal("admin needed")
	}
}

// The activity: counts in the list, the latest calls and corrections in
// the detail and in /activity.
func TestAgentsActivity(t *testing.T) {
	c := newAgentsServer(t)
	ctx := context.Background()
	st := c.srv.Agents
	st.Record(ctx, perfiles.Activity{Agent: "updates", Mode: "before", Subject: "immich 2.3 → 2.4", Link: "/updates/1:immich", Ref: "update:1:immich@2.4", Model: "qwen", Verdict: "wait"})
	st.Record(ctx, perfiles.Activity{Agent: "updates", Mode: "risk", Subject: "immich-server 2.3 → 2.4", Model: "rules", Verdict: "Risk low"})
	st.Correct(ctx, perfiles.Correction{Agent: "updates", Mode: "before", Ref: "update:1:immich@2.4", By: "alex", Kind: "applied_while_waiting", Summary: "alex applied immich 2.4"})
	_, list := c.doList("GET", "/api/v1/agents")
	for _, a := range list {
		act := a["activity"].(map[string]any)
		if a["id"] == "updates" && (act["today"] != float64(2) || act["corrections"] != float64(1) || act["last"].(map[string]any)["mode"] != "risk") {
			t.Fatalf("counts: %v", act)
		}
		if a["id"] == "inventory" && (act["week"] != float64(0) || act["last"] != nil) {
			t.Fatalf("no activity: %v", act)
		}
	}
	_, d := c.do("GET", "/api/v1/agents/updates", nil, false)
	if r := d["recent"].([]any); len(r) != 3 || r[0].(map[string]any)["type"] != "correction" {
		t.Fatalf("recent: %v", r)
	}
	_, es := c.doList("GET", "/api/v1/agents/updates/activity?limit=1")
	if len(es) != 1 {
		t.Fatalf("limit: %v", es)
	}
	if resp, _ := c.do("GET", "/api/v1/agents/updates/activity?limit=0", nil, false); resp.StatusCode != 400 {
		t.Fatal("bad limit")
	}
}

// The vigilante's diagnosis comes with its incident, marked as untrusted.
func TestIncidentCarriesTheDiagnosis(t *testing.T) {
	c := newAgentsServer(t)
	inc := openIncident(t, c)
	c.srv.Store.DB.Exec(`INSERT INTO incident_diagnoses(incident_id,kind,state,at,summary,body,action,action_id,model) VALUES(?,?,?,?,?,?,?,?,?)`,
		inc, "diagnosis", "done", time.Now().UnixMilli(), "gluetun without VPN", `{"cause":"gluetun","confidence":"high","evidence":["x"]}`, "Restart gluetun: waits for a person", 4, "qwen")
	_, got := c.do("GET", fmt.Sprintf("/api/v1/incidents/%d", inc), nil, false)
	ds, _ := got["diagnoses"].([]any)
	if len(ds) != 1 || ds[0].(map[string]any)["summary"] != "gluetun without VPN" || ds[0].(map[string]any)["actionId"] != float64(4) {
		t.Fatalf("%v", got["diagnoses"])
	}
	if !strings.Contains(fmt.Sprint(got["untrusted"]), "diagnoses") {
		t.Fatalf("untrusted: %v", got["untrusted"])
	}
	_, list := c.doList("GET", "/api/v1/incidents")
	if len(list) == 0 || len(list[0]["diagnoses"].([]any)) != 1 {
		t.Fatalf("list: %v", list)
	}
	// The budget is the agent's: no version, no policy.
	resp, d := c.do("PUT", "/api/v1/agents/watchdog", map[string]any{"budget": 50000}, true)
	if b := d["budget"].(map[string]any); resp.StatusCode != 200 || b["tokens"] != float64(50000) {
		t.Fatalf("budget: %d %v", resp.StatusCode, d)
	}
}

func TestStrictestPolicy(t *testing.T) {
	both := []string{"services.classify", "devices.name"}
	cases := []struct {
		name     string
		policies map[string]string
		actions  []string
		want     string
	}{
		{"no actions", nil, nil, ""},
		{"default is auto", nil, both, "auto"},
		{"one action sets it", map[string]string{"services.classify": "ask"}, both, "ask"},
		{"strictest counts", map[string]string{"services.classify": "ask", "devices.name": "never"}, both, "never"},
		{"other actions do not count", map[string]string{"runbooks.on_alert": "never"}, both, "auto"},
	}
	for _, c := range cases {
		if got := strictestPolicy(settings.Pilot{Policies: c.policies}, c.actions); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// Every agent says what it settles on its own; the inventory's follows the
// pilot's policy of its actions, the others don't carry one.
func TestAgentsSayWhatTheyDecide(t *testing.T) {
	c := newAgentsServer(t)
	want := map[string]string{"watchdog": "restarts", "updates": "verdicts", "inventory": "applies", "diagrams": "diagrams", "assistant": "confirm", "review": "restarts"}
	for id, kind := range want {
		_, d := c.do("GET", "/api/v1/agents/"+id, nil, false)
		dec, _ := d["decides"].(map[string]any)
		if dec["kind"] != kind {
			t.Fatalf("%s decides: %v", id, d["decides"])
		}
		if (id == "watchdog" || id == "inventory" || id == "review") != (dec["policy"] != nil) {
			t.Fatalf("%s policy: %v", id, dec["policy"])
		}
	}
	_, d := c.do("GET", "/api/v1/agents/inventory", nil, false)
	if d["autonomy"] != nil {
		t.Fatalf("the inventory's policy is not an autonomy to set: %v", d["autonomy"])
	}
	if _, err := c.srv.Settings.Update(context.Background(), func(a *settings.All) error {
		if a.Pilot.Policies == nil {
			a.Pilot.Policies = map[string]string{}
		}
		a.Pilot.Policies["devices.name"] = "never"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, d = c.do("GET", "/api/v1/agents/inventory", nil, false)
	if dec := d["decides"].(map[string]any); dec["policy"] != "never" {
		t.Fatalf("policy follows the pilot: %v", dec)
	}
}

// The column shows what the pilot does now: paused, auto is ask; without the
// pilot's AI the inventory agent is never asked.
func TestAgentsDecidesFollowPilotState(t *testing.T) {
	c := newAgentsServer(t)
	set := func(paused, useAI bool) {
		t.Helper()
		if _, err := c.srv.Settings.Update(context.Background(), func(a *settings.All) error {
			a.Pilot.Paused, a.Pilot.UseAI = paused, useAI
			a.Pilot.Policies = map[string]string{"runbooks.on_alert": "auto", "guests.start": "auto", "updates.revert": "auto", "monitors.fix": "auto", "services.classify": "auto", "devices.name": "auto"}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	policy := func(id string) any {
		_, d := c.do("GET", "/api/v1/agents/"+id, nil, false)
		return d["decides"].(map[string]any)["policy"]
	}
	set(false, true)
	if policy("watchdog") != "auto" || policy("inventory") != "auto" {
		t.Fatalf("running: %v %v", policy("watchdog"), policy("inventory"))
	}
	set(true, true)
	if policy("watchdog") != "ask" || policy("inventory") != "ask" {
		t.Fatalf("paused shows ask: %v %v", policy("watchdog"), policy("inventory"))
	}
	set(false, false)
	if policy("inventory") != "never" || policy("watchdog") != "auto" {
		t.Fatalf("no pilot AI: the inventory does nothing alone: %v %v", policy("inventory"), policy("watchdog"))
	}
	_, d := c.do("GET", "/api/v1/agents/watchdog", nil, false)
	if d["autonomy"] != "auto" {
		t.Fatalf("the autonomy to edit stays the stored policy: %v", d["autonomy"])
	}
}

func TestShownPolicy(t *testing.T) {
	for _, c := range []struct {
		paused   bool
		in, want string
	}{{false, "auto", "auto"}, {true, "auto", "ask"}, {true, "never", "never"}, {true, "ask", "ask"}} {
		if got := shownPolicy(settings.Pilot{Paused: c.paused}, c.in); got != c.want {
			t.Errorf("paused=%v %s: got %s, want %s", c.paused, c.in, got, c.want)
		}
	}
}

// Every incident of the list has its own fixes, diagnoses and escalation, and
// one without any says so with an empty list.
func TestIncidentListKeepsEachOnesOwn(t *testing.T) {
	c := newAgentsServer(t)
	first := openIncident(t, c)
	add := func() int64 {
		res, err := c.srv.Store.DB.Exec(`INSERT INTO incidents(monitor_id,status,started_at,cause,message) SELECT monitor_id,status,started_at,cause,message FROM incidents WHERE id=?`, first)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	second, bare := add(), add()
	for id, what := range map[int64]string{first: "one", second: "two"} {
		for _, q := range []string{
			`INSERT INTO incident_remediations(incident_id,actor,action,at,check_at) VALUES(?,'sam',?,1,1)`,
			`INSERT INTO incident_diagnoses(incident_id,kind,state,at,summary) VALUES(?,'diagnosis','done',1,?)`,
		} {
			if _, err := c.srv.Store.DB.Exec(q, id, what); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := c.srv.Store.DB.Exec(`INSERT INTO incident_escalations(incident_id,at,reason) VALUES(?,1,'x')`, second); err != nil {
		t.Fatal(err)
	}
	_, list := c.doList("GET", "/api/v1/incidents")
	got := map[int64]string{}
	for _, in := range list {
		var texts []any
		fixes, diagnoses := in["remediations"].([]any), in["diagnoses"].([]any)
		for _, f := range fixes {
			texts = append(texts, f.(map[string]any)["action"])
		}
		for _, d := range diagnoses {
			texts = append(texts, d.(map[string]any)["summary"])
		}
		got[int64(in["id"].(float64))] = fmt.Sprint(texts, in["escalated"])
	}
	if got[first] != "[one one] false" || got[second] != "[two two] true" || got[bare] != "[] false" {
		t.Fatalf("%v", got)
	}
}

// Deleting the connection Farranest found answers its card: it would come back
// at the next search, and the card would be left without what it asks about.
func TestDeletingTheFoundAIRejectsItsCard(t *testing.T) {
	const found = "http://ollama.home.arpa:11434/v1"
	for name, x := range map[string]struct {
		card    any
		decided bool // approved before
		mine    bool // the person added another one, now the default
		delete  string
		want    string
		ignored bool
	}{
		"only one":              {card: settings.AIConn{BaseURL: found}, delete: "c1", want: "rejected", ignored: true},
		"with another":          {card: settings.AIConn{BaseURL: found}, mine: true, delete: "c1", want: "rejected", ignored: true},
		"the other one":         {card: settings.AIConn{BaseURL: "http://gone.home.arpa/v1"}, mine: true, delete: "c1", want: "open"},
		"already approved":      {card: settings.AIConn{BaseURL: found}, decided: true, delete: "c1", want: "approved", ignored: true},
		"old card":              {card: nil, delete: "c1", want: "rejected", ignored: true},
		"old card, another one": {card: nil, mine: true, delete: "c1", want: "open"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newAgentsServer(t)
			ctx := context.Background()
			yes := func(context.Context, json.RawMessage) error { return nil }
			c.srv.Review.HandleApprove("ai.auto", yes)
			c.srv.Review.HandleReject("ai.auto", yes)
			c.srv.Settings.Update(ctx, func(a *settings.All) error {
				a.AI = settings.AI{Default: "c1", Source: "auto", AutoFrom: "Ollama", Conns: []settings.AIConn{{ID: "c1", Name: "Local", Provider: "openai", BaseURL: found, Model: "qwen3"}}}
				return nil
			})
			id := c.srv.Review.NeedsApproval(ctx, "ai", "auto", "Use Ollama as the AI?", "", review.NewAction("ai.auto", x.card))
			if x.decided {
				c.srv.Review.Decide(ctx, id, "approve", "sam")
			}
			if x.mine {
				if resp, out := c.do("POST", "/api/v1/settings/ai/connections", map[string]any{"name": "Mine", "provider": "openai", "baseUrl": "https://ai.example.com/v1", "model": "big", "default": true}, true); resp.StatusCode != 201 {
					t.Fatalf("add: %d %v", resp.StatusCode, out)
				}
				if ai := c.srv.Settings.Get().AI; ai.Source != "person" || ai.AutoFrom != "" {
					t.Errorf("the person's own is shown as found on the network: %+v", ai)
				}
			}
			if resp, out := c.do("DELETE", "/api/v1/settings/ai/connections/"+x.delete, nil, true); resp.StatusCode != 200 {
				t.Fatalf("delete: %d %v", resp.StatusCode, out)
			}
			it, _, err := c.srv.Review.Get(ctx, id)
			if err != nil || it.State != x.want || x.want == "rejected" && it.DecidedBy == "" {
				t.Errorf("the card: %q by %q %v, want %q", it.State, it.DecidedBy, err, x.want)
			}
			if got := review.Ignored(ctx, c.srv.Store.DB, "ai", "auto"); got != x.ignored {
				t.Errorf("ignored: %v", got)
			}
		})
	}
}
