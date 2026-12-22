package httpapi

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/proxy"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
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
			Addrs: []agentproto.Addr{{Iface: "ens18", CIDR: "192.168.1.30/24"}}})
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
}
