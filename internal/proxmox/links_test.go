package proxmox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/settings"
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
	contested := func(m MachineRef) MachineRef { m.MACs, m.ContestedMACs = nil, m.MACs; return m }
	in := func(status string, g Guest) Guest { g.Status = status; return g }
	last := func(ref string) map[int64]savedLink { return map[int64]savedLink{7: {guest: ref}} }
	copied := g("qemu/101", "web-copy", macWeb)
	web, games := g("qemu/100", "web", macWeb), g("qemu/101", "games", macGames)
	for name, c := range map[string]struct {
		guests    []Guest
		machines  []MachineRef
		want, amb string
		saved     map[int64]savedLink
	}{
		"another name inside":            {[]Guest{web, games}, []MachineRef{m(7, "docker", "BC:24:11:00:00:01")}, "map[qemu/100:7]", "", nil},
		"the MAC beats the name":         {[]Guest{web, games}, []MachineRef{m(7, "games", macWeb)}, "map[qemu/100:7]", "", nil},
		"clone with its own MAC":         {[]Guest{web, g("qemu/101", "web", macGames)}, []MachineRef{m(7, "web", macWeb)}, "map[qemu/100:7]", "", nil},
		"copy with the same MAC":         {[]Guest{web, g("qemu/101", "web-copy", macWeb)}, []MachineRef{m(7, "docker", macWeb)}, "map[]", "7 mac [{qemu/100 web} {qemu/101 web-copy}]", nil},
		"the name tells the copy":        {[]Guest{web, g("qemu/101", "web-copy", macWeb)}, []MachineRef{m(7, "web", macWeb)}, "map[qemu/100:7]", "", nil},
		"original and copy with agents":  {[]Guest{web, g("qemu/101", "web-copy", macWeb)}, []MachineRef{m(7, "web", macWeb), m(8, "web-copy", macWeb)}, "map[qemu/100:7 qemu/101:8]", "", nil},
		"two machines, one guest":        {[]Guest{web}, []MachineRef{m(8, "b", macWeb), m(7, "a", macWeb)}, "map[]", "7 machines [{qemu/100 web}] b", nil},
		"two machines, one named":        {[]Guest{web}, []MachineRef{m(7, "a", macWeb), m(8, "web", macWeb)}, "map[qemu/100:8]", "", nil},
		"another reported it later":      {[]Guest{web, games}, []MachineRef{contested(m(7, "web", "BC:24:11:00:00:01")), m(8, "b", macWeb)}, "map[qemu/100:8]", "8 contested [{qemu/100 web}] web", nil},
		"two at once, and one later":     {[]Guest{web}, []MachineRef{m(7, "a", macWeb), m(8, "b", macWeb), contested(m(9, "c", macWeb))}, "map[]", "7 machines [{qemu/100 web}] b,c", nil},
		"its card and a contested one":   {[]Guest{g("qemu/100", "web", macWeb, macOther)}, []MachineRef{{ID: 7, Name: "a", MACs: []string{macWeb}, ContestedMACs: []string{macOther}}}, "map[qemu/100:7]", "", nil},
		"each has one card of the other": {[]Guest{g("qemu/100", "web", macWeb, macOther)}, []MachineRef{{ID: 7, Name: "a", MACs: []string{macWeb}, ContestedMACs: []string{macOther}}, {ID: 8, Name: "b", MACs: []string{macOther}, ContestedMACs: []string{macWeb}}}, "map[]", "7 machines [{qemu/100 web}] b", nil},
		"linked, and it reports another": {[]Guest{web, games}, []MachineRef{m(7, "a", macWeb), {ID: 8, Name: "b", MACs: []string{macGames}, ContestedMACs: []string{macWeb}}}, "map[qemu/100:7 qemu/101:8]", "7 contested [{qemu/100 web}] b", nil},
		"other cards, contested":         {[]Guest{web}, []MachineRef{contested(m(7, "web", macOther))}, "map[]", "7 cards [{qemu/100 web}]", nil},
		"its card, and the other left":   {[]Guest{web}, []MachineRef{contested(m(7, "web", macWeb))}, "map[qemu/100:7]", "", nil},
		"copies, and one reports later":  {[]Guest{web, copied}, []MachineRef{m(7, "a", macWeb), contested(m(8, "b", macWeb))}, "map[]", "7 mac [{qemu/100 web} {qemu/101 web-copy}]", nil},
		"bridge with its card's MAC":     {[]Guest{g("qemu/100", "web", macWeb, macOther)}, []MachineRef{m(7, "docker", macWeb, macWeb, macLocal, macOther)}, "map[qemu/100:7]", "", nil},
		"only a bridge's own MAC":        {[]Guest{web, games}, []MachineRef{m(7, "web", macLocal)}, "map[qemu/100:7]", "", nil},
		"a Proxmox node":                 {[]Guest{web, games}, []MachineRef{m(7, "pve1", macOther, macOther)}, "map[]", "", nil},
		"same name, other cards":         {[]Guest{web}, []MachineRef{m(7, "web", macOther)}, "map[]", "7 cards [{qemu/100 web}]", nil},
		"guest that cannot be read":      {[]Guest{g("qemu/100", "web"), games}, []MachineRef{m(7, "web", macWeb)}, "map[qemu/100:7]", "", nil},
		"agent without MACs":             {[]Guest{web, games}, []MachineRef{m(7, "web")}, "map[qemu/100:7]", "", nil},
		"a name whose guest is taken":    {[]Guest{web}, []MachineRef{m(7, "docker", macWeb), m(8, "web")}, "map[qemu/100:7]", "", nil},
		"same name, taken by its MAC":    {[]Guest{web}, []MachineRef{m(7, "docker", macWeb), m(8, "web", macOther)}, "map[qemu/100:7]", "", nil},
		"only the copy is running":       {[]Guest{in("stopped", web), in("running", copied)}, []MachineRef{m(7, "web", macWeb)}, "map[qemu/101:7]", "", nil},
		"only the original is running":   {[]Guest{in("running", web), in("stopped", copied)}, []MachineRef{m(7, "docker", macWeb)}, "map[qemu/100:7]", "", nil},
		"both are running":               {[]Guest{in("running", web), in("running", copied)}, []MachineRef{m(7, "docker", macWeb)}, "map[]", "7 mac [{qemu/100 web} {qemu/101 web-copy}]", last("qemu/100")},
		"both stopped, one was linked":   {[]Guest{in("stopped", web), in("stopped", copied)}, []MachineRef{m(7, "docker", macWeb)}, "map[qemu/101:7]", "", last("qemu/101")},
		"one of two with agents stops":   {[]Guest{in("running", web), in("stopped", copied)}, []MachineRef{m(7, "web", macWeb), m(8, "web-copy", macWeb)}, "map[qemu/100:7 qemu/101:8]", "", nil},
		"cards not read, once linked":    {[]Guest{g("qemu/100", "web"), g("qemu/101", "docker")}, []MachineRef{m(7, "docker", macWeb)}, "map[qemu/100:7]", "", last("qemu/100")},
		"several names":                  {[]Guest{g("qemu/100", "web"), g("qemu/101", "web")}, []MachineRef{m(7, "web", macWeb)}, "map[]", "7 name [{qemu/100 web} {qemu/101 web}]", nil},
	} {
		t.Run(name, func(t *testing.T) {
			s := &Service{Machines: func() []MachineRef { return c.machines }}
			links, amb := s.links(c.guests, c.saved)
			got := map[string]int64{}
			for ref, m := range links {
				got[ref] = m.ID
			}
			said := ""
			for _, a := range amb {
				said += strings.TrimSpace(fmt.Sprint(a.MachineID, " ", a.By, " ", a.Guests, " ", strings.Join(a.Others, ",")))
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

// slowSource answers about a guest after its node's delay, or when time is up.
type slowSource struct {
	Source
	delay map[string]time.Duration
	asked map[string]int // by node
}

func (c *slowSource) GuestMACs(ctx context.Context, node, _ string) ([]string, error) {
	c.asked[node]++
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(c.delay[node]):
		return []string{macOther}, nil
	}
}

func slowService() *Service {
	return &Service{Log: slog.New(slog.DiscardHandler), Machines: func() []MachineRef { return []MachineRef{{ID: 7, MACs: []string{macWeb}}} }}
}

func known(guests []Guest) (n int) {
	for _, g := range guests {
		if g.macsKnown {
			n++
		}
	}
	return n
}

// A node that hangs costs one request per read: the guests of the others are
// read, and its own as soon as it answers, not ten minutes later.
func TestHungNodeDoesNotHoldBackTheRest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := slowService()
		var guests []Guest
		for i := range 20 {
			guests = append(guests, Guest{Ref: fmt.Sprintf("qemu/%d", 100+i), Node: "pve1"})
		}
		for i := range 8 {
			guests = append(guests, Guest{Ref: fmt.Sprintf("lxc/%d", 200+i), Node: "pve2"})
		}
		nodes := []Node{{Name: "pve1", Status: "online"}, {Name: "pve2", Status: "online"}}
		src := &slowSource{delay: map[string]time.Duration{"pve1": time.Hour}, asked: map[string]int{}}
		read := func() time.Duration {
			for i := range guests {
				guests[i].macs, guests[i].macsKnown = nil, false
			}
			start := time.Now()
			s.readMACs(t.Context(), src, nodes, guests)
			return time.Since(start)
		}
		if took := read(); took != macTimeout || known(guests) != 8 || src.asked["pve1"] != 1 {
			t.Fatalf("took %s, knows %d guests, asked the hung node %d times", took, known(guests), src.asked["pve1"])
		}
		// The others are still read again while it hangs.
		time.Sleep(macsEvery)
		for range 4 {
			read()
			time.Sleep(30 * time.Second)
		}
		if src.asked["pve2"] != 16 {
			t.Fatalf("asked pve2 %d times, want 16", src.asked["pve2"])
		}
		src.delay = nil
		time.Sleep(macsRetry)
		for range 2 {
			read()
			time.Sleep(30 * time.Second)
		}
		if n := known(guests); n != 28 {
			t.Fatalf("knows %d of 28 a minute after the node answers", n)
		}
	})
}

