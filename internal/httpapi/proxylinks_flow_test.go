package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/dockerapi"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/proxy"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
)

// hubHost is the hub's Docker as the fleet sees it: Nextcloud and Karakeep
// published on 127.0.0.1, Sonarr inside gluetun's network.
type hubHost struct{ fakeHost }

func (h *hubHost) Snapshot(context.Context) ([]agentproto.Container, error) {
	p := func(s string) *string { return &s }
	return []agentproto.Container{
		{Name: "nextcloud", Image: "nextcloud", State: "running", Ports: []string{"8282/tcp"}, ComposeProject: p("nextcloud"), ComposeService: p("nextcloud")},
		{Name: "nextcloud-db", Image: "postgres", State: "running", ComposeProject: p("nextcloud"), ComposeService: p("db")},
		{Name: "karakeep", Image: "karakeep", State: "running", Ports: []string{"3110/tcp"}, ComposeProject: p("karakeep"), ComposeService: p("web")},
		{Name: "gluetun", Image: "qmcgaw/gluetun", State: "running", Ports: []string{"8989/tcp"}, ComposeProject: p("media"), ComposeService: p("gluetun")},
		{Name: "sonarr", Image: "lscr.io/linuxserver/sonarr", State: "running", NetworkMode: "container:gluetun", ExposedPorts: []string{"8989/tcp"}, ComposeProject: p("media"), ComposeService: p("sonarr")},
		{Name: "farranest", Image: "ghcr.io/farravid/farranest:1.0.0", State: "running", Ports: []string{"8180/tcp"}, ComposeProject: p("farranest"), ComposeService: p("farranest")},
	}, nil
}

func TestProxyRoutesGiveCardsTheirPublicLink(t *testing.T) {
	dir := t.TempDir()
	caddyfile := filepath.Join(dir, "Caddyfile")
	os.WriteFile(caddyfile, []byte(`
nc.home.arpa {
	reverse_proxy http://127.0.0.1:8282
}
karakeep.home.arpa {
	reverse_proxy http://127.0.0.1:3110
}
sonarr.home.arpa {
	forward_auth authelia
	reverse_proxy http://127.0.0.1:8989
}
farranest.home.arpa {
	forward_auth authelia
	reverse_proxy http://127.0.0.1:8180
}
`), 0o644)
	ctr := func(project, service, name string, port int) map[string]any {
		return map[string]any{"Id": strings.Repeat(name[:1], 16), "Names": []string{"/" + name}, "Image": service,
			"Labels": map[string]string{"com.docker.compose.project": project, "com.docker.compose.service": service},
			"Ports":  []map[string]any{{"IP": "127.0.0.1", "PrivatePort": port, "PublicPort": port, "Type": "tcp"}}}
	}
	own := func(c map[string]any) map[string]any {
		c["Labels"].(map[string]string)["farranest.self"] = "true"
		return c
	}
	dsrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]map[string]any{ctr("nextcloud", "nextcloud", "nextcloud", 8282), ctr("karakeep", "web", "karakeep", 3110),
			own(ctr("farranest", "farranest", "farranest", 8180)), own(ctr("farranest", "socket-proxy", "farranest-socket-proxy", 2375))})
	}))
	t.Cleanup(dsrv.Close)
	c := newServerWith(t, func(ctx context.Context, s *Server) {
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
			a.General.PublicURL = "https://farranest.home.arpa"
			a.Discovery.Docker.Enabled = true
			return nil
		})
	})
	c.setup()
	ctx := context.Background()
	pass := func() {
		c.srv.Discovery.Scan(ctx)
		c.srv.LinkProxyRoutes(ctx)
		c.srv.AutoIncorporate(ctx)
	}
	// First without the proxy: cards as earlier versions made them.
	pass()
	nc, _ := serviceMonitors(c, "Nextcloud")
	if !strings.Contains(nc["url"].(string), ":8282") {
		t.Fatalf("before the proxy: %v", nc)
	}
	// A card as v0.1.3 left it: named after the compose service, grouped by project.
	c.srv.Store.DB.Exec(`UPDATE services SET name='Web', grp='karakeep', icon='karakeep' WHERE source_ref='karakeep/web'`)
	// Then the proxy's routes appear.
	c.srv.Settings.Update(ctx, func(a *settings.All) error {
		a.Discovery.Proxies = []settings.ProxyConf{{Kind: string(proxy.Caddyfile), Enabled: true, Endpoint: caddyfile}}
		return nil
	})
	pass()
	pass() // a second pass changes nothing more
	_, svcs := c.doList("GET", "/api/v1/services")
	byName := map[string]map[string]any{}
	for _, s := range svcs {
		byName[s["name"].(string)] = s
	}
	if len(svcs) != 4 {
		t.Fatalf("Nextcloud, Karakeep, Sonarr and Farranest, no duplicates and no helpers: %v", svcs)
	}
	hub, hubMons := serviceMonitors(c, "Farranest")
	if hub["url"] != "https://farranest.home.arpa" || hub["icon"] != "farranest" || hub["source"] != "docker" || hub["status"] != "up" || hub["monitorId"] != nil || len(hubMons) != 0 {
		t.Fatalf("Farranest: its public link, up because it answers, no monitor: %v %v", hub, hubMons)
	}
	for name, want := range map[string]any{"Nextcloud": nil, "Karakeep": nil, "Sonarr": "Authelia", "Farranest": "Authelia"} {
		var got any
		if l, ok := byName[name]["login"].(map[string]any); ok {
			got = l["provider"]
		}
		if got != want {
			t.Errorf("%s: login %v, want %v", name, got, want)
		}
	}
	if s := byName["Nextcloud"]; s == nil || s["url"] != "https://nc.home.arpa" || s["group"] != "Photos & files" {
		t.Fatalf("nextcloud: %v", s)
	}
	if s := byName["Karakeep"]; s == nil || s["url"] != "https://karakeep.home.arpa" || s["group"] != "Tools" {
		t.Fatalf("karakeep (was \"Web\" in group \"karakeep\"): %v", byName)
	}
	sonarr, mons := serviceMonitors(c, "Sonarr")
	if sonarr["url"] != "https://sonarr.home.arpa" || sonarr["group"] != "Media" {
		t.Fatalf("sonarr: %v", sonarr)
	}
	// Its route is behind forward_auth: through it only the login page
	// answers, so the container's monitor watches it and there is no HTTP check.
	if _, http := mons["http"]; mons["docker"].Target != "sonarr" || http || sonarr["monitorId"] == nil || int64(sonarr["monitorId"].(float64)) != mons["docker"].ID {
		t.Fatalf("sonarr is watched through its container: %v %+v", sonarr, mons)
	}
	// Usage: Nextcloud counts its database too.
	u, _ := byName["Nextcloud"]["usage"].(map[string]any)
	if u == nil || len(u["containers"].([]any)) != 2 {
		t.Fatalf("nextcloud usage: %v", byName["Nextcloud"]["usage"])
	}
}
