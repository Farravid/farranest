package httpapi

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/farravid/farranest/internal/l10n"
)

// A monitor named like a catalog entry keeps its name in Spanish; the
// server's own messages still come out translated.
func TestSpanishLeavesUserNames(t *testing.T) {
	c := newServer(t)
	c.setup()
	const name = "Network" // a catalog entry: «Red»
	if l10n.Translate(l10n.ES, name) == name {
		t.Fatalf("%q is no longer a catalog entry; pick another", name)
	}
	resp, m := c.do("POST", "/api/v1/monitors", map[string]any{"name": name, "type": "push", "interval": 3600}, true)
	if resp.StatusCode != 201 {
		t.Fatalf("create: %d %v", resp.StatusCode, m)
	}
	u, _ := url.Parse(c.base)
	c.hc.Jar.SetCookies(u, []*http.Cookie{{Name: l10n.CookieName, Value: l10n.ES}})

	_, m = c.do("GET", "/api/v1/monitors/"+itoa(int(m["id"].(float64))), nil, false)
	if m["name"] != name {
		t.Errorf("name in Spanish = %v, want %q", m["name"], name)
	}
	_, m = c.do("POST", "/api/v1/monitors", "{", true)
	if want := l10n.Translate(l10n.ES, "The request body is not valid JSON"); m["message"] != want {
		t.Errorf("error message = %v, want %q", m["message"], want)
	}
}