// All the requests of a read share ten seconds, and the guest that uses them
// up is the first of the next read.
func TestReadingTheCardsHasALimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := slowService()
		var guests []Guest
		for i := range 5 {
			guests = append(guests, Guest{Ref: fmt.Sprintf("qemu/%d", 100+i), Node: "pve1"})
		}
		nodes := []Node{{Name: "pve1", Status: "online"}}
		src := &slowSource{delay: map[string]time.Duration{"pve1": 2800 * time.Millisecond}, asked: map[string]int{}}
		start := time.Now()
		s.readMACs(t.Context(), src, nodes, guests)
		if took := time.Since(start); took != 10*time.Second || known(guests) != 3 {
			t.Fatalf("took %s, knows %d guests", took, known(guests))
		}
		s.readMACs(t.Context(), src, nodes, guests)
		if n := known(guests); n != 5 {
			t.Fatalf("the next read knows %d of 5", n)
		}
	})
}

// Only 403 is an answer about the guest: after a restart, a machine keeps
// its parents while Proxmox fails, with any other name.
func TestServerErrorsAreNotAnAnswer(t *testing.T) {
	for _, status := range []int{500, 595, 596} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			pve, e, mach := macEnv(t)
			ctx := context.Background()
			e.svc.Poll(ctx)
			// As saved before links remembered their guest.
			e.svc.DB.Exec(`UPDATE proxmox_links SET guest=''`)
			e.svc.cards = nil
			pve.set(func(f *fakePVE) { f.configStatus = status })
			e.clk.add(30 * time.Second)
			e.svc.Poll(ctx)
			if v, _ := e.eng.View(mach); len(v.ParentIDs) != 3 {
				t.Fatalf("parents %v", v.ParentIDs)
			}
			pve.set(func(f *fakePVE) { f.configStatus = 0 })
			e.clk.add(macsRetry)
			e.svc.Poll(ctx)
			if g := e.svc.View(ctx).Guests[0]; g.MachineID != 7 {
				t.Fatalf("not linked a minute later: %+v", g)
			}
		})
	}
}

