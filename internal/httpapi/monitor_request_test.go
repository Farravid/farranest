package httpapi

import (
	"strconv"
	"testing"
)

// A PATCH is decoded on top of the stored monitor: what it carries must not
// inherit the stored secrets.
func TestMonitorPatchDoesNotInheritSecrets(t *testing.T) {
	c := newServer(t)
	c.setup()
	resp, out := c.do("POST", "/api/v1/monitors", map[string]any{"name": "api", "type": "http", "target": "https://api.example.com/",
		"auth": "basic", "authUser": "ops", "authSecret": "hunter2",
		"headers": []map[string]any{{"name": "X-Api-Key", "value": "k-123", "secret": true}}}, true)
	if resp.StatusCode != 201 {
		t.Fatalf("create: %d %v", resp.StatusCode, out)
	}
	id := int64(out["id"].(float64))
	path := "/api/v1/monitors/" + strconv.FormatInt(id, 10)

	// A plain header where the secret one was keeps its own value.
	if resp, out := c.do("PATCH", path, map[string]any{"headers": []map[string]any{{"name": "X-Plain", "value": "a"}}}, true); resp.StatusCode != 200 {
		t.Fatalf("patch headers: %d %v", resp.StatusCode, out)
	}
	cfg, _, _ := c.srv.Engine.Snapshot(id)
	if len(cfg.Headers) != 1 || cfg.Headers[0].Secret || cfg.Headers[0].Value != "a" {
		t.Fatalf("headers: %+v", cfg.Headers)
	}

	// Basic to bearer does not turn the password into a token.
	if resp, out := c.do("PATCH", path, map[string]any{"auth": "bearer"}, true); resp.StatusCode != 400 || out["error"] != "auth_secret_required" {
		t.Fatalf("basic → bearer: %d %v", resp.StatusCode, out)
	}

	// Another Host behind the same proxy is another service.
	for _, hs := range [][]map[string]any{
		{{"name": "Host", "value": "admin.example.com"}},
		{{"name": "X-Plain", "value": "a"}, {"name": "host", "value": "admin.example.com"}},
	} {
		if resp, out := c.do("PATCH", path, map[string]any{"headers": hs}, true); resp.StatusCode != 400 || out["error"] != "secret_needed" {
			t.Fatalf("host %v: %d %v", hs, resp.StatusCode, out)
		}
	}
}
