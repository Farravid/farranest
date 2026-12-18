package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
)

// With the proxy on the same host any local process can send the header from
// the trusted IP: the settings say so, and the header never signs in an
// account that has a local password (the first admin), nor sets one.
func TestProxyHeaderOnSameHost(t *testing.T) {
	c := newServer(t)
	c.setup()
	resp, out := c.do("PUT", "/api/v1/settings/auth", map[string]any{"proxy": map[string]any{"enabled": true, "header": "Remote-User", "trustedIp": "127.0.0.1"}}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("save proxy: %d %v", resp.StatusCode, out)
	}
	if p := out["auth"].(map[string]any)["proxy"].(map[string]any); p["sameHost"] != true {
		t.Fatalf("no same-host warning for 127.0.0.1: %v", p)
	}
	as := func(method, path, user, csrf string, body any) (int, map[string]any) {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, c.base+path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Remote-User", user)
		req.Header.Set("X-Farranest-CSRF", csrf)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	if _, out := as("GET", "/api/v1/bootstrap", "sam", "", nil); out["authenticated"] == true {
		t.Fatalf("header signed in the local admin: %v", out)
	}
	_, out = as("GET", "/api/v1/bootstrap", "guest", "", nil)
	if out["authenticated"] != true {
		t.Fatalf("header did not sign in a new external account: %v", out)
	}
	code, e := as("POST", "/api/v1/account/password", "guest", out["csrf"].(string), map[string]string{"current": "", "next": "another-long-password"})
	if code != 400 || e["error"] != "external_account" {
		t.Fatalf("external account set a password: %d %v", code, e)
	}
}
