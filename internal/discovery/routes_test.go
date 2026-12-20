package discovery

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/farravid/farranest/internal/dockerapi"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/proxy"
	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

func route(host, up string) ProxyRoute {
	return ProxyRoute{Route: proxy.Route{Host: host, Upstream: up}}
}

func TestRoutesOnePerHost(t *testing.T) {
	r := &Runner{}
	r.SetRoutes(proxy.Caddyfile, []ProxyRoute{route("b.home.arpa", "b:1"), route("a.home.arpa", "a:1"), route("a.home.arpa", "a:2")})
	got := r.Routes()
	if len(got) != 2 || got[0].Host != "a.home.arpa" || got[0].Upstream != "a:1" || got[1].Host != "b.home.arpa" {
		t.Fatalf("%+v", got)
	}
}

// Two proxies at once: every route reaches the consumers, one per host, and
// each says which proxy it came from.
func TestRoutesMergeAllProxies(t *testing.T) {
	r := &Runner{}
	r.SetRoutes(proxy.Caddyfile, []ProxyRoute{route("wiki.home.arpa", "bookstack:80"), route("git.home.arpa", "forgejo:3000")})
	r.SetRoutes(proxy.TraefikAPI, []ProxyRoute{route("git.home.arpa", "http://192.0.2.5:3000"), route("photos.home.arpa", "immich:2283")})
	got := r.Routes()
	var hosts []string
	for _, rt := range got {
		hosts = append(hosts, rt.Host+"@"+string(rt.Kind))
	}
	want := []string{"git.home.arpa@caddyfile", "photos.home.arpa@traefik-api", "wiki.home.arpa@caddyfile"}
	if len(hosts) != len(want) {
		t.Fatalf("got %v, want %v", hosts, want)
	}
	for i := range want {
		if hosts[i] != want[i] {
			t.Fatalf("got %v, want %v", hosts, want)
		}
	}
}

func newRunner(t *testing.T) *Runner {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var key [32]byte
	box, _ := secrets.New(secrets.Keys{Seal: key})
	set, err := settings.Load(ctx, st, box, "tcp://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	return &Runner{DB: st.DB, Hub: events.NewHub(), Settings: set, Out: outbound.New(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// A proxy that stops answering keeps its last routes: a failed read is not
// «every route is gone».
func TestScanKeepsRoutesOnError(t *testing.T) {
	r := newRunner(t)
	ctx := context.Background()
	file, readErr := []byte("wiki.home.arpa {\n\tforward_auth authelia:9091\n\treverse_proxy bookstack:80\n}\n"), error(nil)
	r.ProxyDeps.ReadFile = func(string) ([]byte, error) { return file, readErr }
	r.Settings.Update(ctx, func(a *settings.All) error {
		a.Discovery.Docker.Enabled = false
		a.Discovery.Proxies = []settings.ProxyConf{{Kind: string(proxy.Caddyfile), Enabled: true, Endpoint: "/etc/Caddyfile"}}
		return nil
	})
	r.Scan(ctx)
	got := r.Routes()
	if len(got) != 1 || got[0].Host != "wiki.home.arpa" || !got[0].Protected || got[0].Kind != proxy.Caddyfile {
		t.Fatalf("first scan: %+v", got)
	}
	var n int
	r.DB.QueryRow(`SELECT count(*) FROM discovered WHERE source='proxy' AND source_ref='wiki.home.arpa'`).Scan(&n)
	if n != 1 {
		t.Fatal("the route is a candidate with source proxy")
	}

	readErr = errors.New("permission denied")
	r.Scan(ctx)
	if got := r.Routes(); len(got) != 1 || got[0].Host != "wiki.home.arpa" {
		t.Fatalf("after a failed read: %+v", got)
	}
	for _, st := range r.Status() {
		if st.Kind == string(proxy.Caddyfile) && st.Status != "error" {
			t.Fatalf("the failure shows on its card: %+v", st)
		}
	}
}

// A proxy a person switches off drops its routes at the next scan, so the
// map and the cards stop pointing at what it served.
func TestScanDropsRoutesOfDisabledProxy(t *testing.T) {
	r := newRunner(t)
	ctx := context.Background()
	r.ProxyDeps.ReadFile = func(string) ([]byte, error) {
		return []byte("wiki.home.arpa {\n\treverse_proxy bookstack:80\n}\n"), nil
	}
	set := func(on bool) {
		r.Settings.Update(ctx, func(a *settings.All) error {
			a.Discovery.Docker.Enabled = false
			a.Discovery.Proxies = []settings.ProxyConf{{Kind: string(proxy.Caddyfile), Enabled: on, Endpoint: "/nonexistent/Caddyfile"}}
			return nil
		})
	}
	set(true)
	r.Scan(ctx)
	if got := r.Routes(); len(got) != 1 {
		t.Fatalf("enabled: %+v", got)
	}
	set(false)
	r.Scan(ctx)
	if got := r.Routes(); len(got) != 0 {
		t.Fatalf("disabled: %+v", got)
	}
}

// Every proxy kind has a card, besides Docker and systemd.
func TestStatusListsEveryProxyKind(t *testing.T) {
	r := newRunner(t)
	kinds := map[string]bool{}
	for _, st := range r.Status() {
		kinds[st.Kind] = true
	}
	for _, k := range proxy.Kinds {
		if !kinds[string(k)] {
			t.Fatalf("no card for %s: %v", k, kinds)
		}
	}
	if !kinds["docker"] || !kinds["systemd"] {
		t.Fatalf("%v", kinds)
	}
}

// The label adapters switch on by themselves when a container carries their
// labels, unless a person switched the provider off.
func TestAutoEnableLabelAdapters(t *testing.T) {
	r := newRunner(t)
	labels := map[string]string{}
	r.ProxyDeps.Containers = func(context.Context) ([]dockerapi.Container, error) {
		return []dockerapi.Container{{Names: []string{"/app"}, State: "running", Labels: labels}}, nil
	}
	on := func(k proxy.Kind) bool {
		for _, st := range r.Status() {
			if st.Kind == string(k) {
				return st.Enabled
			}
		}
		t.Fatalf("no card for %s", k)
		return false
	}
	if on(proxy.CaddyLabels) || on(proxy.TraefikLabels) {
		t.Fatal("no labels: both stay off")
	}
	labels["caddy_0"] = "app.example.com"
	labels["traefik.http.routers.app.rule"] = "Host(`app.example.com`)"
	if !on(proxy.CaddyLabels) || !on(proxy.TraefikLabels) {
		t.Fatal("labels seen: both switch on")
	}
	for _, k := range []proxy.Kind{proxy.CaddyLabels, proxy.TraefikLabels} {
		if _, err := r.DB.Exec(`INSERT INTO ignored(resource,ref,at) VALUES('provider',?,0)`, string(k)); err != nil {
			t.Fatal(err)
		}
	}
	if on(proxy.CaddyLabels) || on(proxy.TraefikLabels) {
		t.Fatal("ignored providers stay off")
	}
}
