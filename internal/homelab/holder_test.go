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
