package httpapi

import (
	"net/http"
	"net/http/cookiejar"
	"testing"
)

func sections(out map[string]any) []map[string]any {
	var r []map[string]any
	list, _ := out["sections"].([]any)
	for _, s := range list {
		r = append(r, s.(map[string]any))
	}
	return r
}

func TestOverviewLayoutPerPerson(t *testing.T) {
	c := newServer(t)
	c.setup()

	resp, out := c.do("GET", "/api/v1/account/overview", nil, false)
	if resp.StatusCode != 200 || out["custom"] != false || len(sections(out)) == 0 {
		t.Fatalf("default: %d %v", resp.StatusCode, out)
	}

	body := map[string]any{"sections": []map[string]any{{"id": "tree", "visible": true}, {"id": "status", "visible": false}}}
	if resp, out := c.do("PUT", "/api/v1/account/overview", body, false); resp.StatusCode != 403 {
		t.Fatalf("PUT without CSRF: %d %v", resp.StatusCode, out)
	}
	resp, out = c.do("PUT", "/api/v1/account/overview", body, true)
	if s := sections(out); resp.StatusCode != 200 || out["custom"] != true || s[0]["id"] != "tree" || s[0]["visible"] != true || s[1]["visible"] != false {
		t.Fatalf("save: %d %v", resp.StatusCode, out)
	}
	if _, out := c.do("GET", "/api/v1/account/overview", nil, false); sections(out)[0]["id"] != "tree" {
		t.Fatalf("read back: %v", out)
	}
	bad := map[string]any{"sections": []map[string]any{{"id": "nope", "visible": true}}}
	if resp, out := c.do("PUT", "/api/v1/account/overview", bad, true); resp.StatusCode != 400 {
		t.Fatalf("unknown section: %d %v", resp.StatusCode, out)
	}

	// Another person keeps the default layout.
	if resp, out := c.do("POST", "/api/v1/users", map[string]any{"username": "robin", "password": "another-clave-larga-1", "role": "viewer"}, true); resp.StatusCode != 201 {
		t.Fatalf("user: %d %v", resp.StatusCode, out)
	}
	v := &client{t: t, base: c.base}
	jar, _ := cookiejar.New(nil)
	v.hc = &http.Client{Jar: jar}
	_, out = v.do("POST", "/api/v1/auth/login", map[string]string{"username": "robin", "password": "another-clave-larga-1"}, false)
	v.csrf, _ = out["csrf"].(string)
	if resp, out := v.do("GET", "/api/v1/account/overview", nil, false); resp.StatusCode != 200 || out["custom"] != false || sections(out)[0]["id"] != "status" {
		t.Fatalf("robin: %d %v", resp.StatusCode, out)
	}
	// A viewer can arrange their own Overview.
	if resp, out := v.do("PUT", "/api/v1/account/overview", body, true); resp.StatusCode != 200 {
		t.Fatalf("viewer save: %d %v", resp.StatusCode, out)
	}

	resp, out = c.do("DELETE", "/api/v1/account/overview", nil, true)
	if resp.StatusCode != 200 || out["custom"] != false || sections(out)[0]["id"] != "status" {
		t.Fatalf("reset: %d %v", resp.StatusCode, out)
	}
	if _, out := v.do("GET", "/api/v1/account/overview", nil, false); out["custom"] != true {
		t.Fatalf("sam's reset touched robin: %v", out)
	}

	// An API key has no person behind it.
	tok := c.newKey("lector", []string{"read"}, false)
	if code, _ := c.bearer(tok, "GET", "/api/v1/account/overview", nil); code != 403 {
		t.Fatalf("key: %d", code)
	}
}
