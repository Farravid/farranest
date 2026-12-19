package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/farravid/farranest/internal/newversion"
)

func TestVersionCheckSettingAndStatus(t *testing.T) {
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"tag_name":"v9.0.0","html_url":"https://example.test/notes"}`))
	}))
	t.Cleanup(gh.Close)
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		s.Version = "0.1.0-dev"
		s.NewVersion = &newversion.Checker{
			Current: s.Version, URL: gh.URL, Client: gh.Client(),
			Enabled:   func() bool { return s.Settings.Get().VersionCheck },
			Airgapped: func() bool { return s.Settings.Get().Airgap },
		}
	})
	c.setup()

	if _, out := c.do("GET", "/api/v1/settings", nil, false); out["versionCheck"] != false {
		t.Fatalf("off by default: %v", out["versionCheck"])
	}
	if _, out := c.do("GET", "/api/v1/system/new-version", nil, false); out["enabled"] != false || out["newer"] == true {
		t.Fatalf("off: %v", out)
	}

	if resp, out := c.do("PUT", "/api/v1/settings/versioncheck", map[string]any{"enabled": true}, true); resp.StatusCode != 200 || out["versionCheck"] != true {
		t.Fatalf("turn on: %d %v", resp.StatusCode, out)
	}
	if err := c.srv.NewVersion.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, out := c.do("GET", "/api/v1/system/new-version", nil, false); out["newer"] != true || out["latest"] != "9.0.0" || out["url"] != "https://example.test/notes" {
		t.Fatalf("on: %v", out)
	}

	if _, out := c.do("PUT", "/api/v1/settings/airgap", map[string]any{"enabled": true}, true); out["airgap"] != true {
		t.Fatalf("airgap: %v", out)
	}
	if _, out := c.do("GET", "/api/v1/system/new-version", nil, false); out["newer"] == true {
		t.Fatalf("airgap must hide it: %v", out)
	}
}
