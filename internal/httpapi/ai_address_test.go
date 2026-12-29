package httpapi

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// A user without a password may be a token: it is hidden like a password,
// kept when the address is saved as shown, and never goes to another server.
func TestTokenInTheAddress(t *testing.T) {
	c := newAgentsServer(t)
	token := "hunter" + "22"
	const conns = "/api/v1/settings/ai/connections"
	saved := func() string { a := c.srv.Settings.Get().AI; return a.Conns[len(a.Conns)-1].BaseURL }
	for _, host := range []string{"ai.example.com", "ai.example.com:8443", "[2001:db8::1]:8080"} {
		full := "https://" + token + "@" + host + "/v1"
		_, out := c.do("POST", conns, map[string]any{"name": host, "provider": "openai", "baseUrl": full, "model": "big", "default": true}, true)
		shown := "https://‹hidden›@" + host + "/v1"
		if out["baseUrl"] != shown {
			t.Fatalf("shown as %v", out)
		}
		path := conns + "/" + out["id"].(string)
		if resp, _ := c.do("PUT", path, map[string]any{"baseUrl": shown}, true); resp.StatusCode != 200 || saved() != full {
			t.Errorf("saved as shown: %d %s", resp.StatusCode, saved())
		}
		if resp, _ := c.do("PUT", path, map[string]any{"baseUrl": "https://‹hidden›@evil.example.com/v1"}, true); resp.StatusCode != 400 || saved() != full {
			t.Errorf("another server: %d %s", resp.StatusCode, saved())
		}
	}
	key := c.newKey("reader", []string{"read"}, false)
	for _, get := range []string{conns, "/api/v1/settings", "/api/v1/agents", "/api/v1/agents/assistant"} {
		req, _ := http.NewRequest("GET", c.base+get, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || strings.Contains(string(b), token) {
			t.Errorf("GET %s: %d %s", get, resp.StatusCode, b)
		}
	}
	// An address without a user stays as it is.
	for _, u := range []string{"http://ai.example.com:8080/v1", "http://[2001:db8::1]:8080/v1", "http://ai.example.com/v1@x", ""} {
		if got := maskAddress(u); got != u {
			t.Errorf("maskAddress(%q) = %q", u, got)
		}
	}
}
