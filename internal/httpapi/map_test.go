package httpapi

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/archify"
	"github.com/farravid/farranest/internal/diagrams"
	"github.com/farravid/farranest/internal/homelab"
)

type offRenderer struct{}

func (offRenderer) Health(context.Context) (archify.Health, error) {
	return archify.Health{}, archify.ErrUnavailable
}
func (offRenderer) Finalize(context.Context, archify.FinalizeRequest) (archify.FinalizeResult, error) {
	return archify.FinalizeResult{}, archify.ErrUnavailable
}
func (offRenderer) Reference(context.Context, string) (archify.Reference, error) {
	return archify.Reference{}, archify.ErrUnavailable
}

func TestMapPagesNeedTokenAndSandbox(t *testing.T) {
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		ds := diagrams.Store{S: s.Store}
		s.Map = &diagrams.Service{Store: ds, Renderer: offRenderer{}, Graph: func() *homelab.Graph { return &homelab.Graph{} }, Lang: func() string { return "en" }}
		page := `<!doctype html><meta name="generator" content="archify 3.4.0"><script>document.title="x"</script>`
		if err := ds.Save(ctx, []diagrams.Diagram{{Name: "overview", Type: "architecture", Title: "Homelab overview", IR: "{}", HTML: page, GeneratedAt: time.Now(), By: "rules"},
			{Name: "machine-a", Type: "architecture", Title: "a", IR: "{}", HTML: page, Story: "{}", Stage: "<html><body>stage</body></html>", GeneratedAt: time.Now(), By: "rules", Position: 1}}, nil); err != nil {
			t.Fatal(err)
		}
	})
	c.setup()

	resp, out := c.do("GET", "/api/v1/map", nil, false)
	if resp.StatusCode != 200 || len(out["diagrams"].([]any)) != 2 || out["renderer"].(map[string]any)["available"] != false {
		t.Fatalf("map: %d %v", resp.StatusCode, out)
	}
	// The summary needs no archify: an empty graph gives an empty list, not null.
	if resp, out := c.do("GET", "/api/v1/map/summary", nil, false); resp.StatusCode != 200 || out["machines"] == nil || len(out["machines"].([]any)) != 0 {
		t.Fatalf("summary: %d %v", resp.StatusCode, out)
	}
	if resp, out := c.do("POST", "/api/v1/map/regenerate", map[string]string{"scope": "all"}, true); resp.StatusCode != 409 || out["error"] != "no_renderer" {
		t.Fatalf("regenerate without archify: %d %v", resp.StatusCode, out)
	}
	if resp, _ := c.do("POST", "/api/v1/map/regenerate", map[string]string{"scope": "some"}, true); resp.StatusCode != 400 {
		t.Fatalf("bad scope: %d", resp.StatusCode)
	}
	resp, out = c.do("POST", "/api/v1/map/token", nil, true)
	tok, _ := out["token"].(string)
	if resp.StatusCode != 200 || tok == "" {
		t.Fatalf("token: %d %v", resp.StatusCode, out)
	}

	get := func(path string) (*http.Response, string) {
		// A fresh client: the sandboxed frame sends no cookie.
		resp, err := http.Get(c.base + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	for _, bad := range []string{"nope", tok + "x", strings.Replace(tok, ".", "x.", 1)} {
		if resp, _ := get("/api/v1/map/t/" + bad + "/overview.html"); resp.StatusCode != 401 {
			t.Fatalf("bad token %q: %d", bad, resp.StatusCode)
		}
	}
	resp, body := get("/api/v1/map/t/" + tok + "/overview.html")
	if resp.StatusCode != 200 || !strings.Contains(body, "archify 3.4.0") || !strings.HasSuffix(body, pageFixes) {
		t.Fatalf("page: %d %q", resp.StatusCode, body)
	}
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.HasPrefix(csp, "sandbox allow-scripts allow-downloads;") || strings.Contains(csp, "allow-same-origin") ||
		!strings.Contains(csp, "connect-src 'none'") || !strings.Contains(csp, "default-src 'none'") {
		t.Fatalf("csp %q", csp)
	}
	if resp.Header.Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Fatalf("frame options %q", resp.Header.Get("X-Frame-Options"))
	}
	// The story player follows the panel's theme through a script before </body>.
	if resp, body := get("/api/v1/map/t/" + tok + "/machine-a-story.html"); resp.StatusCode != 200 || !strings.HasSuffix(body, pageFixes+stageThemeScript+"</body></html>") {
		t.Fatalf("story: %d %q", resp.StatusCode, body)
	}
	for _, missing := range []string{"overview-story.html", "other.html", "..%2fx.html", "overview.json"} {
		if resp, _ := get("/api/v1/map/t/" + tok + "/" + missing); resp.StatusCode != 404 {
			t.Fatalf("%s: %d", missing, resp.StatusCode)
		}
	}
	// Signing out ends the token.
	c.do("POST", "/api/v1/auth/logout", nil, true)
	if resp, _ := get("/api/v1/map/t/" + tok + "/overview.html"); resp.StatusCode != 401 {
		t.Fatalf("after logout: %d", resp.StatusCode)
	}
}
