package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/farravid/farranest/internal/dockerapi"
	"github.com/farravid/farranest/internal/proxy"
	"github.com/farravid/farranest/internal/settings"
)

// discoverHub lists the hub, with labels, next to its socket proxy.
func discoverHub(t *testing.T, d *Docker, image string, labels map[string]string) []Candidate {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]map[string]any{
			{"Id": "0123456789abcdef", "Names": []string{"/nest"}, "Image": image, "Labels": labels, "Ports": []map[string]any{{"PublicPort": 8080, "PrivatePort": 8080, "Type": "tcp"}}},
			{"Id": "fedcba9876543210", "Names": []string{"/socket-proxy"}, "Image": "tecnativa/docker-socket-proxy", "Labels": map[string]string{"farranest.self": "true", "farranest.name": "Proxy"}, "Ports": []map[string]any{{"PublicPort": 2375, "Type": "tcp"}}},
		})
	}))
	defer srv.Close()
	d.Client = dockerapi.New("tcp://" + srv.Listener.Addr().String())
	got, err := d.Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestDockerFindsHubWithoutItsHelpers(t *testing.T) {
	self := func(more ...string) map[string]string {
		l := map[string]string{"farranest.self": "true"}
		for i := 0; i < len(more); i += 2 {
			l[more[i]] = more[i+1]
		}
		return l
	}
	const image = "ghcr.io/farravid/farranest:1.0.0"
	for name, x := range map[string]struct {
		d      Docker
		image  string
		labels map[string]string
		url    string // "" = no candidate
	}{
		"published port":          {Docker{}, image, self(), "http://atlas.lan:8080"},
		"public URL":              {Docker{PublicURL: "https://nest.example.com"}, image, self(), "https://nest.example.com"},
		"label before public URL": {Docker{PublicURL: "https://nest.example.com"}, image, self("farranest.url", "https://label.example.com"), "https://label.example.com"},
		"own build, by host name": {Docker{Hostname: "0123456789ab"}, "my-build", map[string]string{}, "http://atlas.lan:8080"},
		"hidden by its label":     {Docker{}, image, self("farranest.enable", "false"), ""},
	} {
		d := x.d
		d.HostName = func() string { return "atlas.lan" }
		got := discoverHub(t, &d, x.image, x.labels)
		if d.Hub() != "nest" {
			t.Errorf("%s: hub %q", name, d.Hub())
		}
		if x.url == "" {
			if len(got) != 0 {
				t.Errorf("%s: %+v", name, got)
			}
			continue
		}
		if len(got) != 1 || got[0].Name != "Farranest" || got[0].Icon != "farranest" || got[0].URL != x.url || got[0].CheckURL != "" || got[0].NoCheck == "" {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestLogins(t *testing.T) {
	r := &Runner{}
	r.SetRoutes(proxy.Caddyfile, []ProxyRoute{
		{Route: proxy.Route{Host: "Wiki.home.arpa", Protected: true, Login: "Authelia"}},
		{Route: proxy.Route{Host: "nas.home.arpa:8443", Protected: true}},
		{Route: proxy.Route{Host: "open.home.arpa"}},
	})
	login := r.Logins()
	for link, want := range map[string]*Login{
		"https://wiki.home.arpa":         {Provider: "Authelia"},
		"https://WIKI.home.arpa:443/a?b": {Provider: "Authelia"},
		"http://wiki.home.arpa":          {Provider: "Authelia"},
		"https://nas.home.arpa:8443/":    {},
		"https://wiki.home.arpa:3000":    nil,
		"https://nas.home.arpa":          nil,
		"https://open.home.arpa":         nil,
		"http://192.0.2.10:8080":         nil,
		"":                               nil,
		"://":                            nil,
	} {
		got := login(link)
		if (got == nil) != (want == nil) || got != nil && *got != *want {
			t.Errorf("%q: %+v, want %+v", link, got, want)
		}
	}
}

// A read that fails keeps the login, over a restart too; a read that works
// without the login takes it off.
func TestLoginSurvivesFailedReads(t *testing.T) {
	r := newRunner(t)
	ctx := context.Background()
	labels := map[string]string{"caddy": "app.example.com", "caddy.forward_auth": "authelia:9091", "caddy.reverse_proxy": "{{upstreams 80}}"}
	var down error
	r.ProxyDeps.Containers = func(context.Context) ([]dockerapi.Container, error) {
		if down != nil {
			return nil, down
		}
		return []dockerapi.Container{{ID: "0123456789abcdef", Names: []string{"/app"}, State: "running", Labels: labels}}, nil
	}
	r.Settings.Update(ctx, func(a *settings.All) error {
		a.Discovery.Docker.Enabled = false
		return nil
	})
	provider := func(r *Runner) string {
		if l := r.Logins()("https://app.example.com"); l != nil {
			return l.Provider
		}
		return "none"
	}
	r.Scan(ctx)
	if got := provider(r); got != "Authelia" {
		t.Fatalf("first scan: %q", got)
	}
	down = errors.New("connection refused")
	r.Scan(ctx)
	if got := provider(r); got != "Authelia" {
		t.Fatalf("Docker down: %q", got)
	}
	again := &Runner{DB: r.DB, Hub: r.Hub, Settings: r.Settings, Out: r.Out, Log: r.Log, ProxyDeps: r.ProxyDeps}
	if err := again.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	again.Scan(ctx)
	if got := provider(again); got != "Authelia" {
		t.Fatalf("restarted with Docker down: %q", got)
	}
	down = nil
	delete(labels, "caddy.forward_auth")
	again.Scan(ctx)
	if got := provider(again); got != "none" {
		t.Fatalf("login taken off: %q", got)
	}
}
