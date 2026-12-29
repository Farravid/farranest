package diagrams

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/homelab"
	"github.com/farravid/farranest/internal/perfiles"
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

// Names that give the same id (a lone container called like a project, or two
// that differ in case or punctuation) are still different nodes.
func TestBuildUniqueIDs(t *testing.T) {
	g := house("nas//whoami", "nas/whoami/whoami-app-1", "nas//Plex", "nas//plex", "nas/web/web.app", "nas/web/web_app")
	g.Edges = append(g.Edges, homelab.Edge{Kind: "depends_on", From: "ctr:1:Plex", To: "ctr:1:plex"})
	for _, sp := range Build(From(g), "en", nil) {
		var a arch
		json.Unmarshal(sp.IR, &a)
		seen := map[string]bool{}
		for _, c := range a.Components {
			if seen[c.ID] {
				t.Errorf("%s: two nodes with the id %s", sp.Name, c.ID)
			}
			seen[c.ID] = true
		}
		for _, k := range a.Connections {
			if k.From == k.To {
				t.Errorf("%s: %s is joined to itself", sp.Name, k.From)
			}
		}
		if id := map[string]string{Overview: "g_nas_whoami", "machine-nas": "c_whoami"}[sp.Name]; !seen[id] {
			t.Errorf("%s: the id %s changed", sp.Name, id)
		}
		checkLayout(t, sp)
	}
}

// Past the machines that have a diagram, nothing links to one.
func TestNoLinksToMachinesWithoutDiagram(t *testing.T) {
	var ctrs []string
	for i := range 9 {
		ctrs = append(ctrs, fmt.Sprintf("lxc%d//app%d", i, i))
	}
	g := house(append(ctrs, "traefik//traefik")...)
	route(g, "ctr:10:traefik", "app.example.com", "ctr:1:app0")
	all := map[string]Diagram{}
	for _, sp := range Build(From(g), "en", nil) {
		all[sp.Name] = Diagram{Name: sp.Name, Type: sp.Type, IR: string(sp.IR)}
	}
	if d := Dangling(all); len(all) != MaxDiagrams || len(d) > 0 {
		t.Fatalf("%d diagrams, %v", len(all), d)
	}
	for _, m := range Summarize(g).Machines {
		if _, ok := all[m.Diagram]; ok != (m.Name != "traefik") || !ok && m.Diagram != "" {
			t.Errorf("%s opens %q", m.Name, m.Diagram)
		}
	}
}

func relabel(g *homelab.Graph, id, label string) {
	for i := range g.Nodes {
		if g.Nodes[i].ID == id {
			g.Nodes[i].Label = label
		}
	}
}

// drawEditable is a model that delivers what the rules draw from g's facts of
// each diagram of the rules it may edit.
func drawEditable(g *homelab.Graph) func(perfiles.Call, int) string {
	return func(c perfiles.Call, _ int) string {
		if c.Mode != "regenerate" {
			return `{"ok": true}`
		}
		var ds []string
		for _, sp := range Build(From(g), "en", nil) {
			if strings.Contains(c.User, "\n- "+sp.Name+": ") {
				ds = append(ds, fmt.Sprintf(`{"name":%q,"type":"architecture","ir":%s}`, sp.Name, sp.IR))
			}
		}
		return `{"diagrams":[` + strings.Join(ds, ",") + `]}`
	}
}

// Renaming the proxy's machine, which gives its diagram another name, redraws
// the diagrams that link to the old one, with AI and without.
func TestRenamedMachineRedrawsWhatLinksToIt(t *testing.T) {
	for _, ai := range []bool{false, true} {
		g := house("edge//caddy", "nas//jellyfin")
		route(g, "ctr:1:caddy", "tv.example.com", "ctr:2:jellyfin")
		var model *fakeModel
		if ai {
			model = &fakeModel{reply: drawEditable(g)}
		}
		s, _ := newService(t, g, model)
		ctx := context.Background()
		if err := s.Regenerate(ctx, Options{Scope: "auto"}); err != nil {
			t.Fatal(err)
		}
		relabel(g, "machine:1", "gateway")
		if err := s.Regenerate(ctx, Options{Scope: "auto"}); err != nil {
			t.Fatalf("ai %t: %v", ai, err)
		}
		ds, _ := s.Store.All(ctx)
		if st := s.Store.State(ctx); !contains(st.Last.Redone, "machine-nas") || len(Dangling(ds)) > 0 || strings.Contains(ds["machine-nas"].IR, "on edge") {
			t.Errorf("ai %t: redone %v, %v", ai, st.Last.Redone, Dangling(ds))
		}
	}
}

