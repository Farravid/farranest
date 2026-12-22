package proxmox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/uptime"
)

const (
	macWeb   = "bc:24:11:00:00:01"
	macGames = "bc:24:11:00:00:02"
	macDNS   = "bc:24:11:00:00:03"
	macOther = "bc:24:11:00:00:99"
	macLocal = "02:42:ac:11:00:02" // generated inside the machine
)

func TestConfigMACs(t *testing.T) {
	for _, c := range []struct{ conf, want string }{
		{`{"net0":"virtio=BC:24:11:00:00:01,bridge=vmbr0,firewall=1","cores":4}`, "[bc:24:11:00:00:01]"},
		{`{"net0":"model=virtio,macaddr=BC:24:11:00:00:01","net1":"e1000=BC:24:11:00:00:02,bridge=vmbr1"}`, "[bc:24:11:00:00:01 bc:24:11:00:00:02]"},
		{`{"net0":"name=eth0,bridge=vmbr0,hwaddr=BC:24:11:00:00:03,ip=dhcp,type=veth"}`, "[bc:24:11:00:00:03]"},
		{`{"net0":"virtio=00:00:00:00:00:00","description":"x=BC:24:11:00:00:09","netmask":"a=BC:24:11:00:00:09"}`, "[]"},
	} {
		var conf map[string]json.RawMessage
		if err := json.Unmarshal([]byte(c.conf), &conf); err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(configMACs(conf)); got != c.want {
			t.Errorf("%s: %s, want %s", c.conf, got, c.want)
		}
	}
}

func TestLinks(t *testing.T) {
	g := func(ref, name string, macs ...string) Guest { return Guest{Ref: ref, Name: name, macs: macs} }
	m := func(id int64, name string, macs ...string) MachineRef {
		return MachineRef{ID: id, Name: name, Hostname: name, MACs: macs}
	}
	web, games := g("qemu/100", "web", macWeb), g("qemu/101", "games", macGames)
	for name, c := range map[string]struct {
		guests    []Guest
		machines  []MachineRef
		want, amb string
	}{
		"another name inside":           {[]Guest{web, games}, []MachineRef{m(7, "docker", "BC:24:11:00:00:01")}, "map[qemu/100:7]", ""},
		"the MAC beats the name":        {[]Guest{web, games}, []MachineRef{m(7, "games", macWeb)}, "map[qemu/100:7]", ""},
		"clone with its own MAC":        {[]Guest{web, g("qemu/101", "web", macGames)}, []MachineRef{m(7, "web", macWeb)}, "map[qemu/100:7]", ""},
		"copy with the same MAC":        {[]Guest{web, g("qemu/101", "web-copy", macWeb)}, []MachineRef{m(7, "docker", macWeb)}, "map[]", "7 mac [{qemu/100 web} {qemu/101 web-copy}]"},
		"the name tells the copy":       {[]Guest{web, g("qemu/101", "web-copy", macWeb)}, []MachineRef{m(7, "web", macWeb)}, "map[qemu/100:7]", ""},
		"original and copy with agents": {[]Guest{web, g("qemu/101", "web-copy", macWeb)}, []MachineRef{m(7, "web", macWeb), m(8, "web-copy", macWeb)}, "map[qemu/100:7 qemu/101:8]", ""},
		"two machines, one guest":       {[]Guest{web}, []MachineRef{m(7, "a", macWeb), m(8, "b", macWeb)}, "map[]", ""},
		"two machines, one named":       {[]Guest{web}, []MachineRef{m(7, "a", macWeb), m(8, "web", macWeb)}, "map[qemu/100:8]", ""},
		"bridge with its card's MAC":    {[]Guest{g("qemu/100", "web", macWeb, macOther)}, []MachineRef{m(7, "docker", macWeb, macWeb, macLocal, macOther)}, "map[qemu/100:7]", ""},
		"only a bridge's own MAC":       {[]Guest{web, games}, []MachineRef{m(7, "web", macLocal)}, "map[qemu/100:7]", ""},
		"a Proxmox node":                {[]Guest{web, games}, []MachineRef{m(7, "pve1", macOther, macOther)}, "map[]", ""},
		"same name, other cards":        {[]Guest{web}, []MachineRef{m(7, "web", macOther)}, "map[]", ""},
		"guest that cannot be read":     {[]Guest{g("qemu/100", "web"), games}, []MachineRef{m(7, "web", macWeb)}, "map[qemu/100:7]", ""},
		"agent without MACs":            {[]Guest{web, games}, []MachineRef{m(7, "web")}, "map[qemu/100:7]", ""},
		"a name whose guest is taken":   {[]Guest{web}, []MachineRef{m(7, "docker", macWeb), m(8, "web")}, "map[qemu/100:7]", ""},
		"several names":                 {[]Guest{g("qemu/100", "web"), g("qemu/101", "web")}, []MachineRef{m(7, "web", macWeb)}, "map[]", "7 name [{qemu/100 web} {qemu/101 web}]"},
	} {
		t.Run(name, func(t *testing.T) {
			s := &Service{Machines: func() []MachineRef { return c.machines }}
			links, amb := s.links(c.guests)
			got := map[string]int64{}
			for ref, m := range links {
				got[ref] = m.ID
			}
			said := ""
			for _, a := range amb {
				said += fmt.Sprint(a.MachineID, " ", a.By, " ", a.Guests)
			}
			if fmt.Sprint(got) != c.want || said != c.amb {
				t.Fatalf("links %v, ambiguous %q; want %s, %q", got, said, c.want, c.amb)
			}
		})
	}
}