// After a restart, with network cards still to read, the name of another
// guest does not take away the parents the MAC address gave.
func TestNameDoesNotReplaceASavedLink(t *testing.T) {
	pve, e, mach := macEnv(t)
	ctx := context.Background()
	refs := e.svc.Machines()
	refs[0].Name = "games"
	e.svc.Machines = func() []MachineRef { return refs }
	e.svc.Poll(ctx)
	before, _ := e.eng.View(mach)
	if web := e.monitors()["qemu/100"].ID; !slices.Contains(before.ParentIDs, web) {
		t.Fatalf("parents %v, without web (%d)", before.ParentIDs, web)
	}
	for _, guest := range []string{"qemu/100", ""} { // "": saved before links remembered it
		e.svc.DB.Exec(`UPDATE proxmox_links SET guest=?`, guest)
		e.svc.cards = nil
		pve.set(func(f *fakePVE) { f.configStatus = 500 })
		e.clk.add(30 * time.Second)
		e.svc.Poll(ctx)
		if v, _ := e.eng.View(mach); !slices.Equal(v.ParentIDs, before.ParentIDs) {
			t.Fatalf("saved guest %q: parents %v, before %v", guest, v.ParentIDs, before.ParentIDs)
		}
	}
}

// After a restart with Proxmox down, nothing is known of any guest.
func TestLinkSurvivesARestartWithProxmoxDown(t *testing.T) {
	pve, e, mach := macEnv(t)
	ctx := context.Background()
	e.svc.Poll(ctx)
	pve.set(func(f *fakePVE) { f.down = true })
	again := &Service{DB: e.svc.DB, Settings: e.svc.Settings, Out: e.svc.Out, Engine: e.eng, Log: e.svc.Log, Now: e.clk.now, Machines: e.svc.Machines}
	again.Poll(ctx)
	if v, _ := e.eng.View(mach); len(v.ParentIDs) != 3 {
		t.Fatalf("parents %v", v.ParentIDs)
	}
}

