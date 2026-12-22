package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/dockerapi"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/proxy"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/updates"
)

// hubServer is a new install that runs nothing but Farranest and its socket
// proxy. pass is one discovery pass.
func hubServer(t *testing.T, mod ...func(hub map[string]any)) (c *client, pass func()) {
	t.Helper()
	dsrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctr := func(id, service, image string, port int) map[string]any {
			return map[string]any{"Id": id, "Names": []string{"/farranest-" + service + "-1"}, "Image": image,
				"Labels": map[string]string{"com.docker.compose.project": "farranest", "com.docker.compose.service": service, "farranest.self": "true"},
				"Ports":  []map[string]any{{"IP": "0.0.0.0", "PrivatePort": port, "PublicPort": port, "Type": "tcp"}}}
		}
		hub := ctr("aaaaaaaaaaaaaaaa", "hub", "ghcr.io/farravid/farranest:1.0.0", 8080)
		for _, m := range mod {
			m(hub)
		}
		json.NewEncoder(w).Encode([]map[string]any{
			hub,
			ctr("bbbbbbbbbbbbbbbb", "socket-proxy", "tecnativa/docker-socket-proxy", 2375),
		})
	}))
	t.Cleanup(dsrv.Close)
	c = newServerWith(t, func(ctx context.Context, s *Server) {
		s.Review = review.New(s.Store.DB, s.Hub)
		s.Discovery.Docker = dockerapi.New("tcp://" + dsrv.Listener.Addr().String())
		f := &fleet.Fleet{DB: s.Store.DB, Hub: s.Hub, Audit: s.Audit, Review: s.Review, Engine: s.Engine, Box: mustBox(), Log: s.Log, Host: &hubHost{}}
		if err := f.Start(ctx); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 100 && len(f.Containers(0)) == 0; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		s.Fleet = f
		s.Settings.Update(ctx, func(a *settings.All) error {
			a.Discovery.Docker.Enabled = true
			return nil
		})
	})
	c.setup()
	ctx := context.Background()
	return c, func() {
		c.srv.Discovery.Scan(ctx)
		c.srv.LinkProxyRoutes(ctx)
		c.srv.AutoIncorporate(ctx)
	}
}

func setPublicURL(c *client, u string) {
	c.srv.Settings.Update(context.Background(), func(a *settings.All) error {
		a.General.PublicURL = u
		return nil
	})
}

// setCaddyfile gives the hub a Caddyfile to read.
func setCaddyfile(t *testing.T, c *client, text string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "Caddyfile")
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	c.srv.Settings.Update(context.Background(), func(a *settings.All) error {
		a.Discovery.Proxies = []settings.ProxyConf{{Kind: string(proxy.Caddyfile), Enabled: true, Endpoint: file}}
		return nil
	})
}

