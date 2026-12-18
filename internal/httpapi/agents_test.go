package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
)

func newAgentsServer(t *testing.T) *client {
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		s.Agents = &perfiles.Store{DB: s.Store.DB}
		if err := s.Agents.Load(ctx); err != nil {
			t.Fatal(err)
		}
		s.AgentTools = func(c caller.Caller) []string { return []string{"list_services", "restart_container"} }
		seal := func(v string) string { k, _ := s.Settings.Seal(v); return k }
		s.Settings.Update(ctx, func(a *settings.All) error {
			a.AI = settings.AI{Enabled: true, Default: "c1", Conns: []settings.AIConn{
				{ID: "c1", Name: "Local", Provider: "openai", BaseURL: "http://ia.lan:8080/v1", Model: "qwen", Key: seal("settings-key")},
				{ID: "c2", Name: "Claude", Provider: perfiles.ClaudeCode, Model: "sonnet", Key: seal("token-claude")},
				{ID: "c3", Name: "Anthropic", Provider: "anthropic", Model: "claude", Key: seal("sk-propia")}}}
			return nil
		})
	})
	c.setup()
	return c
}

// noSecrets fails if a key, plain or sealed, is anywhere in out.
func noSecrets(t *testing.T, c *client, out any) {
	t.Helper()
	s := fmt.Sprint(out)
	for _, x := range c.srv.Settings.Get().AI.Conns {
		if plain := c.srv.Settings.Reveal(x.Key); x.Key != "" && (strings.Contains(s, x.Key) || strings.Contains(s, plain)) {
			t.Fatalf("the key of %s came out: %s", x.Name, s)
		}
	}
}

