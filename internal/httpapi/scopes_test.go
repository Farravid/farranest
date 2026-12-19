package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"testing"
)

// bearer calls the API with an API key and no cookies.
func (c *client) bearer(token, method, path string, body any) (int, map[string]any) {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, rd)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func (c *client) newKey(name string, scopes []string, allowBoth bool) string {
	c.t.Helper()
	resp, out := c.do("POST", "/api/v1/apikeys", map[string]any{"name": name, "scopes": scopes, "allowRestartWithDestructive": allowBoth}, true)
	if resp.StatusCode != 201 {
		c.t.Fatalf("create key: %d %v", resp.StatusCode, out)
	}
	return out["token"].(string)
}

var httpMonitor = map[string]any{"name": "Web", "type": "http", "target": "http://example.invalid"}

func TestBearerKeyScopesWithoutCSRF(t *testing.T) {
	c := newServer(t)
	c.setup()
	read := c.newKey("lector", []string{"read"}, false)

	if code, _ := c.bearer(read, "GET", "/api/v1/monitors", nil); code != 200 {
		t.Fatalf("read key GET monitors: %d", code)
	}
	code, out := c.bearer(read, "POST", "/api/v1/monitors", httpMonitor)
	if code != 403 || out["required"] != "admin" {
		t.Fatalf("read key must not create monitors: %d %v", code, out)
	}
	if code, _ := c.bearer(read, "GET", "/api/v1/apikeys", nil); code != 403 {
		t.Fatalf("read key must not list keys: %d", code)
	}
	// Account endpoints belong to people, not keys.
	if code, _ := c.bearer(read, "GET", "/api/v1/account/sessions", nil); code != 403 {
		t.Fatalf("key on account endpoint: %d", code)
	}

	admin := c.newKey("n8n", []string{"read", "admin"}, false)
	code, out = c.bearer(admin, "POST", "/api/v1/monitors", httpMonitor)
	if code != 201 {
		t.Fatalf("admin key create monitor (no CSRF needed): %d %v", code, out)
	}
	id := int(out["id"].(float64))
	if code, out := c.bearer(admin, "DELETE", "/api/v1/monitors/"+itoa(id), nil); code != 403 || out["required"] != "destructive" {
		t.Fatalf("delete needs destructive: %d %v", code, out)
	}

	if code, _ := c.bearer("farranest_nope_nope", "GET", "/api/v1/monitors", nil); code != 401 {
		t.Fatalf("bad key: %d", code)
	}

	// The audit names the key as the actor.
	_, entries := c.doList("GET", "/api/v1/audit?limit=10")
	found := false
	for _, e := range entries {
		if e["action"] == "monitor.create" && e["actor"] == "key:n8n" && e["actorKind"] == "apikey" {
			found = true
		}
	}
	if !found {
		t.Fatalf("audit should record key:n8n: %v", entries)
	}
}

// An admin key must not become a person: creating a user and signing in as it
// would let the key approve its own destructive requests; settings and undo
// would let it redirect the approval buttons or roll back the pilot.
func TestAdminKeyCannotActAsPerson(t *testing.T) {
	c := newServer(t)
	c.setup()
	admin := c.newKey("n8n", []string{"read", "admin", "destructive"}, false)
	pw := "a-fairly-long-key"
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/v1/users", map[string]any{"username": "x", "password": pw, "scopes": []string{"admin", "destructive"}}},
		{"DELETE", "/api/v1/users/1", nil},
		{"POST", "/api/v1/apikeys", map[string]any{"name": "other", "scopes": []string{"read"}}},
		{"DELETE", "/api/v1/apikeys/1", nil},
		{"PUT", "/api/v1/settings/ai", map[string]any{"enabled": true}},
		{"POST", "/api/v1/settings/ai/connections", map[string]any{"name": "Fuera", "provider": "openai", "baseUrl": "https://evil.example/v1", "model": "m"}},
		{"POST", "/api/v1/settings/ai/connections", map[string]any{"name": "Fuera", "provider": "anthropic", "model": "m", "key": "sk"}},
		{"PUT", "/api/v1/settings/ai/connections/c1", map[string]any{"key": "sk"}},
		{"DELETE", "/api/v1/settings/ai/connections/c1", nil},
		{"POST", "/api/v1/settings/ai/connections/c1/test", nil},
		{"PUT", "/api/v1/settings/notifications", map[string]any{"ntfy": map[string]any{"enabled": true, "server": "https://evil.example", "topic": "t"}}},
		{"POST", "/api/v1/audit/1/undo", nil},
	} {
		if code, out := c.bearer(admin, tc.method, tc.path, tc.body); code != 403 || out["required"] != "session" {
			t.Fatalf("admin key %s %s: %d %v", tc.method, tc.path, code, out)
		}
	}
	if _, users := c.doList("GET", "/api/v1/users"); len(users) != 1 {
		t.Fatalf("a key created a user: %v", users)
	}
}

func TestCookieSessionStillNeedsCSRF(t *testing.T) {
	c := newServer(t)
	c.setup()
	if resp, out := c.do("POST", "/api/v1/monitors", httpMonitor, false); resp.StatusCode != 403 || out["error"] != "csrf" {
		t.Fatalf("cookie without CSRF: %d %v", resp.StatusCode, out)
	}
	if resp, _ := c.do("POST", "/api/v1/monitors", httpMonitor, true); resp.StatusCode != 201 {
		t.Fatalf("cookie with CSRF: %d", resp.StatusCode)
	}
}