// Another registration or name under a VMID may be another guest: its cards
// are read at once.
func TestCardsAreReadAgainForAnotherGuest(t *testing.T) {
	pve, e, _ := macEnv(t)
	poll := e.poller(t, pve, 30*time.Second)
	reads := func(body string) int {
		n := pve.count("/nodes/pve1/qemu/100/config")
		poll(body)
		return pve.count("/nodes/pve1/qemu/100/config") - n
	}
	first := [2]string{`"vmid":100,`, `"vmid":100,"rtime":1700000000000,`}
	reads(resourcesWith(t, first))
	if n := reads(resourcesWith(t, first)); n != 0 {
		t.Fatalf("same guest: %d reads", n)
	}
	if n := reads(resourcesWith(t, [2]string{`"vmid":100,`, `"vmid":100,"rtime":1800000000000,`})); n != 1 {
		t.Fatalf("another registration: %d reads", n)
	}
	if n := reads(resourcesWith(t, [2]string{`"vmid":100,"name":"web"`, `"vmid":100,"rtime":1800000000000,"name":"mail"`})); n != 1 {
		t.Fatalf("another name: %d reads", n)
	}
}

// Another connection may be another cluster: its guests' cards are read anew.
func TestAnotherConnectionForgetsTheCards(t *testing.T) {
	pve, e, _ := macEnv(t)
	ctx := context.Background()
	e.svc.Poll(ctx)
	e.svc.Settings.Update(ctx, func(a *settings.All) error { a.Proxmox.URL += "/"; return nil })
	e.svc.Poll(ctx)
	if n := pve.configReads(); n != 6 {
		t.Fatalf("%d requests, want 6: three with each connection", n)
	}
}

// A VMID given to another guest does not keep the old one's machine, not
// even while its cards cannot be read.
func TestReusedVMIDDropsTheSavedLink(t *testing.T) {
	pve, e, _ := macEnv(t)
	poll := e.poller(t, pve, 30*time.Second)
	poll(resourcesWith(t, [2]string{`"vmid":100,`, `"vmid":100,"rtime":1700000000000,`}))
	if g := e.svc.View(context.Background()).Guests[0]; g.MachineID != 7 {
		t.Fatalf("not linked: %+v", g)
	}
	pve.set(func(f *fakePVE) { f.configStatus = 500 })
	poll(resourcesWith(t, [2]string{`"vmid":100,`, `"vmid":100,"rtime":1800000000000,`}))
	if g := e.svc.View(context.Background()).Guests[0]; g.MachineID != 0 {
		t.Fatalf("the new guest has the old one's machine: %+v", g)
	}
}