// The same with a topic diagram that names none of the machine's containers.
func TestTopicDiagramThatLinksToAGoneMachineIsEditable(t *testing.T) {
	g := house("edge//caddy", "nas//jellyfin")
	s, _ := newService(t, g, &fakeModel{reply: drawEditable(g)})
	ctx := context.Background()
	if err := s.Regenerate(ctx, Options{Scope: "auto"}); err != nil {
		t.Fatal(err)
	}
	s.Store.Save(ctx, []Diagram{{Name: "flow-access", Type: "sequence", By: "ai", IR: `{"meta":{},"participants":[{"id":"e","label":"Entry","href":"machine-edge.html"}]}`}}, nil)
	relabel(g, "machine:1", "gateway")
	s.Regenerate(ctx, Options{Scope: "auto"})
	if st := s.Store.State(ctx); !contains(st.Last.Affected, "flow-access") || contains(st.Last.Affected, "machine-nas") {
		t.Fatalf("affected %v", st.Last.Affected)
	}
}

// A route more changes the totals of the overview and of the proxy's machine,
// not only the diagram of where it ends.
func TestNewRouteRedrawsTheTotals(t *testing.T) {
	g := house("edge//caddy", "nas//jellyfin", "nas//kavita")
	route(g, "ctr:1:caddy", "tv.example.com", "ctr:2:jellyfin")
	s, _ := newService(t, g, nil)
	ctx := context.Background()
	if err := s.Regenerate(ctx, Options{Scope: "auto"}); err != nil {
		t.Fatal(err)
	}
	route(g, "ctr:1:caddy", "books.example.com", "ctr:2:kavita")
	if err := s.Regenerate(ctx, Options{Scope: "auto"}); err != nil {
		t.Fatal(err)
	}
	ds, _ := s.Store.All(ctx)
	for _, n := range []string{Overview, "machine-edge"} {
		if !strings.Contains(ds[n].IR, "reverse proxy · 2 routes") {
			t.Errorf("%s keeps the old total: %s", n, ds[n].IR)
		}
	}
}

func TestAffectedByRoutes(t *testing.T) {
	g := house("edge//caddy", "nas//jellyfin", "zeta//other")
	g.Nodes = append(g.Nodes, homelab.Node{ID: "dev:x", Kind: "device", Label: "printer"})
	route(g, "ctr:1:caddy", "tv.example.com", "ctr:2:jellyfin")
	base := From(g)
	specs, cur := map[string]Spec{}, map[string]Diagram{}
	for _, sp := range Build(base, "en", nil) {
		specs[sp.Name] = sp
		cur[sp.Name] = Diagram{Name: sp.Name, Type: sp.Type, By: "ai", IR: string(sp.IR)}
	}
	for to, want := range map[string]string{
		"ctr:2:jellyfin": "[machine-edge machine-nas overview]",
		"machine:2":      "[machine-edge machine-nas overview]",
		"dev:x":          "[machine-edge overview]",
	} {
		more := *g
		more.Nodes, more.Edges = append([]homelab.Node{}, g.Nodes...), append([]homelab.Edge{}, g.Edges...)
		route(&more, "ctr:1:caddy", "new.example.com", to)
		var got []string
		for n := range Affected(From(&more), &base, false, specs, cur) {
			got = append(got, n)
		}
		if fmt.Sprint(sorted(got)) != want {
			t.Errorf("a route to %s: affected %v, want %s", to, sorted(got), want)
		}
	}
}

