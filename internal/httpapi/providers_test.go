package httpapi

import (
	"github.com/farravid/farranest/internal/settings"
	"testing"

	"github.com/farravid/farranest/internal/proxy"
)

// A proxy's settings: one entry per kind, the password sealed, and an
// unknown kind refused.
func TestProvidersPutProxy(t *testing.T) {
	c := newServer(t)
	c.setup()
	pw := "np-" + "pass"
	body := map[string]any{"enabled": true, "endpoint": "http://npm:81", "user": "admin@example.com"}
	body["secret"] = pw
	if resp, _ := c.do("PUT", "/api/v1/discovery/providers/npm", body, true); resp.StatusCode != 200 {
		t.Fatalf("put: %d", resp.StatusCode)
	}
	if resp, _ := c.do("PUT", "/api/v1/discovery/providers/npm", map[string]any{"enabled": false}, true); resp.StatusCode != 200 {
		t.Fatalf("second put: %d", resp.StatusCode)
	}
	d := c.srv.Settings.Get().Discovery
	if len(d.Proxies) != 1 {
		t.Fatalf("one entry per kind: %+v", d.Proxies)
	}
	got := d.Proxy(string(proxy.NPM))
	if got.Enabled || got.Endpoint != "http://npm:81" || got.User != "admin@example.com" || got.Secret == pw || c.srv.Settings.Reveal(settings.FieldProxySecret, got.Secret) != pw {
		t.Fatalf("kept and sealed: %+v", got)
	}
	if resp, _ := c.do("PUT", "/api/v1/discovery/providers/npm", map[string]any{"enabled": true, "endpoint": "http://other:81"}, true); resp.StatusCode != 400 {
		t.Fatalf("the saved password does not go to another server: %d", resp.StatusCode)
	}
	if resp, _ := c.do("PUT", "/api/v1/discovery/providers/haproxy", map[string]any{"enabled": true}, true); resp.StatusCode != 400 {
		t.Fatalf("unknown kind: %d", resp.StatusCode)
	}
}
