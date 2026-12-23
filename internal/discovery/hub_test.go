package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/dockerapi"
	"github.com/farravid/farranest/internal/proxy"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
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
		if d.Hub().Ref != "nest" || d.Hub().Name != "nest" {
			t.Errorf("%s: hub %+v", name, d.Hub())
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
		{Route: proxy.Route{Host: "[fd00::5]", Protected: true}},
		{Route: proxy.Route{Host: "[fd00::5]:8443", Protected: true}},
		{Route: proxy.Route{Protected: true}},
	})
	login := r.Logins()
	for link, want := range map[string]*Login{
		"https://wiki.home.arpa":         {Provider: "Authelia", By: LoginProxy},
		"https://WIKI.home.arpa:443/a?b": {Provider: "Authelia", By: LoginProxy},
		"http://wiki.home.arpa":          {Provider: "Authelia", By: LoginProxy},
		"https://nas.home.arpa:8443/":    {By: LoginProxy},
		"https://[fd00::5]/":             {By: LoginProxy},
		"https://[fd00::5]:8443":         {By: LoginProxy},
		"https://[FD00::5]:3000":         nil,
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
	r.Docker = dockerapi.New("tcp://127.0.0.1:1")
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
		a.Discovery.Docker.Enabled = true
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
	again := &Runner{DB: r.DB, Hub: r.Hub, Settings: r.Settings, Out: r.Out, Docker: r.Docker, Log: r.Log, ProxyDeps: r.ProxyDeps}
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

// The demo reads no proxy, so its logins do not expire.
func TestDemoLoginsStay(t *testing.T) {
	r := newRunner(t)
	r.Demo = true
	r.SetRoutes(proxy.Caddyfile, []ProxyRoute{{Route: proxy.Route{Host: "app.example.com", Protected: true}}})
	r.readAt[proxy.Caddyfile] = time.Now().Add(-48 * time.Hour)
	if r.Logins()("https://app.example.com") == nil {
		t.Error("the demo lost its login")
	}
}

// Two proxies serve the host: the one read lately says where it goes, and the
// other keeps what only it serves.
func TestOldRoutesDoNotHideNewOnes(t *testing.T) {
	r := newRunner(t)
	route := func(host, up string, login bool) ProxyRoute {
		return ProxyRoute{Route: proxy.Route{Host: host, Upstream: up, Protected: login}}
	}
	r.SetRoutes(proxy.TraefikAPI, []ProxyRoute{route("app.example.com", "old:80", false), route("wiki.example.com", "wiki:80", true)})
	r.SetRoutes(proxy.TraefikLabels, []ProxyRoute{route("app.example.com", "new:80", true)})
	if got := r.Routes(); len(got) != 2 || got[0].Upstream != "old:80" {
		t.Fatalf("both read: %+v", got)
	}
	r.readAt[proxy.TraefikAPI] = time.Now().Add(-25 * time.Hour)
	if got := r.Routes(); len(got) != 2 || got[0].Upstream != "new:80" || got[1].Upstream != "wiki:80" {
		t.Fatalf("one old: %+v", got)
	}
	login := r.Logins()
	if login("https://app.example.com") == nil || login("https://wiki.example.com") != nil {
		t.Error("the logins are those of the proxy read lately")
	}
}

// The login of a proxy that cannot be read goes away after a day; its routes
// stay, because the pilot archives the card of a route that is gone.
func TestLoginExpires(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		kind   proxy.Kind
		docker bool
		age    time.Duration
		want   bool
	}{
		"file, a while ago":      {proxy.Caddyfile, true, 23 * time.Hour, true},
		"file, days ago":         {proxy.Caddyfile, true, 25 * time.Hour, false},
		"file, Docker off":       {proxy.Caddyfile, false, time.Hour, true},
		"labels, a while ago":    {proxy.CaddyLabels, true, 23 * time.Hour, true},
		"labels, days ago":       {proxy.CaddyLabels, true, 25 * time.Hour, false},
		"labels, Docker off":     {proxy.CaddyLabels, false, time.Minute, true},
		"other labels, days ago": {proxy.TraefikLabels, true, 25 * time.Hour, false},
	} {
		for _, on := range []bool{true, false} { // switched on by a person, or by itself
			r := newRunner(t)
			r.Docker = dockerapi.New("tcp://127.0.0.1:1")
			r.ProxyDeps.Containers = func(context.Context) ([]dockerapi.Container, error) { return nil, errors.New("connection refused") }
			endpoint := filepath.Join(strings.Repeat("x", 300), "Caddyfile") // os.Stat fails, and not because it is missing
			r.Settings.Update(ctx, func(a *settings.All) error {
				a.Discovery.Docker.Enabled = c.docker
				a.Discovery.Proxies = []settings.ProxyConf{{Kind: string(c.kind), Enabled: on, Endpoint: endpoint}}
				return nil
			})
			last := map[string]any{
				"routes": map[string]any{string(c.kind): []ProxyRoute{{Route: proxy.Route{Host: "app.example.com", Protected: true}}}},
				"readAt": map[string]any{string(c.kind): time.Now().Add(-c.age)},
			}
			if err := (&store.Store{DB: r.DB}).PutJSON(ctx, lastReadKey, last); err != nil {
				t.Fatal(err)
			}
			if err := r.Restore(ctx); err != nil {
				t.Fatal(err)
			}
			r.Scan(ctx)
			if got := r.Logins()("https://app.example.com") != nil; got != c.want {
				t.Errorf("%s (on: %v): login %v, want %v", name, on, got, c.want)
			}
			if len(r.Routes()) != 1 {
				t.Errorf("%s (on: %v): a proxy that cannot be read lost its routes", name, on)
			}
		}
	}
}

