package httpapi

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/settings"
)

// oidcIdP is a provider that signs in whoever claims says.
type oidcIdP struct {
	*httptest.Server
	claims map[string]any
}

func newOIDCIdP(t *testing.T) *oidcIdP {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	p := &oidcIdP{}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"issuer": p.URL, "authorization_endpoint": p.URL + "/auth", "token_endpoint": p.URL + "/token",
			"jwks_uri": p.URL + "/jwks", "id_token_signing_alg_values_supported": []string{"EdDSA"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"kty": "OKP", "crv": "Ed25519", "alg": "EdDSA", "use": "sig", "x": b64(pub)}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		body, _ := json.Marshal(p.claims)
		signing := b64([]byte(`{"alg":"EdDSA","typ":"JWT"}`)) + "." + b64(body)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"access_token": "a", "token_type": "Bearer", "id_token": signing + "." + b64(ed25519.Sign(priv, []byte(signing)))})
	})
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	return p
}

// signIn runs the whole flow as sub and returns where the browser ends.
func (p *oidcIdP) signIn(c *client, sub, name string) string {
	c.t.Helper()
	var state *http.Cookie
	get := func(path string) *url.URL {
		req, _ := http.NewRequest("GET", c.base+path, nil)
		if state != nil {
			req.AddCookie(state)
		}
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			c.t.Fatal(err)
		}
		resp.Body.Close()
		for _, ck := range resp.Cookies() {
			state = ck
		}
		loc, err := resp.Location()
		if err != nil {
			c.t.Fatalf("%s: %d, no redirect", path, resp.StatusCode)
		}
		return loc
	}
	q := get("/api/v1/auth/oidc/start").Query()
	p.claims = map[string]any{
		"iss": p.URL, "aud": "farranest", "sub": sub, "preferred_username": name, "nonce": q.Get("nonce"),
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
	}
	return get("/api/v1/auth/oidc/callback?code=c&state=" + url.QueryEscape(q.Get("state"))).Fragment
}

func (c *client) saveOIDC(issuer string, extra map[string]any) any {
	c.t.Helper()
	body := map[string]any{"enabled": true, "issuer": issuer, "clientId": "farranest"}
	for k, v := range extra {
		body[k] = v
	}
	resp, out := c.do("PUT", "/api/v1/settings/auth", map[string]any{"oidc": body}, true)
	if resp.StatusCode != 200 {
		c.t.Fatalf("save OIDC: %d %v", resp.StatusCode, out)
	}
	return out["auth"].(map[string]any)["oidc"].(map[string]any)["createAccounts"]
}

func (c *client) role(name string) string {
	c.t.Helper()
	var role string
	c.srv.Store.DB.QueryRow(`SELECT role FROM users WHERE username=?`, name).Scan(&role)
	return role
}

func TestOIDCAccountCreationSetting(t *testing.T) {
	c := newServer(t)
	c.setup()
	var log bytes.Buffer
	c.srv.Log = slog.New(slog.NewTextHandler(&log, nil))
	if _, err := c.srv.Settings.Update(t.Context(), func(a *settings.All) error {
		a.General.PublicURL = "https://farranest.example.com"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	idp := newOIDCIdP(t)
	const home, refused = "/", "/login?error=oidc_no_account"

	// New install: an unknown identity is refused and leaves no account.
	if got := c.saveOIDC(idp.URL, nil); got != false {
		t.Fatalf("createAccounts = %v on a new install", got)
	}
	if to := idp.signIn(c, "1", "leo"); to != refused || c.role("leo") != "" {
		t.Fatalf("unknown identity: ended at %s with role %q", to, c.role("leo"))
	}
	if !strings.Contains(log.String(), "leo") {
		t.Fatalf("the log does not name the refused user: %s", log.String())
	}

	// What the message says to do works.
	if resp, out := c.do("POST", "/api/v1/users", map[string]any{"username": "leo", "password": "", "role": "admin"}, true); resp.StatusCode >= 300 {
		t.Fatalf("add account: %d %v", resp.StatusCode, out)
	}
	if to := idp.signIn(c, "1", "leo"); to != home || c.role("leo") != "admin" {
		t.Fatalf("prepared account: ended at %s with role %q", to, c.role("leo"))
	}

	// Turned on, it creates a viewer.
	if got := c.saveOIDC(idp.URL, map[string]any{"createAccounts": true}); got != true {
		t.Fatalf("createAccounts = %v after turning it on", got)
	}
	if got := c.saveOIDC(idp.URL, nil); got != true {
		t.Fatal("saving without the field changed it")
	}
	if to := idp.signIn(c, "2", "ana"); to != home || c.role("ana") != "viewer" {
		t.Fatalf("new identity: ended at %s with role %q", to, c.role("ana"))
	}

	// Turned off again, linked accounts sign in, renamed at the provider or not.
	c.saveOIDC(idp.URL, map[string]any{"createAccounts": false})
	if to := idp.signIn(c, "2", "ana.new"); to != home || c.role("ana.new") != "" {
		t.Fatalf("linked account: ended at %s", to)
	}
	if to := idp.signIn(c, "3", "ana"); to != "/login?error=oidc" {
		t.Fatalf("another identity with a linked name: ended at %s", to)
	}
	if to := idp.signIn(c, "4", "eva"); to != refused || c.role("eva") != "" {
		t.Fatalf("unknown identity after turning it off: ended at %s", to)
	}
}
