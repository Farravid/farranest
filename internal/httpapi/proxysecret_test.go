package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/settings"
)

const proxySecret = "0123456789abcdef0123456789abcdef"

func (c *client) saveProxy(proxy map[string]any) (int, map[string]any) {
	c.t.Helper()
	body := map[string]any{"enabled": true, "header": "Remote-User", "trustedIp": "127.0.0.1"}
	for k, v := range proxy {
		body[k] = v
	}
	resp, out := c.do("PUT", "/api/v1/settings/auth", map[string]any{"proxy": body}, true)
	return resp.StatusCode, out
}

// viaProxy says whether a request with the user header, and secret in the
// secret header, is signed in.
func (c *client) viaProxy(secrets ...string) bool {
	c.t.Helper()
	req, _ := http.NewRequest("GET", c.base+"/api/v1/bootstrap", nil)
	req.Header.Set("Remote-User", "guest")
	for _, v := range secrets {
		req.Header.Add(settings.ProxySecretHeader, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return out["authenticated"] == true
}

func TestProxyHeaderNeedsSharedSecret(t *testing.T) {
	c := newServer(t)
	c.setup()
	hasSecret := func(out map[string]any) any {
		return out["auth"].(map[string]any)["proxy"].(map[string]any)["hasSecret"]
	}

	// Without a secret, the IP is enough, as before the setting existed.
	code, out := c.saveProxy(nil)
	if code != 200 || hasSecret(out) != false || !c.viaProxy() {
		t.Fatalf("no secret set: %d, hasSecret %v, signed in %v", code, hasSecret(out), c.viaProxy())
	}

	code, out = c.saveProxy(map[string]any{"secret": proxySecret + "\n"})
	if code != 200 || hasSecret(out) != true {
		t.Fatalf("save secret: %d %v", code, out)
	}
	if !c.viaProxy(proxySecret) {
		t.Fatal("the right secret does not sign in")
	}
	for name, sent := range map[string][]string{
		"none": nil, "empty": {""}, "wrong": {strings.ToUpper(proxySecret)}, "prefix": {proxySecret[:31]},
		"the client's before the proxy's": {"x", proxySecret},
	} {
		if c.viaProxy(sent...) {
			t.Errorf("signed in with secret header: %s", name)
		}
	}

	// Saving the rest of the form keeps it; "" removes it.
	if _, out = c.saveProxy(nil); hasSecret(out) != true || c.viaProxy() {
		t.Fatal("saving without the field dropped the secret")
	}
	if _, out = c.saveProxy(map[string]any{"secret": ""}); hasSecret(out) != false || !c.viaProxy() {
		t.Fatal("an empty secret did not remove it")
	}

	for _, bad := range []string{" ", "\n", "short", strings.Repeat("a", 31), strings.Repeat("a b", 20), strings.Repeat("ж", 32)} {
		if code, out := c.saveProxy(map[string]any{"secret": bad}); code != 400 || out["error"] != "invalid_proxy_secret" {
			t.Errorf("secret %q: %d %v", bad, code, out)
		}
	}
}

// An admin signed in by the header cannot save a secret their proxy does not
// send: the next request would leave them out.
func TestProxySecretKeepsHeaderAdminIn(t *testing.T) {
	c := newServer(t)
	c.setup()
	c.saveProxy(nil)
	if _, err := c.srv.Auth.CreateUser(context.Background(), "guest", "", "admin", nil, false); err != nil {
		t.Fatal(err)
	}
	if !c.viaProxy() {
		t.Fatal("the header does not sign in")
	}
	save := func(sent string) (int, string) {
		body, _ := json.Marshal(map[string]any{"proxy": map[string]any{"enabled": true, "header": "Remote-User", "trustedIp": "127.0.0.1", "secret": proxySecret}})
		req, _ := http.NewRequest("PUT", c.base+"/api/v1/settings/auth", bytes.NewReader(body))
		req.Header.Set("Remote-User", "guest")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Farranest-CSRF", c.srv.Auth.ProxyCSRF("guest"))
		if sent != "" {
			req.Header.Set(settings.ProxySecretHeader, sent)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		code, _ := out["error"].(string)
		return resp.StatusCode, code
	}
	for _, sent := range []string{"", proxySecret + "x"} {
		if code, e := save(sent); code != 400 || e != "proxy_secret_not_sent" {
			t.Fatalf("proxy sends %q: %d %s", sent, code, e)
		}
	}
	if !c.viaProxy() {
		t.Fatal("a refused save still set the secret")
	}
	if code, e := save(proxySecret); code != 200 || !c.viaProxy(proxySecret) {
		t.Fatalf("proxy sends the new secret: %d %s", code, e)
	}
}

// A stored secret that does not open (another key) refuses the header; it
// must not count as no secret, nor match an empty header.
func TestProxySecretUnreadableRefuses(t *testing.T) {
	c := newServer(t)
	c.setup()
	c.saveProxy(map[string]any{"secret": proxySecret})
	c.srv.Settings.Update(context.Background(), func(a *settings.All) error {
		a.Auth.Proxy.Secret = "v2:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		return nil
	})
	if c.viaProxy() || c.viaProxy("") || c.viaProxy(proxySecret) {
		t.Fatal("signed in with a proxy secret that does not open")
	}
}

// The secret is sealed in the database and never comes back: not in the
// settings, the audit log, an error or the server log.
func TestProxySecretNeverLeaves(t *testing.T) {
	c := newServer(t)
	c.setup()
	var log bytes.Buffer
	c.srv.Log = slog.New(slog.NewTextHandler(&log, nil))
	_, saved := c.saveProxy(map[string]any{"secret": proxySecret})
	_, refused := c.saveProxy(map[string]any{"secret": proxySecret + " x"})
	c.saveProxy(nil) // its undo copy holds the secret
	c.viaProxy(proxySecret + "x")
	c.viaProxy(proxySecret + "x") // not logged again within the minute
	if n := strings.Count(log.String(), "trusted header refused"); n != 1 {
		t.Fatalf("%d log lines for a wrong secret, want 1: %s", n, log.String())
	}
	seen := map[string]string{"log": log.String()}
	for name, v := range map[string]any{"PUT": saved, "error": refused} {
		b, _ := json.Marshal(v)
		seen[name] = string(b)
	}
	for _, path := range []string{"/api/v1/settings", "/api/v1/audit"} {
		resp, err := c.hc.Get(c.base + path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("%s: %d", path, resp.StatusCode)
		}
		seen[path] = string(b)
	}
	var stored, undo string
	c.srv.Store.DB.QueryRow(`SELECT value FROM kv WHERE key='settings'`).Scan(&stored)
	c.srv.Store.DB.QueryRow(`SELECT group_concat(undo) FROM audit`).Scan(&undo)
	if !strings.Contains(stored, "trustedIp") || !strings.Contains(undo, "trustedIp") {
		t.Fatal("the stored settings or their undo copies were not read")
	}
	seen["kv"], seen["undo"] = stored, undo
	for where, text := range seen {
		if strings.Contains(text, proxySecret) {
			t.Errorf("the secret shows in %s", where)
		}
	}
	for _, where := range []string{"/api/v1/settings", "/api/v1/audit"} {
		if sealed := c.srv.Settings.Get().Auth.Proxy.Secret; strings.Contains(seen[where], sealed) {
			t.Errorf("the sealed secret shows in %s", where)
		}
	}
}
