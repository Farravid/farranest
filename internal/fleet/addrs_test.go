package fleet

import (
	"context"
	"reflect"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
)

func TestAddrsFromInventoryPersist(t *testing.T) {
	f, _ := newFleet(t)
	ctx := context.Background()
	id, err := f.PutDemoMachine(ctx, DemoMachine{Name: "nas", Hostname: "nas", OS: "linux", Approval: "approved", Power: "always"})
	if err != nil {
		t.Fatal(err)
	}
	addrs := []agentproto.Addr{{Iface: "eth0", CIDR: "192.168.1.11/24", MAC: "00:11:32:9a:bc:01"}, {Iface: "tailscale0", CIDR: "100.64.0.3/32"}}
	f.mu.Lock()
	f.applyInventoryLocked(f.ms[id], agentproto.Inventory{Addrs: addrs, Gateway: "192.168.1.1"})
	// An older agent that sends no addresses keeps the last ones.
	f.applyInventoryLocked(f.ms[id], agentproto.Inventory{Hostname: "nas"})
	f.saveLocked(ctx, f.ms[id])
	f.mu.Unlock()

	f2 := &Fleet{DB: f.DB, ms: map[int64]*mstate{}}
	if err := f2.load(ctx); err != nil {
		t.Fatal(err)
	}
	m := f2.ms[id]
	if !reflect.DeepEqual(m.addrs, addrs) || m.gateway != "192.168.1.1" {
		t.Fatalf("after reload: %+v %q", m.addrs, m.gateway)
	}
	if n := f.Named(); len(n) != 1 || n[0].Power != "always" || n[0].PowerSet || !reflect.DeepEqual(n[0].MACs, []string{"00:11:32:9a:bc:01"}) {
		t.Fatalf("named %+v", n)
	}
	power := "intermittent"
	if _, _, err := f.Patch(ctx, id, nil, &power); err != nil {
		t.Fatal(err)
	}
	if n := f.Named(); n[0].Power != "intermittent" || !n[0].PowerSet {
		t.Fatalf("a person chose its power: %+v", n)
	}
	v, _ := f.Machine(id)
	if len(v.Addrs) != 2 || v.Gateway != "192.168.1.1" {
		t.Fatalf("view %+v %q", v.Addrs, v.Gateway)
	}
}

// A hello with new addresses is saved, so the map can merge the machine with
// its scanned device right after a restart of Farranest.
func TestHelloSavesNewAddrs(t *testing.T) {
	f, _ := newFleet(t)
	ctx := context.Background()
	id, err := f.PutDemoMachine(ctx, DemoMachine{Name: "nas", Hostname: "nas", OS: "linux", Approval: "approved", Power: "always"})
	if err != nil {
		t.Fatal(err)
	}
	addrs := []agentproto.Addr{{Iface: "eth0", CIDR: "192.168.1.11/24", MAC: "00:11:32:9a:bc:01"}}
	f.onMessage(ctx, &conn{f: f, machine: id}, agentproto.Msg("hello", agentproto.Inventory{Hostname: "nas", Addrs: addrs, Gateway: "192.168.1.1"}))

	f2 := &Fleet{DB: f.DB, ms: map[int64]*mstate{}}
	if err := f2.load(ctx); err != nil {
		t.Fatal(err)
	}
	if m := f2.ms[id]; !reflect.DeepEqual(m.addrs, addrs) || m.gateway != "192.168.1.1" {
		t.Fatalf("after reload: %+v %q", m.addrs, m.gateway)
	}
}

// The uptime engine asks before Start, with the agent not connected yet.
func TestLocalNetworkBeforeStart(t *testing.T) {
	f, _ := newFleet(t)
	ctx := context.Background()
	if gw, own, err := f.LocalNetwork(ctx); gw != "" || own != nil || err != nil {
		t.Fatalf("without an agent: %q %v %v", gw, own, err)
	}
	id := handshake(t, f, newKey(), "", true).Machine
	f.SetAddrs(ctx, id, []agentproto.Addr{{Iface: "eth0", CIDR: "192.0.2.10/24"}}, "192.0.2.1")
	gw, own, err := (&Fleet{DB: f.DB}).LocalNetwork(ctx)
	if err != nil || gw != "192.0.2.1" || len(own) != 1 || own[0].String() != "192.0.2.10" {
		t.Fatalf("%q %v %v", gw, own, err)
	}
}