// Settings asks Docker for a proxy's labels; Overview does not wait for it.
func TestStatusDoesNotHoldLogins(t *testing.T) {
	r := newRunner(t)
	asked, answer := make(chan struct{}, 9), make(chan struct{})
	r.ProxyDeps.Containers = func(context.Context) ([]dockerapi.Container, error) {
		asked <- struct{}{}
		<-answer
		return nil, nil
	}
	finished := make(chan struct{})
	go func() { r.Status(); close(finished) }()
	<-asked
	got := make(chan struct{})
	go func() { r.Logins(); close(got) }()
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Error("Logins waits for Docker")
	}
	close(answer)
	<-finished
}

func TestFindHub(t *testing.T) {
	const image = "ghcr.io/farravid/farranest:1.0.0"
	const id1, id2, id3 = "aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb", "cccccccccccccccc"
	ctr := func(id, image, network string, self bool) map[string]any {
		c := map[string]any{"Id": id, "Names": []string{"/" + id[:1]}, "Image": image, "Labels": map[string]string{"farranest.name": id[:1]}, "HostConfig": map[string]string{"NetworkMode": network}}
		if self {
			c["Labels"] = map[string]string{"farranest.self": "true", "farranest.name": id[:1]}
		}
		return c
	}
	for name, c := range map[string]struct {
		hostname string
		list     []map[string]any
		want     string
	}{
		"in a sidecar's network":              {id1[:12], []map[string]any{ctr(id1, "tailscale/tailscale", "bridge", false), ctr(id2, image, "container:"+id1, true)}, "b"},
		"in a sidecar's network, unlabelled":  {id2[:12], []map[string]any{ctr(id1, image, "container:"+id2, false), ctr(id2, "tailscale/tailscale", "bridge", false)}, "a"},
		"own build in a sidecar's network":    {id1[:12], []map[string]any{ctr(id1, "tailscale/tailscale", "bridge", false), ctr(id2, "nest", "container:"+id1, true)}, "b"},
		"two, the first is this one":          {id1[:12], []map[string]any{ctr(id1, image, "bridge", true), ctr(id2, image, "bridge", true)}, "a"},
		"two, the last is this one":           {id2[:12], []map[string]any{ctr(id1, image, "bridge", true), ctr(id2, image, "bridge", true)}, "b"},
		"two, and a host name of its own":     {"nest", []map[string]any{ctr(id1, image, "bridge", true), ctr(id2, image, "bridge", true)}, ""},
		"another's sidecar is not this one's": {id3[:12], []map[string]any{ctr(id1, image, "bridge", true), ctr(id3, "nest", "bridge", false)}, "c"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(c.list) }))
		d := Docker{Hostname: c.hostname, Client: dockerapi.New("tcp://" + srv.Listener.Addr().String())}
		got, err := d.Discover(context.Background())
		srv.Close()
		if err != nil || d.Hub().Ref != c.want {
			t.Errorf("%s: hub %+v, want %q (%v)", name, d.Hub(), c.want, err)
		}
		n := 0
		for _, x := range got {
			if x.NoCheck != "" && strings.Contains(x.NoCheck, "itself") {
				n++
			}
		}
		if want := len(c.want); n != want {
			t.Errorf("%s: %d candidates are Farranest, want %d", name, n, want)
		}
	}
}