// An old machine marked as switched off now and then, with the address of one
// that is always on, does not hide that the guest stopped.
func TestAMarkedMachineDoesNotSilenceAnother(t *testing.T) {
	pve, e, mach := macEnv(t)
	prod := MachineRef{ID: 7, Name: "docker", MonitorID: mach, Power: "always", MACs: []string{macWeb}}
	old := MachineRef{ID: 8, Name: "old", Power: "intermittent", PowerSet: true, MACs: []string{macWeb}}
	stopped := resourcesWith(t, [2]string{`"name":"web","status":"running"`, `"name":"web","status":"stopped"`})
	poll := e.poller(t, pve, 30*time.Second)
	for _, ms := range [][]MachineRef{{prod, old}, {old, prod}} {
		e.svc.Machines = func() []MachineRef { return ms }
		poll("")
		web := poll(stopped)["qemu/100"]
		if o := e.svc.Observe(web.Config); o.Outcome != uptime.OutcomeFail || len(followedLog(t, e)) != 0 {
			t.Fatalf("%s first: %v (%s), audit %v", ms[0].Name, o.Outcome, o.Message, followedLog(t, e))
		}
	}
}

// The only address machines report is one another machine held: it still says
// that a machine is not the guest with its name.
func TestContestedCardIsComparedToo(t *testing.T) {
	_, e, _ := macEnv(t)
	e.svc.Machines = func() []MachineRef {
		return []MachineRef{{ID: 7, Name: "web", ContestedMACs: []string{macOther}}}
	}
	e.svc.Poll(context.Background())
	if g := e.svc.View(context.Background()).Guests[0]; g.MachineID != 0 {
		t.Fatalf("linked by name to %q, whose card is another", g.MachineName)
	}
}

// The same through the fleet, which gives an address only to the machine that
// reported it first: whichever it was, the guest that stopped is a failure.
func TestAMarkedMachineThatReportedFirstDoesNotSilenceAnother(t *testing.T) {
	for _, order := range [][]string{{"prod", "old"}, {"old", "prod"}, {"old"}, {"games", "old"}} {
		t.Run(strings.Join(order, " then "), func(t *testing.T) {
			pve, e, _ := macEnv(t)
			ctx := context.Background()
			f := &fleet.Fleet{DB: e.svc.DB, Hub: events.NewHub(), Audit: e.svc.Audit, Engine: e.eng, Box: testBox(), Log: e.svc.Log}
			if err := f.Start(ctx); err != nil {
				t.Fatal(err)
			}
			for i, name := range order {
				id, err := f.PutDemoMachine(ctx, fleet.DemoMachine{Name: name, OS: "linux", Approval: "approved", Power: "always", Fingerprint: name, LastSeen: time.Now()})
				if err != nil {
					t.Fatal(err)
				}
				if power := "intermittent"; name == "old" {
					if _, _, err := f.Patch(ctx, id, nil, &power); err != nil {
						t.Fatal(err)
					}
				}
				a := agentproto.Addr{Iface: "eth0", CIDR: fmt.Sprintf("192.0.2.%d/24", 10+i), MAC: macWeb}
				if name == "games" { // the IP of the other one, on its own card
					a.CIDR, a.MAC = "192.0.2.11/24", macGames
				}
				f.SetAddrs(ctx, id, []agentproto.Addr{a}, "")
			}
			e.svc.Machines = func() (out []MachineRef) {
				for _, m := range f.Named() {
					if len(m.MACs)+len(m.ContestedMACs) > 0 {
						out = append(out, MachineRef{ID: m.ID, Name: m.Name, MonitorID: m.MonitorID, Power: m.Power, PowerSet: m.PowerSet, MACs: m.MACs, ContestedMACs: m.ContestedMACs})
					}
				}
				return out
			}
			poll := e.poller(t, pve, 30*time.Second)
			poll("")
			web := poll(resourcesWith(t, [2]string{`"name":"web","status":"running"`, `"name":"web","status":"stopped"`}))["qemu/100"]
			want, log, first := uptime.OutcomeFail, 0, order[0]
			alone := len(order) == 1 || first == "games"
			if alone { // no other has its card: the guest does follow it
				first = "old"
				want, log = uptime.OutcomeHostOff, 1
			}
			if o := e.svc.Observe(web.Config); o.Outcome != want || len(followedLog(t, e)) != log {
				t.Fatalf("%v (%s), audit %v", o.Outcome, o.Message, followedLog(t, e))
			}
			inv := e.svc.View(ctx)
			if g := inv.Guests[0]; g.MachineName != first {
				t.Fatalf("linked to %q, and %q reported the address first", g.MachineName, first)
			}
			// Settings says why the guest doesn't follow the marked one.
			said := ""
			for _, a := range inv.Ambiguous {
				said += a.By + " " + a.MachineName + " " + strings.Join(a.Others, ",")
			}
			if want := "contested " + strings.Join(order, " "); !alone && said != want || alone && said != "" {
				t.Fatalf("Settings says %q", said)
			}
		})
	}
}

