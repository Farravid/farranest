package httpapi

import (
	"slices"
	"testing"

	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/proxy"
)

// A card finds its container without a container monitor, and helpers count for
// it. Two candidates give nothing.
func TestTieCards(t *testing.T) {
	c := newServerWith(t, nil)
	s := c.srv
	s.Discovery.SetHub(discovery.HubContainer{Ref: "farranest/hub", Name: "farranest-hub-1"})
	s.Discovery.SetRoutes(proxy.Caddyfile, []discovery.ProxyRoute{
		{Route: proxy.Route{Host: "photos.home.arpa", Upstream: "photoprism:2342"}},
		{Route: proxy.Route{Host: "twins.home.arpa", Upstream: "app:80"}},
	})
	mem := uint64(100)
	ct := func(name, project, service string) fleet.ContainerView {
		v := fleet.ContainerView{ID: name, Name: name, Local: true, State: "running", MemBytes: &mem}
		if project != "" {
			v.ComposeProject, v.ComposeService = &project, &service
		}
		return v
	}
	remote := ct("wiki", "", "")
	remote.ID, remote.Local = "2:wiki", false
	cs := []fleet.ContainerView{
		ct("farranest-hub-1", "farranest", "hub"), ct("farranest-map-1", "farranest", "map"),
		ct("shop-web-1", "shop", "web"), ct("shop-db-1", "shop", "db"),
		ct("photoprism", "", ""), ct("a-app-1", "a", "app"), ct("b-app-1", "b", "app"), remote,
	}
	cards := []serviceRow{
		{ID: 1, Source: "docker", SourceRef: "farranest/hub"},
		{ID: 2, Source: "docker", SourceRef: "shop/web"},
		{ID: 3, URL: "https://photos.home.arpa/"},
		{ID: 4, URL: "https://twins.home.arpa"},
		{ID: 5, Source: "docker", SourceRef: "wiki"},
	}
	u := usageByService(s.tieCards(cs, cards))
	for id, want := range map[int64][]string{
		1: {"farranest-hub-1", "farranest-map-1"},
		2: {"shop-web-1", "shop-db-1"},
		3: {"photoprism"},
		4: nil, 5: nil,
	} {
		var got []string
		if u[id] != nil {
			got = u[id].Containers
		}
		if !slices.Equal(got, want) {
			t.Errorf("card %d: %v, want %v", id, got, want)
		}
	}
	// Two cards that claim one container: neither.
	u = usageByService(s.tieCards(cs, []serviceRow{{ID: 6, Source: "docker", SourceRef: "photoprism"}, {ID: 7, Source: "docker", SourceRef: "photoprism"}}))
	if len(u) != 0 {
		t.Errorf("claimed twice: %v", u)
	}
}

// Farranest's own container has no monitor: its card shows what it uses all the same.
func TestHubCardUsage(t *testing.T) {
	c, pass := hubServer(t, func(hub map[string]any) { hub["Names"] = []string{"/farranest"} })
	pass()
	svcs := services(c, "")
	if len(svcs) != 1 || svcs[0]["usage"] == nil {
		t.Fatalf("%v", svcs)
	}
}
