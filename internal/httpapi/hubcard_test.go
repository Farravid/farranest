package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/dockerapi"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/proxy"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
)

// hubServer is a new install that runs nothing but Farranest and its socket
// proxy. pass is one discovery pass.
func hubServer(t *testing.T) (c *client, pass func()) {
	t.Helper()
	dsrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctr := func(id, service, image string, port int) map[string]any {
			return map[string]any{"Id": id, "Names": []string{"/farranest-" + service + "-1"}, "Image": image,
				"Labels": map[string]string{"com.docker.compose.project": "farranest", "com.docker.compose.service": service, "farranest.self": "true"},
				"Ports":  []map[string]any{{"IP": "0.0.0.0", "PrivatePort": port, "PublicPort": port, "Type": "tcp"}}}
		}
		json.NewEncoder(w).Encode([]map[string]any{
			ctr("aaaaaaaaaaaaaaaa", "hub", "ghcr.io/farravid/farranest:1.0.0", 8080),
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
			caddyfile := filepath.Join(t.TempDir(), "Caddyfile")
			os.WriteFile(caddyfile, []byte("farranest.example.com {\n\treverse_proxy farranest:8080\n}\n"), 0o644)
			c.srv.Settings.Update(context.Background(), func(a *settings.All) error {
				a.Discovery.Proxies = []settings.ProxyConf{{Kind: string(proxy.Caddyfile), Enabled: true, Endpoint: caddyfile}}
				return nil
			})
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
