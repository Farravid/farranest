package httpapi

import (
	"testing"

	"github.com/farravid/farranest/internal/settings"
)

// A stored secret never follows a new address: whoever edits the URL would
// receive it without ever having seen it.
func TestStoredSecretDoesNotFollowNewHost(t *testing.T) {
	c := newServer(t)
	c.setup()
	put := func(path string, body map[string]any) (int, map[string]any) {
		t.Helper()
		resp, out := c.do("PUT", path, body, true)
		return resp.StatusCode, out
	}
	ntfy := func(server string, token *string) map[string]any {
		n := map[string]any{"enabled": true, "server": server, "topic": "farranest", "clickBaseUrl": ""}
		if token != nil {
			n["token"] = *token
		}
		return map[string]any{"ntfy": n}
	}
	tok := "tk-uno"
	if code, out := put("/api/v1/settings/notifications", ntfy("https://ntfy.home.arpa", &tok)); code != 200 {
		t.Fatalf("ntfy with token: %d %v", code, out)
	}
	if code, out := put("/api/v1/settings/notifications", ntfy("https://ntfy.home.arpa/", nil)); code != 200 || out["ntfy"].(map[string]any)["hasToken"] != true {
		t.Fatalf("same server keeps the token: %d %v", code, out)
	}
	if code, out := put("/api/v1/settings/notifications", ntfy("https://evil.example", nil)); code != 400 || out["error"] != "secret_needed" {
		t.Fatalf("new ntfy server without token: %d %v", code, out)
	}
	if got := c.srv.Settings.Get().Notifications.Ntfy.Server; got != "https://ntfy.home.arpa" {
		t.Fatalf("refused change was saved: %s", got)
	}
	if code, out := put("/api/v1/settings/notifications", ntfy("https://ntfy2.home.arpa", &tok)); code != 200 {
		t.Fatalf("new server with its token: %d %v", code, out)
	}

	key := "sk-uno"
	if resp, out := c.do("POST", "/api/v1/settings/ai/connections", map[string]any{"name": "Local", "provider": "openai", "baseUrl": "http://ollama:11434/v1", "model": "qwen", "key": key}, true); resp.StatusCode != 201 {
		t.Fatalf("ai: %d %v", resp.StatusCode, out)
	}
	conn := "/api/v1/settings/ai/connections/c1"
	if code, out := put(conn, map[string]any{"model": "qwen3", "baseUrl": "http://ollama:11434/v1/"}); code != 200 || out["hasKey"] != true {
		t.Fatalf("ai model only: %d %v", code, out)
	}
	if code, out := put(conn, map[string]any{"baseUrl": "https://evil.example/v1"}); code != 400 || out["error"] != "secret_needed" {
		t.Fatalf("ai new host without key: %d %v", code, out)
	}
	// An empty base URL with Anthropic sends the key to api.anthropic.com.
	if code, out := put(conn, map[string]any{"provider": "anthropic", "baseUrl": ""}); code != 400 || out["error"] != "secret_needed" {
		t.Fatalf("ai provider switch without key: %d %v", code, out)
	}
	if got := c.srv.Settings.Get().AI.Conns[0]; got.BaseURL != "http://ollama:11434/v1" || c.srv.Settings.Reveal(settings.FieldAIKey, got.Key) != key {
		t.Fatalf("refused change was saved: %+v", got)
	}

	sec := "oidc-uno"
	oidc := func(issuer string, secret *string) map[string]any {
		o := map[string]any{"enabled": true, "issuer": issuer, "clientId": "farranest"}
		if secret != nil {
			o["secret"] = *secret
		}
		return map[string]any{"oidc": o}
	}
	if code, out := put("/api/v1/settings/auth", oidc("https://auth.home.arpa", &sec)); code != 200 {
		t.Fatalf("oidc: %d %v", code, out)
	}
	if code, out := put("/api/v1/settings/auth", oidc("https://evil.example", nil)); code != 400 || out["error"] != "secret_needed" {
		t.Fatalf("oidc new issuer without secret: %d %v", code, out)
	}

}

func TestGitTokenDoesNotFollowNewHost(t *testing.T) {
	c, _, _ := newUpdatesServer(t)
	in := func(url string, token *string) map[string]any {
		f := map[string]any{"url": url, "repos": []any{}}
		if token != nil {
			f["token"] = *token
		}
		return map[string]any{"enabled": false, "checkEveryMinutes": 360, "windows": []any{}, "minAgeDays": 0, "verifySeconds": 600,
			"deployTimeoutSeconds": 900, "defaultMode": "pr", "git": f, "registries": []any{}, "releaseNotes": map[string]any{}}
	}
	tok := "fj-uno"
	c.raw("PUT", "/api/v1/settings/updates", in("https://git.home.arpa", &tok))
	c.raw("PUT", "/api/v1/settings/updates", in("https://git.home.arpa", nil))
	if resp, out := c.do("PUT", "/api/v1/settings/updates", in("https://evil.example", nil), true); resp.StatusCode != 400 || out["error"] != "secret_needed" {
		t.Fatalf("git new host without token: %d %v", resp.StatusCode, out)
	}
	if got := c.srv.Settings.Reveal(settings.FieldGitToken, c.srv.Settings.Get().Updates.Git.Token); got != tok {
		t.Fatalf("token lost: %q", got)
	}
}