// macEnv has web, games and dns with their network cards, and a machine
// inside web that goes by another name.
func macEnv(t *testing.T) (*fakePVE, env, int64) {
	t.Helper()
	pve := newFakePVE(t)
	pve.configs = map[string]string{
		"pve1/qemu/100": `{"net0":"virtio=BC:24:11:00:00:01,bridge=vmbr0"}`,
		"pve1/qemu/101": `{"net0":"virtio=BC:24:11:00:00:02,bridge=vmbr0"}`,
		"pve2/lxc/200":  `{"net0":"name=eth0,bridge=vmbr0,hwaddr=BC:24:11:00:00:03"}`,
	}
	e := newEnv(t, pve, nil)
	mach, err := e.eng.Create(context.Background(), uptime.Config{Name: "docker", Type: "machine", Target: "7", MachineID: 7, Interval: 30, Retries: 3, RetryInterval: 20, Notify: true, System: true})
	if err != nil {
		t.Fatal(err)
	}
	e.svc.Machines = func() []MachineRef {
		return []MachineRef{{ID: 7, Name: "docker", Hostname: "docker", MonitorID: mach.ID, MACs: []string{macWeb}}}
	}
	return pve, e, mach.ID
}

func (f *fakePVE) configReads() (n int) {
	for _, p := range []string{"/nodes/pve1/qemu/100/config", "/nodes/pve1/qemu/101/config", "/nodes/pve2/lxc/200/config"} {
		n += f.count(p)
	}
	return n
}

func TestMachineIsLinkedByMACWithFewRequests(t *testing.T) {
	pve, e, mach := macEnv(t)
	ctx := context.Background()
	e.svc.Poll(ctx)
	if g := e.svc.View(ctx).Guests[0]; g.MachineID != 7 {
		t.Fatalf("not linked: %+v", g)
	}
	if v, _ := e.eng.View(mach); len(v.ParentIDs) != 3 {
		t.Fatalf("parents %v", v.ParentIDs)
	}
	for range 10 {
		e.clk.add(30 * time.Second)
		e.svc.Poll(ctx)
	}
	if n := pve.configReads(); n != 3 {
		t.Fatalf("%d requests for 3 guests in 11 reads", n)
	}
	e.clk.add(macsEvery)
	e.svc.Poll(ctx)
	if n := pve.configReads(); n != 6 {
		t.Fatalf("%d requests after %s, want 6", n, macsEvery)
	}
}