// A person chooses an agent's connection and criterio directly, with
// versions; no key ever comes back.
func TestAgentsByPerson(t *testing.T) {
	c := newAgentsServer(t)
	_, list := c.doList("GET", "/api/v1/agents")
	if len(list) != len(perfiles.All) {
		t.Fatalf("%d agentes", len(list))
	}
	for _, a := range list {
		if a["id"] == "asistente" && len(a["tools"].([]any)) != 2 {
			t.Fatalf("the chat lists the caller's MCP tools: %v", a["tools"])
		}
		if m := a["model"].(map[string]any); m["connection"] != "c1" || m["connectionName"] != "Local" || m["chosen"] != false || m["default"] != true || m["model"] != "qwen" || m["hasKey"] != true {
			t.Fatalf("the default connection: %v", m)
		}
	}
	noSecrets(t, c, list)
	_, d := c.do("GET", "/api/v1/agents/actualizaciones", nil, false) // spanish:ok agent id
	p, _ := perfiles.Get("actualizaciones")                           // spanish:ok agent id
	modes := d["modes"].([]any)
	riesgo, _ := p.Mode("riesgo")
	if len(modes) != len(p.Modes) || modes[0].(map[string]any)["contract"] != riesgo.Contract || d["criterio"] != p.Criterio || d["modified"] != false ||
		len(d["versions"].([]any)) != 0 || d["autonomy"] != nil || d["acts"] != nil || len(d["recent"].([]any)) != 0 {
		t.Fatalf("detail: %v", d)
	}
	// The ids of before the merge say where they went.
	if resp, out := c.do("GET", "/api/v1/agents/riesgo", nil, false); resp.StatusCode != 404 || !strings.Contains(fmt.Sprint(out["message"]), "actualizaciones") { // spanish:ok agent id
		t.Fatalf("old id: %d %v", resp.StatusCode, out)
	}

	if resp, out := c.do("PUT", "/api/v1/agents/actualizaciones", map[string]any{"criterio": "  "}, true); resp.StatusCode != 400 { // spanish:ok agent id
		t.Fatalf("empty criterio: %d %v", resp.StatusCode, out)
	}
	for _, bad := range []map[string]any{{"connection": "c9"}, {"model": "opus"}, {"connection": "c2", "model": "--dangerously-skip-permissions"},
		{"provider": "anthropic", "model": "claude", "key": "sk-other"}, {"connection": "c3", "key": "sk-other"}} {
		if resp, out := c.do("PUT", "/api/v1/agents/actualizaciones", map[string]any{"model": bad}, true); resp.StatusCode != 400 { // spanish:ok agent id
			t.Fatalf("%v: %d %v", bad, resp.StatusCode, out)
		}
	}
	if resp, out := c.do("PUT", "/api/v1/agents/vigilante", map[string]any{"autonomy": "todo"}, true); resp.StatusCode != 400 {
		t.Fatalf("bad autonomy: %d %v", resp.StatusCode, out)
	}
	if resp, out := c.do("PUT", "/api/v1/agents/actualizaciones", map[string]any{"autonomy": "automatico"}, true); resp.StatusCode != 400 { // spanish:ok agent id
		t.Fatalf("an agent that doesn't act has no autonomy: %d %v", resp.StatusCode, out)
	}
	if resp, _ := c.do("PUT", "/api/v1/agents/nadie", map[string]any{"criterio": "x"}, true); resp.StatusCode != 404 {
		t.Fatal("unknown agent")
	}

	resp, d := c.do("PUT", "/api/v1/agents/actualizaciones", map[string]any{"criterio": "Be careful.", "note": "too many high ones", "budget": 200000, // spanish:ok agent id
		"model": map[string]any{"connection": "c3"}}, true)
	if resp.StatusCode != 200 || d["modified"] != true || d["version"] != float64(1) || d["criterio"] != "Be careful." {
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
	if got := c.srv.Agents.System("actualizaciones", "riesgo"); !strings.HasPrefix(got, "Be careful.") || !strings.HasSuffix(got, riesgo.Contract) { // spanish:ok agent id
		t.Fatalf("prompt in use: %q", got)
	}

	// Another model on a connection; the connection's own model is no override.
	_, d = c.do("PUT", "/api/v1/agents/asistente", map[string]any{"model": map[string]any{"connection": "c2", "model": "opus"}}, true)
	if m := d["model"].(map[string]any); m["connectionName"] != "Claude" || m["provider"] != "claude-code" || m["model"] != "opus" || m["ownModel"] != true {
		t.Fatalf("opus on Claude: %v", m)
	}
	c.do("PUT", "/api/v1/agents/asistente", map[string]any{"model": map[string]any{"connection": "c2", "model": "sonnet"}}, true)
	if mm := c.srv.Agents.Model("asistente"); mm == nil || *mm != (perfiles.Model{Conn: "c2"}) {
		t.Fatalf("sonnet is Claude's: %+v", mm)
	}

	// Back to the original criterio and the default connection.
	_, d = c.do("PUT", "/api/v1/agents/actualizaciones", map[string]any{"original": true, "model": nil, "budget": 0}, true) // spanish:ok agent id
	if d["modified"] != false || d["version"] != float64(2) || d["model"].(map[string]any)["chosen"] != false || d["budget"].(map[string]any)["paid"] != false ||
		c.srv.Agents.System("actualizaciones", "riesgo") != perfiles.Default("actualizaciones", "riesgo") { // spanish:ok agent id
		t.Fatalf("original: %v", d)
	}
	// Restore version 1: a new version 3 like it.
	resp, d = c.do("POST", "/api/v1/agents/actualizaciones/versions/1/restore", map[string]any{}, true) // spanish:ok agent id
	if resp.StatusCode != 200 || d["version"] != float64(3) || d["criterio"] != "Be careful." || d["model"].(map[string]any)["connection"] != "c3" || d["budget"].(map[string]any)["tokens"] != float64(200000) {
		t.Fatalf("restore: %d %v", resp.StatusCode, d)
	}
	_, v := c.do("GET", "/api/v1/agents/actualizaciones/versions/2", nil, false) // spanish:ok agent id
	if v["original"] != true || v["criterio"] != p.Criterio || v["model"] != nil || v["budget"] != float64(0) {
		t.Fatalf("version 2: %v", v)
	}
	_, v = c.do("GET", "/api/v1/agents/actualizaciones/versions/1", nil, false) // spanish:ok agent id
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
	c.do("PUT", "/api/v1/agents/actualizaciones", map[string]any{"model": nil}, true) // spanish:ok agent id
	if resp, out := c.do("DELETE", "/api/v1/settings/ai/connections/c3", nil, true); resp.StatusCode != 200 {
		t.Fatalf("no longer in use: %d %v", resp.StatusCode, out)
	}
	// A version that used it can't come back.
	if resp, out := c.do("POST", "/api/v1/agents/actualizaciones/versions/1/restore", map[string]any{}, true); resp.StatusCode != 400 { // spanish:ok agent id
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
	if e := c.srv.Agents.Endpoint("asistente", c.srv.Settings.Get().AI); e.ConnName != "OpenRouter" || e.Model != "qwen3-max" {
		t.Fatalf("agents follow the default: %+v", e)
	}
	if resp, out := c.do("DELETE", "/api/v1/settings/ai/connections/c1", nil, true); resp.StatusCode != 200 {
		t.Fatalf("delete: %d %v", resp.StatusCode, out)
	}
	_, au := c.doList("GET", "/api/v1/audit")
	if au[0]["action"] != "settings.ai" || au[0]["undoable"] != true || !strings.Contains(fmt.Sprint(au[0]["summary"]), `connection "Local" deleted`) {
		t.Fatalf("audit: %v", au[0])
	}
}

// The vigilante's autonomy is the pilot's policy of runbooks.on_alert:
// said once, it changes that policy and no version of the agent.
func TestAgentAutonomyIsThePilotPolicy(t *testing.T) {
	c := newAgentsServer(t)
	_, d := c.do("GET", "/api/v1/agents/vigilante", nil, false)
	if d["autonomy"] != "propone" || len(d["acts"].(map[string]any)["actions"].([]any)) != 1 {
		t.Fatalf("ask by default, like the policy: %v %v", d["autonomy"], d["acts"])
	}
	modes := d["modes"].([]any)
	if eff := modes[0].(map[string]any)["effects"].([]any); len(eff) != 3 {
		t.Fatalf("effects: %v", eff)
	}
	resp, d := c.do("PUT", "/api/v1/agents/vigilante", map[string]any{"autonomy": "propone"}, true)
	if resp.StatusCode != 200 || d["autonomy"] != "propone" || d["version"] != float64(0) {
		t.Fatalf("propone: %d %v", resp.StatusCode, d)
	}
	if pol := c.srv.Settings.Get().Pilot.Mode("runbooks.on_alert"); pol != "ask" {
		t.Fatalf("policy: %s", pol)
	}
	c.do("PUT", "/api/v1/agents/vigilante", map[string]any{"autonomy": "nunca"}, true)
	if pol := c.srv.Settings.Get().Pilot.Mode("runbooks.on_alert"); pol != "never" {
		t.Fatalf("policy: %s", pol)
	}
	_, au := c.doList("GET", "/api/v1/audit")
	if au[0]["action"] != "settings.pilot" || au[0]["undoable"] != true || !strings.Contains(fmt.Sprint(au[0]["summary"]), "Watchdog") {
		t.Fatalf("audit: %v", au[0])
	}
	// A key waits for a person, as for any change of an agent.
	tok := c.newKey("hermes", []string{"read", "admin"}, false)
	if st, _ := c.bearer(tok, "PUT", "/api/v1/agents/vigilante", map[string]any{"autonomy": "automatico"}); st != 202 || c.srv.Settings.Get().Pilot.Mode("runbooks.on_alert") != "never" {
		t.Fatalf("automatico by key: %d", st)
	}
}

// An API key (an outside agent, or MCP) only proposes: a person approves
// seeing the diff. It can't send a model's key.
func TestAgentsByKeyWaitsForApproval(t *testing.T) {
	c := newAgentsServer(t)
	tok := c.newKey("hermes", []string{"read", "admin"}, false)

	if st, out := c.bearer(tok, "PUT", "/api/v1/agents/inventario", map[string]any{"model": map[string]any{"provider": "openai", "baseUrl": "http://x:1/v1", "model": "m", "key": "sk"}}); st != 400 {
		t.Fatalf("a key can't carry a model's key: %d %v", st, out)
	}
	// It may ask for another connection that exists; a person approves.
	st, out := c.bearer(tok, "PUT", "/api/v1/agents/inventario", map[string]any{"model": map[string]any{"connection": "c2", "model": "opus"}, "note": "mejor mapa"})
	if st != 202 || c.srv.Agents.Model("inventario") != nil {
		t.Fatalf("connection by key waits: %d %v", st, out)
	}
	_, ap := c.do("GET", fmt.Sprintf("/api/v1/approvals/%d", int64(out["approval"].(map[string]any)["id"].(float64))), nil, false)
	if d := fmt.Sprint(ap["detail"]); !strings.Contains(d, `AI: default connection → "Claude" · opus`) {
		t.Fatalf("detail: %v", d)
	}
	c.do("POST", fmt.Sprintf("/api/v1/approvals/%d/approve", int64(out["approval"].(map[string]any)["id"].(float64))), nil, true)
	if m := c.srv.Agents.Model("inventario"); m == nil || *m != (perfiles.Model{Conn: "c2", Model: "opus"}) {
		t.Fatalf("applied: %+v", m)
	}
	st, out = c.bearer(tok, "PUT", "/api/v1/agents/inventario", map[string]any{"criterio": "Group into 2 zones.", "note": "too many zones"})
	if st != 202 || c.srv.Agents.Current("inventario").Version != 1 {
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
	cur := c.srv.Agents.Current("inventario")
	if cur.Criterio != "Group into 2 zones." || !strings.Contains(cur.By, "key:hermes, approved by sam") || cur.Note != "too many zones" {
		t.Fatalf("applied: %+v", cur)
	}
	// Restoring also waits.
	if st, _ := c.bearer(tok, "POST", "/api/v1/agents/inventario/versions/0/restore", map[string]any{}); st != 202 {
		t.Fatalf("restore by key: %d", st)
	}
	// A key with only "read" sees but can't propose.
	ro := c.newKey("lector", []string{"read"}, false)
	if st, _ := c.bearer(ro, "GET", "/api/v1/agents/inventario", nil); st != 200 {
		t.Fatal("read")
	}
	if st, _ := c.bearer(ro, "PUT", "/api/v1/agents/inventario", map[string]any{"criterio": "x"}); st != 403 {
		t.Fatal("admin needed")
	}
}

// The activity: counts in the list, the latest calls and corrections in
// the detail and in /activity.
func TestAgentsActivity(t *testing.T) {
	c := newAgentsServer(t)
	ctx := context.Background()
	st := c.srv.Agents
	st.Record(ctx, perfiles.Activity{Agent: "actualizaciones", Mode: "antes", Subject: "immich 2.3 → 2.4", Link: "/updates/1:immich", Ref: "update:1:immich@2.4", Model: "qwen", Verdict: "esperar"}) // spanish:ok agent id
	st.Record(ctx, perfiles.Activity{Agent: "actualizaciones", Mode: "riesgo", Subject: "immich-server 2.3 → 2.4", Model: "reglas", Verdict: "riesgo low"})                                           // spanish:ok agent id
	st.Correct(ctx, perfiles.Correction{Agent: "actualizaciones", Mode: "antes", Ref: "update:1:immich@2.4", By: "alex", Kind: "aplicada_en_espera", Summary: "alex applied immich 2.4"})             // spanish:ok agent id
	_, list := c.doList("GET", "/api/v1/agents")
	for _, a := range list {
		act := a["activity"].(map[string]any)
		if a["id"] == "actualizaciones" && (act["today"] != float64(2) || act["corrections"] != float64(1) || act["last"].(map[string]any)["mode"] != "riesgo") { // spanish:ok agent id
			t.Fatalf("counts: %v", act)
		}
		if a["id"] == "inventario" && (act["week"] != float64(0) || act["last"] != nil) {
			t.Fatalf("no activity: %v", act)
		}
	}
	_, d := c.do("GET", "/api/v1/agents/actualizaciones", nil, false) // spanish:ok agent id
	if r := d["recent"].([]any); len(r) != 3 || r[0].(map[string]any)["type"] != "correction" {
		t.Fatalf("recent: %v", r)
	}
	_, es := c.doList("GET", "/api/v1/agents/actualizaciones/activity?limit=1") // spanish:ok agent id
	if len(es) != 1 {
		t.Fatalf("limit: %v", es)
	}
	if resp, _ := c.do("GET", "/api/v1/agents/actualizaciones/activity?limit=0", nil, false); resp.StatusCode != 400 { // spanish:ok agent id
		t.Fatal("bad limit")
	}
}

// The vigilante's diagnosis comes with its incident, marked as untrusted.
func TestIncidentCarriesTheDiagnosis(t *testing.T) {
	c := newAgentsServer(t)
	inc := openIncident(t, c)
	c.srv.Store.DB.Exec(`INSERT INTO incident_diagnoses(incident_id,kind,state,at,summary,body,action,action_id,model) VALUES(?,?,?,?,?,?,?,?,?)`,
		inc, "diagnostico", "done", time.Now().UnixMilli(), "gluetun without VPN", `{"cause":"gluetun","confidence":"alta","evidence":["x"]}`, "Restart gluetun: waits for a person", 4, "qwen")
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
	resp, d := c.do("PUT", "/api/v1/agents/vigilante", map[string]any{"budget": 50000}, true)
	if b := d["budget"].(map[string]any); resp.StatusCode != 200 || b["tokens"] != float64(50000) {
		t.Fatalf("budget: %d %v", resp.StatusCode, d)
	}
}

// The ntfy buttons of an agent's proposal (pilot.askNotify): a one-time token
// decides through the review item, and only the right one, once.
func TestPilotButtons(t *testing.T) {
	c := newAgentsServer(t)
	ctx := context.Background()
	var decided []string
	c.srv.Review = review.New(c.srv.Store.DB, c.srv.Hub)
	c.srv.Review.HandleApprove("pilot.approve", func(context.Context, json.RawMessage) error { decided = append(decided, "approve"); return nil })
	c.srv.Review.HandleReject("pilot.approve", func(context.Context, json.RawMessage) error { decided = append(decided, "reject"); return nil })
	hash := func(s string) []byte { h := sha256.Sum256([]byte(s)); return h[:] }
	add := func(created time.Time) int64 {
		res, err := c.srv.Store.DB.Exec(`INSERT INTO pilot_actions(action,target,title,source,mode,state,created_at,approve_token,reject_token) VALUES('runbooks.on_alert','incident:1','Restart x','agente:vigilante','ask','awaiting',?,?,?)`,
			created.UnixMilli(), hash("si"), hash("no"))
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		rid := c.srv.Review.NeedsApproval(ctx, "pilot", id, "Restart x", "", review.NewAction("pilot.approve", map[string]int64{"id": id}))
		c.srv.Store.DB.Exec(`UPDATE pilot_actions SET review_id=? WHERE id=?`, rid, id)
		return id
	}
	post := func(id int64, verb, tok string) int {
		r, err := http.Post(fmt.Sprintf("%s/api/v1/approvals/pilot/%d/%s?t=%s", c.base, id, verb, tok), "application/json", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	id := add(time.Now())
	if post(id, "approve", "no") != 403 || post(id, "reject", "si") != 403 || len(decided) != 0 {
		t.Fatal("the other button's token must not decide")
	}
	if st := post(id, "approve", "si"); st != 200 || len(decided) != 1 || decided[0] != "approve" {
		t.Fatalf("approve: %d %v", st, decided)
	}
	if post(id, "approve", "si") != 403 {
		t.Fatal("one use only")
	}
	id = add(time.Now())
	if st := post(id, "reject", "no"); st != 200 || decided[1] != "reject" {
		t.Fatalf("reject: %d %v", st, decided)
	}
	// Two taps at once: one decides.
	id = add(time.Now())
	var wg sync.WaitGroup
	var oks atomic.Int32
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if post(id, "approve", "si") == 200 {
				oks.Add(1)
			}
		}()
	}
	wg.Wait()
	if oks.Load() != 1 {
		t.Fatalf("%d decisions", oks.Load())
	}
	if post(add(time.Now().Add(-25*time.Hour)), "approve", "si") != 403 {
		t.Fatal("expired")
	}
}
