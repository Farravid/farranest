package homelab

import (
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/proxy"
)

// A machine that reports the address of another one doesn't take its scanned
// device or the routes that point at it, wherever it falls in the list.
func TestContestedAddressDoesNotMerge(t *testing.T) {
	fx := fixture()
	nas := fleet.Machine{ID: 4, Name: "nas", OS: "linux", Status: "up",
		Addrs: []agentproto.Addr{{Iface: "eth0", CIDR: "192.168.1.11/24", MAC: "00:11:32:9a:bc:01"}}}
	claimer := fleet.Machine{ID: 3, Name: "zeta", OS: "linux", Status: "up",
		Addrs: []agentproto.Addr{{Iface: "eth0", CIDR: "192.168.1.40/24"}, {Iface: "eth1", CIDR: "192.168.1.11/24", MAC: "00:11:32:9a:bc:01", Contested: true}}}
	fx.Machines = append(fx.Machines, nas, claimer)
	mac := func(id string) any {
		for _, n := range Build(fx).Nodes {
			if n.ID == id {
				return n.Props["mac"]
			}
		}
		t.Fatalf("no node %s", id)
		return nil
	}
	if got := mac(machineNode(4)); got != "00:11:32:9a:bc:01" {
		t.Fatalf("the device left its machine: %v", got)
	}
	if got := mac(machineNode(3)); got != nil {
		t.Fatalf("the claimer took the device %v", got)
	}

	// With both holding it (one is off and DHCP reused its address), the one
	// that is on wins, whatever their ids.
	fx.Machines[2].ID, fx.Machines[3].ID = 3, 4
	fx.Machines[2].Status = "off"
	fx.Machines[3].Addrs[1].Contested = false
	if got := mac(machineNode(4)); got != "00:11:32:9a:bc:01" {
		t.Fatalf("the device stayed with the machine that is off: %v", got)
	}
}

func routeTarget(fx Facts, upstream string) string {
	fx.Routes = []discovery.ProxyRoute{{Route: proxy.Route{Host: "x.home.arpa", Upstream: upstream}, Kind: proxy.Caddyfile}}
	for _, e := range Build(fx).Edges {
		if e.Kind == "routes_to" && strings.Contains(e.From, "x.home.arpa") {
			return e.To
		}
	}
	return ""
}

// Any agent chooses its own name: an address as a name, a container's name or
// another machine's name takes no route.
func TestNamesDoNotTakeRoutes(t *testing.T) {
	fx := fixture()
	nas := fleet.Machine{ID: 4, Name: "nas", OS: "linux", Status: "up", Addrs: []agentproto.Addr{{Iface: "eth0", CIDR: "192.168.1.11/24"}}}
	fx.Machines = append(fx.Machines, nas)
	if got := routeTarget(fx, "192.168.1.11:80"); got != machineNode(4) {
		t.Fatalf("by address: %q", got)
	}
	if got := routeTarget(fx, "nas:80"); got != machineNode(4) {
		t.Fatalf("by name: %q", got)
	}
	for _, name := range []string{"192.168.1.11", "192.168.1.99", "nas", "immich-server"} {
		bad := fx
		bad.Machines = append(append([]fleet.Machine{}, fx.Machines...), fleet.Machine{ID: 5, Name: name, Hostname: name, OS: "linux", Status: "up"})
		if got, want := routeTarget(bad, name+":2283"), routeTarget(fx, name+":2283"); name == "nas" && got != "" || name != "nas" && got != want {
			t.Errorf("a machine named %s takes the route: %q, before %q", name, got, want)
		}
	}
	// Two machines that are on have the address: neither takes it.
	twin := nas
	twin.ID, twin.Name = 5, "twin"
	fx.Machines = append(fx.Machines, twin)
	if got := routeTarget(fx, "192.168.1.11:80"); got == machineNode(4) || got == machineNode(5) {
		t.Fatalf("disputed address: %q", got)
	}
}

// Nor does an address as a name take the services that are reached by it.
func TestAddressAsNameDoesNotTakeServices(t *testing.T) {
	fx := fixture()
	fx.Machines = append(fx.Machines, fleet.Machine{ID: 5, Name: "192.168.1.30", Hostname: "192.168.1.30", OS: "linux", Status: "up"})
	fx.Services = append(fx.Services, InicioService{ID: 900, Name: "Speaker", URL: "http://192.168.1.30:1400"})
	for _, e := range Build(fx).Edges {
		if e.Kind == "routes_to" && e.To == machineNode(5) {
			t.Fatalf("the service goes to the machine that calls itself like its address: %+v", e)
		}
	}
}

// A proxy that is a service has its localhost in its machine, and what nobody
// watches is not known to be missing.
func TestNativeProxy(t *testing.T) {
	caddy := agentproto.Unit{Name: "caddy.service", ActiveState: "active"}
	wiki := fleet.ContainerView{MachineID: 1}
	wiki.ID, wiki.Name, wiki.State, wiki.Ports = "1:wiki", "wiki", "running", []string{"3000/tcp"}
	base := func(units map[int64][]agentproto.Unit) Facts {
		return Facts{Now: t0, Units: units, Machines: []fleet.Machine{{ID: 1, Name: "atlas", OS: "linux", Status: "up"}, {ID: 2, Name: "nas", OS: "linux", Status: "up"}},
			Containers: map[int64][]fleet.ContainerView{1: {wiki}}}
	}
	one, two := map[int64][]agentproto.Unit{1: {caddy}}, map[int64][]agentproto.Unit{1: {caddy}, 2: {caddy}}
	if got := routeTarget(base(one), "127.0.0.1:3000"); got != "ctr:1:wiki" {
		t.Errorf("a container of the proxy's machine: %q", got)
	}
	if got := routeTarget(base(one), "localhost:9999"); got != machineNode(1) {
		t.Errorf("a port nobody reports: %q", got)
	}
	fx := base(one)
	fx.Machines[1].Name = "wiki"
	if got := routeTarget(fx, "wiki:3000"); got != machineNode(2) {
		t.Errorf("a name that is not Docker's: %q", got)
	}
	fx = base(one)
	fx.Routes = []discovery.ProxyRoute{{Route: proxy.Route{Host: "x.home.arpa", Upstream: "127.0.0.1:3000"}, Kind: proxy.TraefikAPI}}
	for _, e := range Build(fx).Edges {
		if e.Kind == "routes_to" {
			t.Errorf("a route of Traefik in the machine of Caddy: %+v", e)
		}
	}
	fx = base(two)
	if got := routeTarget(fx, "127.0.0.1:3000"); got != "" {
		t.Errorf("two proxies: %q", got)
	}
	fx.Machines[0].Local = true
	if got := routeTarget(fx, "127.0.0.1:3000"); got != "ctr:1:wiki" {
		t.Errorf("Farranest's own machine first: %q", got)
	}
	for up, missing := range map[string]bool{"127.0.0.1:3000": false, "localhost:3000": false, "[::1]:3000": false, "198.51.100.20:80": false, "app.example.com": false, "ghost:80": true} {
		fx := base(nil)
		fx.Routes = []discovery.ProxyRoute{{Route: proxy.Route{Host: "x.home.arpa", Upstream: up}, Kind: proxy.Caddyfile}}
		for _, n := range Build(fx).Nodes {
			if n.Kind == "route" && (n.StatusText == nil || strings.HasPrefix(*n.StatusText, "Can't find ") != missing) {
				t.Errorf("%s: %v", up, n.StatusText)
			}
		}
	}
}