// Without an agent that reports a MAC address there is nothing to compare.
func TestNoMACsNoRequests(t *testing.T) {
	pve, e, mach := macEnv(t)
	e.svc.Machines = func() []MachineRef { return []MachineRef{{ID: 7, Name: "web", MonitorID: mach}} }
	e.svc.Poll(context.Background())
	if n := pve.configReads(); n != 0 {
		t.Fatalf("%d requests", n)
	}
	if g := e.svc.View(context.Background()).Guests[0]; g.MachineID != 7 {
		t.Fatalf("not linked by name: %+v", g)
	}
}

// Refused, the name links, and the guest is not asked for in every read.
func TestTokenThatCannotReadTheConfiguration(t *testing.T) {
	pve, e, mach := macEnv(t)
	pve.set(func(f *fakePVE) { f.configs = nil })
	e.svc.Machines = func() []MachineRef {
		return []MachineRef{{ID: 7, Name: "web", MonitorID: mach, MACs: []string{macWeb}}}
	}
	ctx := context.Background()
	for range 5 {
		e.svc.Poll(ctx)
		e.clk.add(30 * time.Second)
	}
	if n := pve.configReads(); n != 3 {
		t.Fatalf("%d requests, want one per guest", n)
	}
	inv := e.svc.View(ctx)
	if inv.State != "ok" || inv.Guests[0].MachineID != 7 {
		t.Fatalf("state %s, guest %+v", inv.State, inv.Guests[0])
	}
}

// After a restart with the guest's node offline, its cards cannot be read:
// the machine keeps the parents the link gave it.
func TestLinkSurvivesARestartWithTheNodeOffline(t *testing.T) {
	pve, e, mach := macEnv(t)
	ctx := context.Background()
	e.svc.Poll(ctx)
	before, _ := e.eng.View(mach)
	e.svc.cards = nil
	reads := pve.count("/nodes/pve1/qemu/100/config")
	e.poller(t, pve, 30*time.Second)(resourcesWith(t, [2]string{`"node":"pve1","status":"online"`, `"node":"pve1","status":"offline"`}))
	if n := pve.count("/nodes/pve1/qemu/100/config"); n != reads {
		t.Fatal("asked an offline node")
	}
	if v, _ := e.eng.View(mach); len(before.ParentIDs) != 3 || !slices.Equal(v.ParentIDs, before.ParentIDs) {
		t.Fatalf("parents %v, before %v", v.ParentIDs, before.ParentIDs)
	}
	// Back online, the guest has another card: now the link goes.
	pve.set(func(f *fakePVE) { f.configs["pve1/qemu/100"] = `{"net0":"virtio=BC:24:11:00:00:99"}` })
	e.poller(t, pve, 30*time.Second)(resourcesWith(t))
	if v, _ := e.eng.View(mach); len(v.ParentIDs) != 0 {
		t.Fatalf("stale link kept: %v", v.ParentIDs)
	}
}

type countSource struct {
	Source
	n   int
	err error
}

func (c *countSource) GuestMACs(context.Context, string, string) ([]string, error) {
	c.n++
	return []string{macOther}, c.err
}

func TestReadingsOfTheCardsAreSpreadOut(t *testing.T) {
	_, e, _ := macEnv(t)
	var guests []Guest
	for i := range 40 {
		guests = append(guests, Guest{Ref: fmt.Sprintf("qemu/%d", 100+i), Node: "pve1"})
	}
	nodes := []Node{{Name: "pve1", Status: "online"}}
	src := &countSource{}
	read := func() int { src.n = 0; e.svc.readMACs(context.Background(), src, nodes, guests); return src.n }
	if n := read(); n != 40 {
		t.Fatalf("first read: %d", n)
	}
	e.clk.add(macsEvery)
	for range 8 {
		if n := read(); n != macsPerRead {
			t.Fatalf("later read: %d", n)
		}
	}
	if n := read(); n != 0 {
		t.Fatalf("all read again, and %d more", n)
	}
	// A failure keeps what was known.
	src.err = errors.New("timeout")
	e.clk.add(macsEvery)
	read()
	if !slices.Equal(guests[0].macs, []string{macOther}) || !guests[0].macsKnown {
		t.Fatalf("forgot %+v", guests[0])
	}
}