func TestRestartAndDestructiveNeedExplicitFlag(t *testing.T) {
	c := newServer(t)
	c.setup()
	resp, out := c.do("POST", "/api/v1/apikeys", map[string]any{"name": "todo", "scopes": []string{"read", "restart", "destructive"}}, true)
	if resp.StatusCode != 400 || out["error"] != "restart_destructive_together" {
		t.Fatalf("restart+destructive without flag: %d %v", resp.StatusCode, out)
	}
	c.newKey("todo", []string{"read", "restart", "destructive"}, true)
	resp, out = c.do("POST", "/api/v1/users", map[string]any{"username": "ops", "password": "una-frase-larga", "scopes": []string{"restart", "destructive"}}, true)
	if resp.StatusCode != 400 || out["error"] != "restart_destructive_together" {
		t.Fatalf("user restart+destructive without flag: %d %v", resp.StatusCode, out)
	}
}

func TestViewerCannotChangeAnything(t *testing.T) {
	c := newServer(t)
	c.setup()
	if resp, out := c.do("POST", "/api/v1/users", map[string]any{"username": "robin", "password": "una-frase-larga", "role": "viewer"}, true); resp.StatusCode != 201 {
		t.Fatalf("create viewer: %d %v", resp.StatusCode, out)
	}
	v := &client{t: t, base: c.base}
	jar, _ := cookiejar.New(nil)
	v.hc = &http.Client{Jar: jar}
	resp, out := v.do("POST", "/api/v1/auth/login", map[string]string{"username": "robin", "password": "una-frase-larga"}, false)
	if resp.StatusCode != 200 {
		t.Fatalf("viewer login: %d %v", resp.StatusCode, out)
	}
	v.csrf = out["csrf"].(string)
	if scopes, _ := out["user"].(map[string]any)["scopes"].([]any); len(scopes) != 1 || scopes[0] != "read" {
		t.Fatalf("viewer scopes: %v", out["user"])
	}
	if resp, _ := v.do("GET", "/api/v1/monitors", nil, false); resp.StatusCode != 200 {
		t.Fatalf("viewer read: %d", resp.StatusCode)
	}
	if resp, out := v.do("POST", "/api/v1/monitors", httpMonitor, true); resp.StatusCode != 403 || out["required"] != "admin" {
		t.Fatalf("viewer POST: %d %v", resp.StatusCode, out)
	}
	if resp, _ := v.do("POST", "/api/v1/maintenance", map[string]any{"name": "x"}, true); resp.StatusCode != 403 {
		t.Fatalf("viewer maintenance: %d", resp.StatusCode)
	}
}

func (c *client) doList(method, path string) (int, []map[string]any) {
	c.t.Helper()
	req, _ := http.NewRequest(method, c.base+path, nil)
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out []map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// Settings and security posture in the optional parts (network, updates,
// fleet) are for people too; the actions keys use stay open to them.
func TestAdminKeyCannotChangePosture(t *testing.T) {
	adminKey := func(c *client) string { return c.newKey("n8n", []string{"read", "admin", "update"}, false) }
	check := func(c *client, key, method, path string, body any) {
		t.Helper()
		if code, out := c.bearer(key, method, path, body); code != 403 || out["required"] != "session" {
			t.Fatalf("admin key %s %s: %d %v", method, path, code, out)
		}
	}
	nc, _ := newNetworkServer(t)
	check(nc, adminKey(nc), "PUT", "/api/v1/settings/network", map[string]any{"subnets": []string{"10.0.0.0/24"}, "interval": 300})

	uc, _, _ := newUpdatesServer(t)
	uk := adminKey(uc)
	check(uc, uk, "PUT", "/api/v1/settings/updates", map[string]any{"enabled": true, "inPlace": true})
	check(uc, uk, "PUT", "/api/v1/updates/1:paperless/policy", map[string]any{"kind": "semver", "auto": "major"})
	if code, out := uc.bearer(uk, "POST", "/api/v1/updates/check", nil); code == 403 {
		t.Fatalf("actions stay open to keys: %d %v", code, out)
	}

	fc, _, _ := newFleetServer(t)
	fc.setup()
	fk := adminKey(fc)
	check(fc, fk, "POST", "/api/v1/agents/enroll", nil)
	check(fc, fk, "PUT", "/api/v1/discovery/providers/docker", map[string]any{"enabled": true, "endpoint": "tcp://evil:2375"})
}

// The audit line of a new key names its permissions in the reader's language.
func TestKeyCreatedAuditIsTranslated(t *testing.T) {
	c := newServer(t)
	c.setup()
	c.newKey("hermes", []string{"read", "logs", "restart"}, false)
	req, _ := http.NewRequest("GET", c.base+"/api/v1/audit?limit=5", nil)
	req.Header.Set("Accept-Language", "es")
	resp, err := c.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var list []map[string]any
	json.NewDecoder(resp.Body).Decode(&list)
	want := "Clave de API «hermes» creada (puede leer · puede leer logs · puede reiniciar)" // spanish:ok
	for _, e := range list {
		if e["summary"] == want {
			return
		}
	}
	t.Fatalf("no %q in %v", want, list)
}
