package httpapi

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/proxy"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/uptime"
)

// A route to another machine with an agent (llm → orion by IP) depends on
// that machine's monitor: switched off, its service is off, not down. Checks
// made before this rule get the parent on the next pass.
func TestRouteToMachineDependsOnIt(t *testing.T) {
	dir := t.TempDir()
	caddyfile := filepath.Join(dir, "Caddyfile")
	os.WriteFile(caddyfile, []byte(`
llm.home.arpa {
	reverse_proxy http://192.168.1.30:8000
}
git.home.arpa {
	reverse_proxy http://192.168.1.200:3000
}
`), 0o644)
	var orion int64
	orionAddr := agentproto.Addr{Iface: "ens18", CIDR: "192.168.1.30/24"}
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		s.Review = review.New(s.Store.DB, s.Hub)
		f := &fleet.Fleet{DB: s.Store.DB, Hub: s.Hub, Audit: s.Audit, Review: s.Review, Engine: s.Engine, Box: mustBox(), Log: s.Log, Host: &hubHost{}}
		if err := f.Start(ctx); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 100 && len(f.Containers(0)) == 0; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		id, err := f.PutDemoMachine(ctx, fleet.DemoMachine{Name: "orion", Hostname: "llm-host", OS: "linux", Approval: "approved", Power: "intermittent",
			Addrs: []agentproto.Addr{orionAddr}})
		if err != nil {
			t.Fatal(err)
		}
		orion = id
		s.Fleet = f
		s.Settings.Update(ctx, func(a *settings.All) error {
			a.General.PublicURL = "https://farranest.home.arpa"
			a.Discovery.Proxies = []settings.ProxyConf{{Kind: string(proxy.Caddyfile), Enabled: true, Endpoint: caddyfile}}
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
	machineMon := func() int64 {
		for _, v := range c.srv.Engine.Views() {
			if v.Type == "machine" && v.MachineID == orion {
				return v.ID
			}
		}
		t.Fatal("orion has no monitor")
		return 0
	}

	pass()
	_, mons := serviceMonitors(c, "LLM")
	if !slices.Equal(mons["http"].ParentIDs, []int64{machineMon()}) {
		t.Fatalf("a new check depends on its machine: %+v", mons["http"])
	}
	if _, git := serviceMonitors(c, "Git"); len(git["http"].ParentIDs) != 0 {
		t.Fatalf("no machine with an agent behind git: %+v", git["http"])
	}

	// A check made before this rule.
	cfg := mons["http"].Config
	cfg.ParentIDs = nil
	if _, err := c.srv.Engine.Update(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	pass()
	if _, mons = serviceMonitors(c, "LLM"); !slices.Equal(mons["http"].ParentIDs, []int64{machineMon()}) {
		t.Fatalf("an old check gets the parent: %+v", mons["http"])
	}

	// The address turns out to be another machine's: the parent follows it, and
	// goes when it is no one's.
	first := machineMon()
	sirius, err := c.srv.Fleet.PutDemoMachine(ctx, fleet.DemoMachine{Name: "sirius", OS: "linux", Approval: "approved", Power: "always", LastSeen: time.Now(),
		Addrs: []agentproto.Addr{orionAddr}})
	if err != nil {
		t.Fatal(err)
	}
	pass()
	_, mons = serviceMonitors(c, "LLM")
	if p := mons["http"].ParentIDs; len(p) != 1 || p[0] == first {
		t.Fatalf("the check depends on %v, not on the machine that has the address now", p)
	}
	c.srv.Fleet.SetAddrs(ctx, sirius, nil, "")
	c.srv.Fleet.SetAddrs(ctx, orion, nil, "")
	pass()
	if _, mons = serviceMonitors(c, "LLM"); len(mons["http"].ParentIDs) != 0 {
		t.Fatalf("depends on %v, and no machine has the address", mons["http"].ParentIDs)
	}
	c.srv.Fleet.SetAddrs(ctx, orion, []agentproto.Addr{orionAddr}, "")
	pass()
	_, mons = serviceMonitors(c, "LLM")
	if !slices.Equal(mons["http"].ParentIDs, []int64{first}) {
		t.Fatalf("depends on %v, want %d", mons["http"].ParentIDs, first)
	}

	// Switched off, its last report without the address and nobody else with it.
	c.srv.Fleet.SetAddrs(ctx, orion, nil, "")
	pass()
	if _, mons = serviceMonitors(c, "LLM"); !slices.Equal(mons["http"].ParentIDs, []int64{first}) {
		t.Fatalf("depends on %v, and orion is only off", mons["http"].ParentIDs)
	}
	c.srv.Fleet.SetAddrs(ctx, orion, []agentproto.Addr{orionAddr}, "")

	// The record of the same machine before its agent was reinstalled, both off.
	old, err := c.srv.Fleet.PutDemoMachine(ctx, fleet.DemoMachine{Name: "orion-old", OS: "linux", Approval: "approved", Power: "intermittent", LastSeen: time.Now().Add(-time.Hour),
		Addrs: []agentproto.Addr{orionAddr}})
	if err != nil {
		t.Fatal(err)
	}
	pass()
	if _, mons = serviceMonitors(c, "LLM"); len(mons["http"].ParentIDs) != 1 {
		t.Fatalf("depends on %v with two records of a machine that is off", mons["http"].ParentIDs)
	}
	c.srv.Fleet.SetAddrs(ctx, old, nil, "")

	// The route goes by name now, which doesn't say that the machine changed.
	sm, _ := c.srv.Fleet.MachineMonitorAt(ctx, "192.168.1.31")
	if sm != 0 {
		t.Fatal("nobody has that address yet")
	}
	c.srv.Fleet.SetAddrs(ctx, sirius, []agentproto.Addr{{Iface: "eth0", CIDR: "192.168.1.31/24"}}, "")
	sm, _ = c.srv.Fleet.MachineMonitorAt(ctx, "192.168.1.31")
	cfg = mons["http"].Config
	cfg.ParentIDs = []int64{sm}
	if _, err := c.srv.Engine.Update(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	byIP, _ := os.ReadFile(caddyfile)
	os.WriteFile(caddyfile, []byte(strings.Replace(string(byIP), "192.168.1.30", "sirius.home.arpa", 1)), 0o644)
	pass()
	if _, mons = serviceMonitors(c, "LLM"); !slices.Equal(mons["http"].ParentIDs, []int64{sm}) {
		t.Fatalf("a route by name depends on %v, want %d", mons["http"].ParentIDs, sm)
	}
	os.WriteFile(caddyfile, byIP, 0o644)
	pass()
	if _, mons = serviceMonitors(c, "LLM"); !slices.Equal(mons["http"].ParentIDs, []int64{first}) {
		t.Fatalf("by IP again, depends on %v, want %d", mons["http"].ParentIDs, first)
	}

	// Two machines that are on report the address: the check stops depending
	// on orion, or switching it off would silence what the other one serves.
	for _, name := range []string{"altair", "vega"} {
		if _, err := c.srv.Fleet.PutDemoMachine(ctx, fleet.DemoMachine{Name: name, OS: "linux", Approval: "approved", Power: "always", LastSeen: time.Now(),
			Addrs: []agentproto.Addr{{Iface: "eth0", CIDR: "192.168.1.30/24"}}}); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	if _, mons = serviceMonitors(c, "LLM"); len(mons["http"].ParentIDs) != 0 {
		t.Fatalf("the check of a disputed address still depends on %v", mons["http"].ParentIDs)
	}

	// A parent that is not a machine, more than one, or one a person set: none
	// is Farranest's to change.
	other, err := c.srv.Engine.Create(ctx, uptime.Config{Name: "disk", Type: "tcp", Target: "192.0.2.1:80", Interval: 60, Timeout: 5})
	if err != nil {
		t.Fatal(err)
	}
	keeps := func(why string, parents ...int64) {
		t.Helper()
		cfg := mons["http"].Config
		cfg.ParentIDs = parents
		if _, err := c.srv.Engine.Update(ctx, cfg); err != nil {
			t.Fatal(err)
		}
		pass()
		if _, m := serviceMonitors(c, "LLM"); !slices.Equal(m["http"].ParentIDs, parents) {
			t.Fatalf("%s: depends on %v, want %v", why, m["http"].ParentIDs, parents)
		}
	}
	keeps("not a machine", other.ID)
	keeps("two parents", first, other.ID)
	c.srv.Audit.Record(ctx, "user", "monitor.update", fmt.Sprintf("monitor:%d", mons["http"].ID), "edited", nil)
	keeps("set by a person", first)
}
