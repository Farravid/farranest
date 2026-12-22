package homelab

import (
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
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
