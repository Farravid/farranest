package diagrams

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/homelab"
)

// house is a graph with the containers given as "machine/project/name" (no
// project: "machine//name"). Machines are numbered as they appear.
func house(ctrs ...string) *homelab.Graph {
	g := &homelab.Graph{}
	ids := map[string]int64{}
	for _, c := range ctrs {
		p := strings.SplitN(c, "/", 3)
		if ids[p[0]] == 0 {
			ids[p[0]] = int64(len(ids) + 1)
			mid := ids[p[0]]
			g.Nodes = append(g.Nodes, homelab.Node{ID: fmt.Sprintf("machine:%d", mid), Kind: "machine", Label: p[0], MachineID: &mid})
		}
		mid := ids[p[0]]
		g.Nodes = append(g.Nodes, homelab.Node{ID: fmt.Sprintf("ctr:%d:%s", mid, p[2]), Kind: "container", Label: p[2], MachineID: &mid,
			Props: map[string]any{"image": p[2] + ":1", "project": p[1]}})
	}
	return g
}

// route makes the container proxy publish host, which ends at the node to.
func route(g *homelab.Graph, proxy, host, to string) {
	g.Nodes = append(g.Nodes, homelab.Node{ID: "route:" + host, Kind: "route", Label: host})
	g.Edges = append(g.Edges, homelab.Edge{Kind: "proxies", From: proxy, To: "route:" + host}, homelab.Edge{Kind: "routes_to", From: "route:" + host, To: to})
}

// A frame with many nodes grows down, not past the readable width.
func TestBuildManyNodesInAFrame(t *testing.T) {
	for _, project := range []string{"", "big"} {
		for _, n := range []int{17, 25, 100} {
			ctrs := []string{"atlas//caddy"}
			for i := range n {
				ctrs = append(ctrs, fmt.Sprintf("atlas/%s/app%d", project, i))
			}
			g := house(ctrs...)
			route(g, "ctr:1:caddy", "a-long-service-name.home.example.com", "ctr:1:app0")
			for i := range n {
				route(g, "ctr:1:caddy", fmt.Sprintf("r%d.example.com", i), "machine:1")
			}
			for _, sp := range Build(From(g), "en", nil) {
				checkLayout(t, sp)
			}
		}
	}
}

// Without AI, a diagram archify refuses does not take the others with it, and
// the renderer is not kept busy with it.
func TestRulesPassKeepsTheOthersWhenOneFails(t *testing.T) {
	s, r := newService(t, demoGraph(t), nil)
	r.refuse["machine-atlas"] = 1 << 20
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	now := start
	s.Now = func() time.Time { return now }
	r.spend = func() { now = now.Add(10 * time.Second) }
	ctx := context.Background()
	run := func(d time.Duration) {
		for end := now.Add(d); now.Before(end); now = now.Add(time.Minute) {
			s.Step(ctx)
		}
	}
	run(6 * time.Hour)
	if n := len(r.calls()); n > 120 {
		t.Fatalf("rendered %d times in 6 hours", n)
	}
	ds, _ := s.Store.All(ctx)
	if len(ds) != 1 || ds[Overview].By != "rules" || len(Dangling(ds)) != 0 {
		t.Fatalf("stored %v, links to nothing %v", len(ds), Dangling(ds))
	}
	st := s.Store.State(ctx)
	if len(st.Failed) != 1 || st.Failed[0].Name != "machine-atlas" || st.Failed[0].Reason != "rejected" || st.Failed[0].Kept || st.Fingerprint != "" {
		t.Fatalf("failed %+v, fingerprint %q", st.Failed, st.Fingerprint)
	}
	r.refuse["machine-atlas"] = 0
	run(time.Hour)
	ds, _ = s.Store.All(ctx)
	if st := s.Store.State(ctx); len(ds) != 2 || len(st.Failed) != 0 || st.Fingerprint == "" || !strings.Contains(ds[Overview].IR, "machine-atlas.html") {
		t.Fatalf("not drawn once archify takes it: %d diagrams, failed %+v", len(ds), st.Failed)
	}
}