// A guest nobody chose the power of follows its machine, if the MAC address
// links them.
func TestGuestFollowsItsMachinesPower(t *testing.T) {
	pve, e, mach := macEnv(t)
	ctx := context.Background()
	ref := MachineRef{ID: 7, Name: "docker", MonitorID: mach, Power: "intermittent", MACs: []string{macWeb}}
	e.svc.Machines = func() []MachineRef { return []MachineRef{ref} }
	poll := e.poller(t, pve, 30*time.Second)
	poll("")
	stopped := resourcesWith(t, [2]string{`"name":"web","status":"running"`, `"name":"web","status":"stopped"`})
	check := func(when string, want uptime.Outcome, power string, inherited bool) {
		t.Helper()
		web := poll(stopped)["qemu/100"]
		g := e.svc.View(ctx).Guests[0]
		if o := e.svc.Observe(web.Config); o.Outcome != want || g.Power != power || g.PowerInherited != inherited {
			t.Fatalf("%s: %v (%s), power %s, inherited %v", when, o.Outcome, o.Message, g.Power, g.PowerInherited)
		}
	}
	// The agent chooses its MAC address and its power: its word is not enough.
	check("only the agent says so", uptime.OutcomeFail, "always", false)
	if g := e.svc.View(ctx).Guests[0]; g.PowerMachine != "docker" || len(followedLog(t, e)) != 0 {
		t.Fatalf("machine %q, audit %v", g.PowerMachine, followedLog(t, e))
	}

	ref.PowerSet = true
	check("machine switched off now and then", uptime.OutcomeHostOff, "intermittent", true)
	check("still", uptime.OutcomeHostOff, "intermittent", true)
	if l := followedLog(t, e); len(l) != 1 || !strings.Contains(l[0], "qemu/100 (web)") || !strings.Contains(l[0], "“docker”") {
		t.Fatalf("audit: %q", l)
	}

	// After a restart, its cards cannot be read.
	e.svc.cards = nil
	pve.set(func(f *fakePVE) { f.configStatus = 500 })
	check("cards not read", uptime.OutcomeHostOff, "intermittent", true)
	pve.set(func(f *fakePVE) { f.configStatus = 0 })
	e.clk.add(macsRetry)

	ref.Power = "always"
	check("machine always on", uptime.OutcomeFail, "always", false)

	// The name alone: any agent can choose it.
	ref.Power, ref.Name, ref.MACs = "intermittent", "web", nil
	check("linked by name", uptime.OutcomeFail, "always", false)

	ref.Name, ref.MACs = "docker", []string{macWeb}
	if _, err := e.svc.SetPower(ctx, "qemu/100", "always"); err != nil {
		t.Fatal(err)
	}
	check("a person chose always", uptime.OutcomeFail, "always", false)
}

