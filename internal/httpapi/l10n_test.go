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

// A service in one of Farranest's own groups reads it in Spanish, and keeps
// the stored name in groupKey so the web groups it with its compose project.
func TestSpanishServiceGroup(t *testing.T) {
	c := newServer(t)
	c.setup()
	if resp, m := c.do("POST", "/api/v1/services", map[string]any{"name": "Jellyfin", "url": "http://jellyfin.home.arpa", "group": "Media"}, true); resp.StatusCode != 201 {
		t.Fatalf("create: %d %v", resp.StatusCode, m)
	}
	u, _ := url.Parse(c.base)
	c.hc.Jar.SetCookies(u, []*http.Cookie{{Name: l10n.CookieName, Value: l10n.ES}})
	_, svcs := c.doList("GET", "/api/v1/services")
	want := l10n.Translate(l10n.ES, "Media")
	if want == "Media" {
		t.Fatal("Media is no longer a catalog entry")
	}
	if len(svcs) != 1 || svcs[0]["group"] != want || svcs[0]["groupKey"] != "Media" {
		t.Fatalf("services = %v, want group %q and groupKey Media", svcs, want)
	}
}