// Asked for one diagram, the AI does not answer for the changes still pending
// elsewhere: a new app, or a machine that is no longer there.
func TestOneDiagramWithAPendingChange(t *testing.T) {
	for name, change := range map[string]func(*homelab.Graph){
		"a new app": func(g *homelab.Graph) {
			g.Nodes = append(g.Nodes, house("edge/food/mealie").Nodes[1])
		},
		"a renamed machine": func(g *homelab.Graph) { relabel(g, "machine:1", "gateway") },
	} {
		g := house("edge//caddy", "nas//jellyfin")
		route(g, "ctr:1:caddy", "tv.example.com", "ctr:2:jellyfin")
		s, _ := newService(t, g, &fakeModel{reply: drawEditable(g)})
		now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		s.Now = func() time.Time { return now }
		ctx := context.Background()
		if err := s.Regenerate(ctx, Options{Scope: "all"}); err != nil {
			t.Fatal(err)
		}
		before, _ := s.Store.All(ctx)
		change(g)
		now = now.Add(time.Hour)
		s.Agents = &fakeModel{reply: func(c perfiles.Call, _ int) string {
			if c.Mode != "regenerate" {
				return `{"ok": true}`
			}
			return fmt.Sprintf(`{"diagrams":[{"name":"machine-nas","type":"architecture","ir":%s}]}`, before["machine-nas"].IR)
		}}
		if err := s.Regenerate(ctx, Options{Scope: "one", Diagram: "machine-nas"}); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		ds, _ := s.Store.All(ctx)
		if !ds["machine-nas"].GeneratedAt.Equal(now) || len(ds) != len(before) || !s.Pending(ctx) {
			t.Errorf("%s: drawn at %v, %d diagrams, pending %t", name, ds["machine-nas"].GeneratedAt, len(ds), s.Pending(ctx))
		}
	}
}

// Without AI nobody can redraw a topic diagram: the page says it is from
// before, and the rest of the map follows.
func TestTopicDiagramWithoutAIIsTold(t *testing.T) {
	g := house("nas//jellyfin", "nas//sonarr")
	s, _ := newService(t, g, nil)
	ctx := context.Background()
	if err := s.Regenerate(ctx, Options{Scope: "auto"}); err != nil {
		t.Fatal(err)
	}
	s.Store.Save(ctx, []Diagram{{Name: "flow-media", Type: "dataflow", Title: "Media", By: "ai", IR: `{"meta":{},"nodes":[{"id":"s","label":"sonarr"}]}`}}, nil)
	g.Nodes = g.Nodes[:2] // sonarr leaves
	want := fmt.Sprint([]Failure{{Name: "flow-media", Title: "Media", Reason: "noAi", Kept: true}})
	for _, o := range []Options{{Scope: "auto"}, {Scope: "one", Diagram: "flow-media"}} {
		if err := s.Regenerate(ctx, o); err != nil {
			t.Fatal(err)
		}
		if st := s.Store.State(ctx); fmt.Sprint(st.Failed) != want || s.Pending(ctx) {
			t.Fatalf("%s: failed %+v, pending %t", o.Scope, st.Failed, s.Pending(ctx))
		}
	}
	if ds, _ := s.Store.All(ctx); len(ds) != 3 {
		t.Fatalf("%d diagrams", len(ds))
	}
}

// A second pass that completes the map is kept even if archify refuses its new
// version of a diagram that had already passed.
func TestSecondPassThatSpoilsAPassedDiagram(t *testing.T) {
	good, hidden := deliver(t, "", ""), deliver(t, "sonarr", "")
	spoil := func(s string) string { return strings.ReplaceAll(s, "Homelab overview", "Spoiled") }
	passes := 0
	model := &fakeModel{reply: func(c perfiles.Call, n int) string {
		switch c.Mode {
		case "regenerate":
			if passes++; passes == 1 {
				return hidden(c, n)
			}
			return spoil(good(c, n))
		case "repair":
			return spoil(good(c, n))
		}
		return good(c, n)
	}}
	s, r := newService(t, demoGraph(t), model)
	r.refuseIR = "Spoiled"
	ctx := context.Background()
	if err := s.Regenerate(ctx, Options{Scope: "all"}); err != nil {
		t.Fatal(err)
	}
	ds, _ := s.Store.All(ctx)
	if ds[Overview].By != "ai" || ds[Overview].Title != "Homelab overview" || !strings.Contains(ds["machine-atlas"].IR, "sonarr") {
		t.Fatalf("overview %q by %s", ds[Overview].Title, ds[Overview].By)
	}
	if st := s.Store.State(ctx); len(st.Failed) != 0 || st.Fingerprint == "" {
		t.Fatalf("failed %+v", st.Failed)
	}
}

