package httpapi

import (
	"testing"

	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/proxy"
)

func ptr[T any](v T) *T { return &v }

// The containers the proxy routes point at.
var lab = []fleet.ContainerView{
	{Name: "vpn", Ports: []string{"5000/tcp", "8080/tcp", "9091/tcp", "9117/tcp", "51413/tcp"}},
	{Name: "transmission", NetworkMode: "container:vpn", ExposedPorts: []string{"9091/tcp", "51413/tcp"}},
	{Name: "sabnzbd", NetworkMode: "container:vpn", ExposedPorts: []string{"8080/tcp"}},
	{Name: "pyload", NetworkMode: "container:vpn", ExposedPorts: []string{"8080/tcp"}},
	{Name: "whoogle", NetworkMode: "container:vpn"},
	{Name: "jackett", NetworkMode: "container:vpn"},
	{Name: "pihole", NetworkMode: "host"},
	{Name: "uptime-kuma", NetworkMode: "host", ExposedPorts: []string{"3001/tcp"}},
	{Name: "wikijs", Ports: []string{"3000/tcp"}},
	{Name: "photoprism", Ports: []string{"2342/tcp"}},
	{Name: "drawio", ExposedPorts: []string{"80/tcp"}},
}

func TestRouteContainer(t *testing.T) {
	for _, tc := range []struct{ up, label, want string }{
		{"http://127.0.0.1:3000", "wiki", "wikijs"},
		{"http://127.0.0.1:9091", "transmission", "transmission"}, // exposed inside the VPN container's network
		{"http://127.0.0.1:8080", "pyload", "pyload"},             // two guests expose 8080: the one named like the route
		{"http://127.0.0.1:5000", "whoogle", "whoogle"},           // not exposed: the route's name
		{"http://127.0.0.1:9117", "jackett", "jackett"},
		{"http://127.0.0.1:8081", "pihole", "pihole"}, // host network, by name
		{"http://127.0.0.1:3001", "uptimekuma", "uptime-kuma"},
		{"http://photoprism:2342", "photos", "photoprism"},
		{"http://drawio:80", "drawio", "drawio"},
		{"http://192.168.1.30:8000", "llm", ""},
		{"http://127.0.0.1:3030", "git", ""},
	} {
		got := ""
		if c := routeContainer(tc.up, tc.label, lab); c != nil {
			got = c.Name
		}
		if got != tc.want {
			t.Errorf("%s (%s): got %q, want %q", tc.up, tc.label, got, tc.want)
		}
	}
}

func TestUsageByService(t *testing.T) {
	nc, push, mem := int64(6), int64(5), uint64(100)
	cs := []fleet.ContainerView{
		{Name: "nextcloud", State: "running", ComposeProject: ptr("nextcloud"), ServiceID: &nc, CPUPct: ptr(1.5), MemBytes: &mem},
		{Name: "nextcloud-push", State: "running", ComposeProject: ptr("nextcloud"), ServiceID: &push, CPUPct: ptr(0.1), MemBytes: &mem},
		{Name: "nextcloud-db", State: "running", ComposeProject: ptr("nextcloud"), CPUPct: ptr(0.5), MemBytes: &mem},
		{Name: "nextcloud-old", State: "exited", ComposeProject: ptr("nextcloud"), MemBytes: &mem},
		{Name: "jellyfin", State: "running", ComposeProject: ptr("media"), ServiceID: ptr(int64(10)), MemBytes: &mem},
		{Name: "radarr", State: "running", ComposeProject: ptr("media"), ServiceID: ptr(int64(11)), MemBytes: &mem},
		{Name: "flaresolverr", State: "running", ComposeProject: ptr("media"), MemBytes: &mem},
	}
	u := usageByService(cs)
	if got := u[nc]; got == nil || *got.CPUPct != 2.0 || *got.MemBytes != 200 || len(got.Containers) != 2 {
		t.Fatalf("nextcloud: %+v", got)
	}
	if got := u[push]; got == nil || *got.MemBytes != 100 {
		t.Fatalf("push: %+v", got)
	}
	// media has several cards and none named like the project: flaresolverr counts for none.
	if got := u[10]; got == nil || *got.MemBytes != 100 || got.CPUPct != nil {
		t.Fatalf("jellyfin: %+v", got)
	}
}

// An adapter that already knows the container (Traefik's @docker service, a
// label adapter) wins over the guess from the upstream.
func TestRouteContainerFromAdapter(t *testing.T) {
	for _, tc := range []struct{ container, up, label, want string }{
		{"drawio", "http://192.0.2.9:80", "draw", "drawio"}, // the upstream alone finds nothing
		{"wikijs", "http://photoprism:2342", "wiki", "wikijs"},
		{"gone", "http://127.0.0.1:3000", "wiki", "wikijs"}, // unknown name: the guess
		{"", "http://127.0.0.1:3000", "wiki", "wikijs"},
	} {
		rt := discovery.ProxyRoute{Route: proxy.Route{Host: tc.label + ".home.arpa", Upstream: tc.up, Container: tc.container}}
		got := ""
		if c := linkedContainer(rt, tc.label, lab); c != nil {
			got = c.Name
		}
		if got != tc.want {
			t.Errorf("%q %s: got %q, want %q", tc.container, tc.up, got, tc.want)
		}
	}
}

// Traefik names a compose container's service after the compose service
// («web», or «web-shop» with the project), not after the container
// («shop-web-1»): the compose labels find it.
func TestRouteContainerFromComposeService(t *testing.T) {
	cs := append(append([]fleet.ContainerView{}, lab...),
		fleet.ContainerView{Name: "shop-web-1", ComposeProject: ptr("shop"), ComposeService: ptr("web")})
	for _, name := range []string{"web", "web-shop", "shop-web-1"} {
		rt := discovery.ProxyRoute{Route: proxy.Route{Host: "shop.home.arpa", Upstream: "http://192.0.2.7:80", Container: name}}
		if c := linkedContainer(rt, "shop", cs); c == nil || c.Name != "shop-web-1" {
			t.Errorf("%s: got %+v", name, c)
		}
	}
}