func followedLog(t *testing.T, e env) (out []string) {
	t.Helper()
	l, err := e.svc.Audit.List(context.Background(), 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range l {
		if r.Action == "proxmox.power_follow" {
			out = append(out, r.Summary)
		}
	}
	return out
}

// Starting a copy moves the link to it: the original, now stopped, still
// follows the machine, also with both stopped and after a restart.
func TestCopiesFollowTheMachinesPowerToo(t *testing.T) {
	pve, e, mach := macEnv(t)
	pve.configs["pve1/qemu/101"] = pve.configs["pve1/qemu/100"]
	e.svc.Machines = func() []MachineRef {
		return []MachineRef{{ID: 7, Name: "docker", MonitorID: mach, Power: "intermittent", PowerSet: true, MACs: []string{macWeb}}}
	}
	poll := e.poller(t, pve, 30*time.Second)
	status := func(web, copy string) string {
		return resourcesWith(t, [2]string{`"name":"web","status":"running"`, `"name":"web","status":"` + web + `"`},
			[2]string{`"name":"games","status":"stopped"`, `"name":"games","status":"` + copy + `"`})
	}
	check := func(when, web, copy, linked string) {
		t.Helper()
		mons := poll(status(web, copy))
		for _, g := range e.svc.View(context.Background()).Guests {
			if g.Ref != "qemu/100" && g.Ref != "qemu/101" {
				continue
			}
			o := e.svc.Observe(mons[g.Ref].Config)
			if want := map[string]uptime.Outcome{"running": uptime.OutcomeOK, "stopped": uptime.OutcomeHostOff}[g.Status]; o.Outcome != want || !g.PowerInherited || g.PowerMachine != "docker" {
				t.Errorf("%s: %s is %v (%s), inherited %v from %q", when, g.Ref, o.Outcome, o.Message, g.PowerInherited, g.PowerMachine)
			}
			if (g.MachineID == 7) != (g.Ref == linked) {
				t.Errorf("%s: %s linked to machine %d", when, g.Ref, g.MachineID)
			}
		}
	}
	check("both running", "running", "running", "")
	check("the copy running", "stopped", "running", "qemu/101")
	check("both stopped", "stopped", "stopped", "qemu/101")
	check("both running again", "running", "running", "")
	check("both stopped at once", "stopped", "stopped", "")
	check("the copy running again", "stopped", "running", "qemu/101")

	e.svc.cards = nil // a restart, with the cards unreadable
	pve.set(func(f *fakePVE) { f.configStatus = 500 })
	check("cards not read", "stopped", "running", "qemu/101")
}

func TestFollowedMachine(t *testing.T) {
	ms := []MachineRef{
		{ID: 1, Power: "intermittent", MACs: []string{"a"}},
		{ID: 2, Power: "intermittent", PowerSet: true, MACs: []string{"a"}},
		{ID: 3, Power: "intermittent", PowerSet: true, MACs: []string{"a"}},
		{ID: 4, Power: "always", PowerSet: true, MACs: []string{"b"}},
		{ID: 5, Power: "intermittent", PowerSet: true, MACs: []string{"d"}},
		{ID: 6, Power: "always", MACs: []string{"d"}},
		{ID: 7, Power: "intermittent", PowerSet: true, MACs: []string{"e"}},
		{ID: 8, Power: "intermittent", PowerSet: true, ContestedMACs: []string{"e", "f"}},
	}
	for _, c := range []struct {
		name   string
		g      Guest
		from   int64
		want   int64
		marked bool
	}{
		{"a person's word first", Guest{macs: []string{"a"}, macsKnown: true}, 0, 2, true},
		{"the one it follows already", Guest{macs: []string{"a"}, macsKnown: true}, 3, 3, true},
		{"always on", Guest{macs: []string{"b"}, macsKnown: true}, 4, 0, false},
		{"another machine with the address is always on", Guest{macs: []string{"d"}, macsKnown: true}, 5, 0, false},
		{"address not read", Guest{}, 3, 3, true},
		{"the one that had it first", Guest{macs: []string{"e"}, macsKnown: true}, 8, 7, true},
		{"only a contested address", Guest{macs: []string{"f"}, macsKnown: true}, 8, 0, false},
		{"another address now", Guest{macs: []string{"c"}, macsKnown: true}, 3, 0, false},
		{"never followed any", Guest{}, 0, 0, false},
	} {
		if m, marked := followed(c.g, c.from, ms); m.ID != c.want || marked != c.marked {
			t.Errorf("%s: machine %d, marked %v", c.name, m.ID, marked)
		}
	}
}

// hangSource never answers about a path; it keeps the time it was given.
type hangSource struct {
	Source
	left []time.Duration
}

func (h *hangSource) Permissions(ctx context.Context, path string) (map[string]map[string]Flag, error) {
	if path == "" {
		return h.Source.Permissions(ctx, path)
	}
	at, _ := ctx.Deadline()
	h.left = append(h.left, time.Until(at))
	return nil, context.DeadlineExceeded
}

// Asking about the missing guests has ten seconds in all, of the pass's thirty.
func TestAskingAboutMissingGuestsHasALimit(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	var src *hangSource
	e.svc.NewSource = func(c settings.Proxmox, secret string) (Source, error) {
		real, err := NewClient(c, secret, e.out)
		src = &hangSource{Source: real}
		return src, err
	}
	poll := e.poller(t, pve, forgetAfter/2)
	poll("")
	for range forgetReads {
		poll(noGuests(t))
	}
	if len(src.left) == 0 || slices.Max(src.left) > 10*time.Second {
		t.Fatalf("time given: %v", src.left)
	}
}