// Over the most diagrams, the second pass can take back one it had just added.
func TestSecondPassDropsANewDiagram(t *testing.T) {
	ir := string(Build(From(demoGraph(t)), "en", nil)[1].IR)
	s, _, _, _ := drawnOnce(t)
	ctx := context.Background()
	var topics []Diagram
	for i := range MaxDiagrams - 3 {
		topics = append(topics, Diagram{Name: fmt.Sprintf("flow-%d", i), Type: "architecture", By: "ai", IR: ir})
	}
	s.Store.Save(ctx, topics, nil)
	passes := 0
	s.Agents = &fakeModel{reply: func(c perfiles.Call, _ int) string {
		if c.Mode != "regenerate" {
			return `{"ok": true}`
		}
		if passes++; passes == 1 {
			return fmt.Sprintf(`{"diagrams":[{"name":"flow-access","type":"architecture","ir":%s},{"name":"flow-copies","type":"architecture","ir":%s}]}`, ir, ir)
		}
		return `{"diagrams":[],"deleted":["flow-copies"]}`
	}}
	if err := s.Regenerate(ctx, Options{Scope: "all"}); err != nil {
		t.Fatal(err)
	}
	ds, _ := s.Store.All(ctx)
	if got := s.Store.State(ctx).Last.Redone; len(ds) != MaxDiagrams || fmt.Sprint(got) != "[flow-access]" {
		t.Fatalf("%d diagrams, redone %v", len(ds), got)
	}
}

// The wait counts from the last change, not from the first, up to an hour.
func TestChangesSettleBeforeARedraw(t *testing.T) {
	g := demoGraph(t)
	model := &fakeModel{local: true, reply: deliver(t, "", "")}
	s, r := newService(t, g, nil)
	ctx := context.Background()
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	now := start
	s.Now = func() time.Time { return now }
	s.Step(ctx)
	drawn := func() int { return len(r.calls()) + len(model.modes()) }
	// at runs the hub until the minute m and says whether it drew.
	at := func(m int) bool {
		n := drawn()
		for ; !now.After(start.Add(time.Duration(m) * time.Minute)); now = now.Add(time.Minute) {
			s.Step(ctx)
		}
		return drawn() > n
	}
	setPort(g, "1/tcp") // minute 0
	at(7)
	setPort(g, "2/tcp") // minute 8
	if at(17) {
		t.Fatal("drawn before the last change settled")
	}
	if !at(18) {
		t.Fatal("not drawn 10 minutes after the last change")
	}
	// Something that never stops changing.
	n := drawn()
	for m := 20; m < 75; m += 5 {
		setPort(g, fmt.Sprintf("%d/tcp", m))
		at(m)
	}
	if drawn() > n {
		t.Fatal("drawn while it was changing")
	}
	for m := 75; m < 90; m += 5 {
		setPort(g, fmt.Sprintf("%d/tcp", m))
		at(m)
	}
	if drawn() == n {
		t.Fatal("a homelab that keeps changing is never drawn")
	}
	// The wait between AI passes does not use up that hour.
	at(110)
	s.Agents, s.AIOn = model, func() bool { return true }
	if err := s.Regenerate(ctx, Options{Scope: "all"}); err != nil {
		t.Fatal(err)
	}
	setPort(g, "5001/tcp")
	at(110 + 355)
	setPort(g, "5002/tcp") // the next pass may go at 471
	if at(475) {
		t.Fatal("a pass 6 hours later caught a change that had not settled")
	}
	if !at(477) {
		t.Fatal("no pass once it settled")
	}
}