// urls lists the links on Overview, in order.
func urls(c *client) string {
	var out []string
	for _, s := range services(c, "") {
		out = append(out, s["url"].(string))
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func services(c *client, query string) []map[string]any {
	_, l := c.doList("GET", "/api/v1/services"+query)
	return l
}

func serviceID(s map[string]any) string { return fmt.Sprint(int64(s["id"].(float64))) }

// The card is there before the person sets the public address, and takes it then.
func TestHubCardTakesPublicURL(t *testing.T) {
	c, pass := hubServer(t)
	pass()
	svcs := services(c, "")
	if len(svcs) != 1 || svcs[0]["name"] != "Farranest" || svcs[0]["group"] != "Infrastructure" || svcs[0]["status"] != "up" || svcs[0]["monitorId"] != nil {
		t.Fatalf("only Farranest, without its socket proxy: %v", svcs)
	}
	setPublicURL(c, "https://farranest.example.com")
	pass()
	if svcs = services(c, ""); len(svcs) != 1 || svcs[0]["url"] != "https://farranest.example.com" || svcs[0]["login"] != nil {
		t.Fatalf("after setting general.publicUrl: %v", svcs)
	}
}

// A card someone made by hand is Farranest's card: no second one.
func TestHubCardAddedByHand(t *testing.T) {
	c, pass := hubServer(t)
	setPublicURL(c, "https://farranest.example.com")
	if res, body := c.do("POST", "/api/v1/services", map[string]any{"name": "My nest", "url": "https://Farranest.example.com/"}, true); res.StatusCode >= 300 {
		t.Fatal(res.StatusCode, body)
	}
	pass()
	pass()
	if svcs := services(c, ""); len(svcs) != 1 || svcs[0]["name"] != "My nest" {
		t.Fatalf("%v", svcs)
	}
	if _, l := c.doList("GET", "/api/v1/discovered"); len(l) != 0 {
		t.Fatalf("nothing waits in Detected: %v", l)
	}
}

// Archived or removed, it stays that way, also once a proxy route leads to it.
func TestHubCardStaysAway(t *testing.T) {
	for _, act := range []string{"archive", "delete"} {
		t.Run(act, func(t *testing.T) {
			c, pass := hubServer(t)
			setPublicURL(c, "https://farranest.example.com")
			pass()
			id := serviceID(services(c, "")[0])
			method, path := "DELETE", "/api/v1/services/"+id
			if act == "archive" {
				method, path = "POST", path+"/archive"
			}
			if res, body := c.do(method, path, nil, true); res.StatusCode >= 300 {
				t.Fatal(res.StatusCode, body)
			}
			setCaddyfile(t, c, "farranest.example.com {\n\treverse_proxy farranest:8080\n}\n")
			pass()
			pass()
			if svcs := services(c, ""); len(svcs) != 0 {
				t.Fatalf("it came back: %v", svcs)
			}
			if _, l := c.doList("GET", "/api/v1/discovered"); len(l) != 0 {
				t.Fatalf("it waits in Detected again: %v", l)
			}
		})
	}
}

// The mark follows the link of a card added by hand, port included, and the
// proxy: it goes away with the login.
func TestServiceLoginFollowsLink(t *testing.T) {
	c := newServerWith(t, nil)
	c.setup()
	protected := func(on bool) {
		c.srv.Discovery.SetRoutes(proxy.Caddyfile, []discovery.ProxyRoute{
			{Route: proxy.Route{Host: "wiki.home.arpa", Protected: on, Login: "Authelia"}},
			{Route: proxy.Route{Host: "nas.home.arpa:8443", Protected: on}},
		})
	}
	protected(true)
	want := map[string]any{
		"https://wiki.home.arpa/start": "Authelia",
		"https://nas.home.arpa:8443":   "",
		"https://nas.home.arpa":        nil,
		"http://192.0.2.10:8080":       nil,
	}
	for u := range want {
		if res, body := c.do("POST", "/api/v1/services", map[string]any{"name": u, "url": u}, true); res.StatusCode >= 300 {
			t.Fatal(res.StatusCode, body)
		}
	}
	for _, s := range services(c, "") {
		var got any
		if l, ok := s["login"].(map[string]any); ok {
			got = l["provider"]
		}
		if got != want[s["url"].(string)] {
			t.Errorf("%v: login %v", s["url"], s["login"])
		}
	}
	protected(false)
	for _, s := range services(c, "") {
		if s["login"] != nil {
			t.Errorf("login taken off: %v", s)
		}
	}
}

// The public address changes: the card follows, unless a person chose its link.
func TestHubCardFollowsPublicURL(t *testing.T) {
	c, pass := hubServer(t)
	for _, u := range []string{"https://one.example.com", "https://two.example.com"} {
		setPublicURL(c, u)
		pass()
		if got := urls(c); got != u {
			t.Fatalf("public address %s: %s", u, got)
		}
	}
	setCaddyfile(t, c, "two.example.com, three.example.com {\n\treverse_proxy 127.0.0.1:8080\n}\n")
	setPublicURL(c, "https://three.example.com")
	pass()
	pass()
	if got := urls(c); got != "https://three.example.com" {
		t.Fatalf("behind the proxy: %s", got)
	}
	if res, body := c.do("PATCH", "/api/v1/services/"+serviceID(services(c, "")[0]), map[string]any{"url": "https://mine.example.com"}, true); res.StatusCode >= 300 {
		t.Fatal(res.StatusCode, body)
	}
	setPublicURL(c, "https://two.example.com")
	pass()
	if got := urls(c); got != "https://mine.example.com" {
		t.Fatalf("a person chose the link: %s", got)
	}
}

// Another app on the same host name and another port is not Farranest.
func TestHubCardLeavesTheSameHostName(t *testing.T) {
	c, pass := hubServer(t)
	setPublicURL(c, "http://server.example.com:8080")
	setCaddyfile(t, c, "server.example.com {\n\treverse_proxy 192.0.2.40:5000\n}\n")
	pass()
	pass()
	if got := urls(c); got != "http://server.example.com:8080 https://server.example.com" {
		t.Fatalf("%s", got)
	}
}

// farranest.enable: "false" on the hub's container hides its route too.
func TestHubCardHiddenByLabel(t *testing.T) {
	c, pass := hubServer(t, func(hub map[string]any) {
		hub["Names"] = []string{"/farranest"}
		hub["Labels"].(map[string]string)["farranest.enable"] = "false"
	})
	setCaddyfile(t, c, "panel.example.com {\n\treverse_proxy 127.0.0.1:8180\n}\n")
	pass()
	pass()
	if got := urls(c); got != "" {
		t.Fatalf("%s", got)
	}
}

// The proxy reaches Farranest by an address of the host: one card, and none
// is taken from another machine that uses the same port.
func TestHubCardBehindLANAddress(t *testing.T) {
	for name, x := range map[string]struct {
		route       string
		local, nas  string // the address the agent of each reports
		bound, want string
	}{
		"named after it":              {"farranest.example.com", "", "", "", "https://farranest.example.com"},
		"the host's agent says so":    {"panel.example.com", "192.0.2.10", "", "", "https://panel.example.com"},
		"published on that address":   {"panel.example.com", "", "", "192.0.2.10", "https://panel.example.com"},
		"another machine's":           {"farranest.example.com", "", "192.0.2.10", "", "http://localhost:8080 https://farranest.example.com"},
		"nobody knows whose, another": {"wiki.example.com", "", "", "", "http://localhost:8080 https://wiki.example.com"},
	} {
		t.Run(name, func(t *testing.T) {
			c, pass := hubServer(t, func(hub map[string]any) {
				if x.bound != "" {
					hub["Ports"].([]map[string]any)[0]["IP"] = x.bound
				}
			})
			ctx := context.Background()
			f := c.srv.Fleet
			if x.local != "" {
				f.SetAddrs(ctx, f.LocalID(), []agentproto.Addr{{Iface: "eth0", CIDR: x.local + "/24"}}, "")
			}
			if x.nas != "" {
				if _, err := f.PutDemoMachine(ctx, fleet.DemoMachine{Name: "nas", Hostname: "nas", OS: "linux", Approval: "approved", Power: "always", LastSeen: time.Now(), Addrs: []agentproto.Addr{{Iface: "eth0", CIDR: x.nas + "/24"}}}); err != nil {
					t.Fatal(err)
				}
			}
			setCaddyfile(t, c, x.route+" {\n\treverse_proxy 192.0.2.10:8080\n}\n")
			pass()
			pass()
			if got := urls(c); got != x.want {
				t.Fatalf("got %s, want %s", got, x.want)
			}
		})
	}
}

type titles struct{ got []string }

func (p *titles) Decide(_ context.Context, r pilotgate.Request) pilotgate.Decision {
	p.got = append(p.got, r.Title)
	return pilotgate.Decision{Mode: pilotgate.Auto}
}
func (p *titles) Done(context.Context, int64, error) {}

// It has no monitor, so the pilot does not promise one.
func TestHubCardPilotTitle(t *testing.T) {
	c, pass := hubServer(t)
	p := &titles{}
	c.srv.Pilot = p
	pass()
	if len(p.got) != 1 || p.got[0] != "Add “Farranest” to Overview" {
		t.Fatalf("%q", p.got)
	}
}

type noTargets struct{ updates.Inventory }

func (noTargets) Targets(context.Context) ([]updates.Target, error) { return nil, nil }

// The scanner's update is not Farranest's.
func TestHubCardShowsItsOwnUpdate(t *testing.T) {
	c, pass := hubServer(t)
	pass()
	id := int64(services(c, "")[0]["id"].(float64))
	m := &updates.Manager{DB: c.srv.Store.DB, Settings: func() settings.Updates { return settings.DefaultUpdates() }, Inventory: noTargets{}}
	ctx := context.Background()
	put := func(name, tag string) {
		it := updates.Item{ContainerID: name, Name: name, MachineID: c.srv.Fleet.LocalID(), Service: &updates.Ref{ID: id}, State: updates.StAvailable, Available: &updates.Available{Tag: tag}}
		data, _ := json.Marshal(it)
		if _, err := c.srv.Store.DB.ExecContext(ctx, `INSERT INTO update_items(container_id,data,checked_at) VALUES(?,?,0)`, name, string(data)); err != nil {
			t.Fatal(err)
		}
	}
	put("farranest-scanner", "9.9.9")
	update := func() any {
		run, cancel := context.WithCancel(ctx)
		m.Start(run)
		defer func() { cancel(); m.Wait() }()
		c.srv.Updates = m
		return services(c, "")[0]["update"]
	}
	if u := update(); u != nil {
		t.Fatalf("the scanner's: %v", u)
	}
	put("farranest-hub-1", "1.1.0")
	if u, _ := update().(map[string]any); u["tag"] != "1.1.0" {
		t.Fatalf("its own: %v", u)
	}
}
