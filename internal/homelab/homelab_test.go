package homelab

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/proxy"
	"github.com/farravid/farranest/internal/store"
)

var t0 = time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)

func ip(i int64) *int64 { return &i }

func fixture() Facts {
	atlas := fleet.Machine{ID: 1, Name: "atlas", Hostname: "atlas.home.arpa", OS: "linux", Status: "up", Local: true, Gateway: "192.168.1.1",
		Addrs: []agentproto.Addr{{Iface: "eth0", CIDR: "192.168.1.10/24", MAC: "9C:6B:00:31:5A:10"}, {Iface: "tailscale0", CIDR: "100.64.12.10/32"}}}
	torre := fleet.Machine{ID: 2, Name: "torre", Hostname: "TORRE", OS: "linux", Status: "off", Power: "intermittent", Gateway: "192.168.1.1",
		Addrs: []agentproto.Addr{{Iface: "Ethernet", CIDR: "192.168.1.20/24"}}}
	proxyNet := func(ip string, aliases ...string) agentproto.ContainerNet {
		return agentproto.ContainerNet{Name: "proxy", Driver: "bridge", IP: ip, Subnet: "172.20.0.0/16", Aliases: aliases}
	}
	ctr := func(name, image, project string, nets ...agentproto.ContainerNet) fleet.ContainerView {
		svc := name
		return fleet.ContainerView{ID: "1:" + name, MachineID: 1, Name: name, Image: image, State: "running", ComposeProject: &project, ComposeService: &svc, Networks: nets, Ports: []string{}}
	}
	caddy := ctr("caddy", "caddy:2.10", "network", proxyNet("172.20.0.2"))
	caddy.Ports = []string{"443/tcp"}
	immich := ctr("immich-server", "ghcr.io/immich-app/immich-server:v2.2.3", "photos", proxyNet("172.20.0.5"),
		agentproto.ContainerNet{Name: "photos_default", Driver: "bridge", IP: "172.21.0.2"})
	immich.Labels = map[string]string{"com.docker.compose.depends_on": "database:service_started:false"}
	immich.EnvHints = []agentproto.EnvHint{{Key: "DB_HOSTNAME", Value: "immich-postgres"}, {Key: "REDIS_HOSTNAME", Value: "immich-redis:6379"}}
	immich.MonitorID = ip(10)
	pg := ctr("immich-postgres", "postgres:16.4", "photos", agentproto.ContainerNet{Name: "photos_default", Driver: "bridge", IP: "172.21.0.3", Aliases: []string{"database"}})
	pg.MonitorID = ip(11)
	redis := ctr("immich-redis", "redis:7.4", "photos", agentproto.ContainerNet{Name: "photos_default", Driver: "bridge", IP: "172.21.0.4"})
	gluetun := ctr("gluetun", "qmcgaw/gluetun:v3.40", "media", agentproto.ContainerNet{Name: "media_default", Driver: "bridge"})
	gluetun.Ports = []string{"8080/tcp"}
	qbit := ctr("qbittorrent", "lscr.io/linuxserver/qbittorrent:5.1.2", "media")
	qbit.NetworkMode = "container:gluetun"
	ha := ctr("homeassistant", "ghcr.io/home-assistant/home-assistant:2026.11", "automation")
	ha.NetworkMode = "host"
	ha.ExposedPorts = []string{"8123/tcp"}
	stopped := ctr("speedtest", "speedtest:1", "tools", proxyNet("172.20.0.9"))
	stopped.State, stopped.ExitCode = "exited", 1
	return Facts{
		Now:        t0,
		Machines:   []fleet.Machine{atlas, torre},
		Containers: map[int64][]fleet.ContainerView{1: {caddy, immich, pg, redis, gluetun, qbit, ha, stopped}},
		Units: map[int64][]agentproto.Unit{1: {{Name: "ollama.service", Description: "Ollama", ActiveState: "active", Ports: []int{11434}},
			{Name: "ssh.service", ActiveState: "active"}}},
		Devices: []Device{
			{MAC: "3c:a6:2f:41:8e:10", IP: "192.168.1.1", Name: "Router", Vendor: "AVM", Online: true},
			{MAC: "9c:6b:00:31:5a:10", IP: "192.168.1.10", Hostname: "atlas.local", Online: true},
			{MAC: "00:11:32:9a:bc:01", IP: "192.168.1.11", Hostname: "nas.local", Vendor: "Synology", Online: true},
			{MAC: "48:a6:b8:0e:71:30", IP: "192.168.1.30", Name: "Sonos living room", Online: false, LastSeen: t0.Add(-time.Hour), Group: "Media"},
		},
		Subnets: []string{"192.168.1.0/24"},
		Routes: []discovery.ProxyRoute{
			{Route: proxy.Route{Host: "photos.home.arpa", Upstream: "immich-server:2283"}, Kind: proxy.Caddyfile},
			{Route: proxy.Route{Host: "qbit.home.arpa", Upstream: "gluetun:8080"}, Kind: proxy.Caddyfile},
			{Route: proxy.Route{Host: "ha.home.arpa", Upstream: "192.168.1.10:8123"}, Kind: proxy.Caddyfile},
			{Route: proxy.Route{Host: "ollama.home.arpa", Upstream: "host.docker.internal:11434"}, Kind: proxy.Caddyfile},
			{Route: proxy.Route{Host: "nas.home.arpa", Upstream: "https://192.168.1.11:443"}, Kind: proxy.Caddyfile},
			{Route: proxy.Route{Host: "wiki.home.arpa", Upstream: "http://bookstack:80"}, Kind: proxy.Caddyfile},
			{Route: proxy.Route{Host: "db.home.arpa", Upstream: "database:5432"}, Kind: proxy.Caddyfile},
		},
		Services: []InicioService{
			{ID: 1, Name: "Immich", URL: "https://photos.home.arpa", Source: discovery.ProxySource, SourceRef: "photos.home.arpa", MonitorID: ip(20)},
			{ID: 2, Name: "UniFi", URL: "https://unifi.home.arpa:8443", Source: "manual", MonitorID: ip(21)},
		},
		Monitors: map[int64]Monitor{10: {ID: 10, Status: "up"}, 11: {ID: 11, Status: "down", Message: "connection refused"}, 20: {ID: 20, Status: "degraded"}, 21: {ID: 21, Status: "up"}},
	}
}

func index(g *Graph) (map[string]Node, map[string]Edge) {
	n, e := map[string]Node{}, map[string]Edge{}
	for _, x := range g.Nodes {
		n[x.ID] = x
	}
	for _, x := range g.Edges {
		e[x.ID] = x
	}
	return n, e
}

func TestBuild(t *testing.T) {
	g := Build(fixture())
	n, e := index(g)
	mustNode := func(id string) Node {
		t.Helper()
		x, ok := n[id]
		if !ok {
			t.Fatalf("missing node %s; have %v", id, keys(n))
		}
		return x
	}
	mustEdge := func(id string) Edge {
		t.Helper()
		x, ok := e[id]
		if !ok {
			t.Fatalf("missing edge %s; have %v", id, keysE(e))
		}
		return x
	}
	// The machine and its LAN device are one node, with both sources.
	atlas := mustNode("machine:1")
	if _, dup := n["dev:9c:6b:00:31:5a:10"]; dup || atlas.Props["mac"] != "9c:6b:00:31:5a:10" || !hasSource(atlas, "scan") || !hasSource(atlas, "agent") {
		t.Fatalf("atlas not merged with its device: %+v", atlas)
	}
	// Router from the gateway, merged with the scanned device.
	r := mustNode("router")
	if r.Label != "Router" || r.Status != "up" || !hasSource(r, "agent") || !hasSource(r, "scan") {
		t.Fatalf("router %+v", r)
	}
	if _, dup := n["dev:3c:a6:2f:41:8e:10"]; dup {
		t.Fatal("router also drawn as a device")
	}
	mustEdge("uplink:internet>router")
	mustEdge("uplink:router>lan:192.168.1.0/24")
	mustEdge("member:lan:192.168.1.0/24>machine:1")
	mustEdge("member:machine:1>tailnet")
	mustEdge("hosts:machine:1>net:1:proxy")
	mustEdge("member:net:1:proxy>ctr:1:immich-server")
	// Intermittent machine.
	if tr := mustNode("machine:2"); tr.Status != "off" || !strings.Contains(*tr.StatusText, "now and then") {
		t.Fatalf("torre %+v", tr)
	}
	// VPN by network_mode, and the rule edge to internet.
	mustEdge("vpn:ctr:1:qbittorrent>ctr:1:gluetun")
	if v := mustEdge("vpn:ctr:1:gluetun>internet"); !v.Inferred || v.Confidence == nil || *v.Confidence != 0.9 || v.Sources[0].Kind != "rule" {
		t.Fatalf("rule edge %+v", v)
	}
	// depends_on resolves the compose service (alias "database"); the env hint adds its source.
	dep := mustEdge("depends_on:ctr:1:immich-server>ctr:1:immich-postgres")
	if len(dep.Sources) != 2 {
		t.Fatalf("depends_on should carry the env hint too: %+v", dep.Sources)
	}
	if ref := mustEdge("references:ctr:1:immich-server>ctr:1:immich-redis"); ref.Label == nil || *ref.Label != "REDIS_HOSTNAME" {
		t.Fatalf("references %+v", ref)
	}
	// Routes: by name, by alias, by published port, host network, unit, device, unresolved.
	mustEdge("proxies:ctr:1:caddy>route:photos.home.arpa")
	mustEdge("routes_to:route:photos.home.arpa>ctr:1:immich-server")
	mustEdge("routes_to:route:qbit.home.arpa>ctr:1:gluetun")
	mustEdge("routes_to:route:ha.home.arpa>ctr:1:homeassistant")
	mustEdge("routes_to:route:ollama.home.arpa>unit:1:ollama.service")
	mustEdge("routes_to:route:nas.home.arpa>dev:00:11:32:9a:bc:01")
	mustEdge("routes_to:route:db.home.arpa>ctr:1:immich-postgres")
	if w := mustNode("route:wiki.home.arpa"); w.StatusText == nil || !strings.Contains(*w.StatusText, "bookstack") {
		t.Fatalf("unresolved route %+v", w)
	}
	// Statuses: monitor wins over container state; the route takes its service's monitor.
	if pg := mustNode("ctr:1:immich-postgres"); pg.Status != "down" {
		t.Fatalf("postgres status %s", pg.Status)
	}
	if f := mustNode("route:photos.home.arpa"); f.Status != "degraded" || f.Props["serviceId"] != int64(1) {
		t.Fatalf("route status %+v", f)
	}
	if s := mustNode("ctr:1:speedtest"); s.Status != "down" {
		t.Fatalf("stopped container %s", s.Status)
	}
	if d := mustNode("dev:48:a6:b8:0e:71:30"); d.Status != "off" || d.Zone == nil || *d.Zone != "group:Media" {
		t.Fatalf("device %+v", d)
	}
	// A service with nothing to attach to gets its own node.
	if u := mustNode("svc:2"); u.Status != "up" || u.Layer != "route" {
		t.Fatalf("svc fallback %+v", u)
	}
	// Units without ports aren't drawn.
	if _, ok := n["unit:1:ssh.service"]; ok {
		t.Fatal("unit without ports drawn")
	}
	// Fact zones from compose projects.
	if z := mustNode("ctr:1:immich-redis").Zone; z == nil || *z != "project:1:photos" {
		t.Fatalf("zone %v", z)
	}
	// Every node and edge says where it comes from.
	for _, x := range g.Nodes {
		if len(x.Sources) == 0 {
			t.Errorf("node %s without sources", x.ID)
		}
	}
	for _, x := range g.Edges {
		if len(x.Sources) == 0 {
			t.Errorf("edge %s without sources", x.ID)
		}
	}
	// Deterministic.
	a, _ := json.Marshal(g)
	b, _ := json.Marshal(Build(fixture()))
	if string(a) != string(b) {
		t.Fatal("Build is not deterministic")
	}
}

func hasSource(n Node, kind string) bool {
	for _, s := range n.Sources {
		if s.Kind == kind {
			return true
		}
	}
	return false
}

func keys(m map[string]Node) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func keysE(m map[string]Edge) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestImpact(t *testing.T) {
	g := Build(fixture())
	got := strings.Join(impact(g, "ctr:1:immich-postgres"), ",")
	for _, want := range []string{"ctr:1:immich-server", "route:photos.home.arpa", "route:db.home.arpa"} {
		if !strings.Contains(got, want) {
			t.Fatalf("impact of postgres %s lacks %s", got, want)
		}
	}
	got = strings.Join(impact(g, "ctr:1:gluetun"), ",")
	if !strings.Contains(got, "ctr:1:qbittorrent") || !strings.Contains(got, "route:qbit.home.arpa") {
		t.Fatalf("impact of gluetun %s", got)
	}
	// A machine takes down everything on it.
	got = strings.Join(impact(g, "machine:1"), ",")
	if !strings.Contains(got, "ctr:1:caddy") || !strings.Contains(got, "route:photos.home.arpa") || !strings.Contains(got, "unit:1:ollama.service") {
		t.Fatalf("impact of atlas %s", got)
	}
	if strings.Contains(got, "internet") {
		t.Fatal("internet depends on nothing here")
	}
	if txt := impactText(g, "ctr:1:immich-postgres", impact(g, "ctr:1:immich-postgres")); !strings.Contains(txt, "immich-server") {
		t.Fatal(txt)
	}
}

type fakeDoer struct{ calls []string }

func (d *fakeDoer) Do(_ context.Context, c caller.Caller, method, path string, body any, _ map[string]string) (int, json.RawMessage, error) {
	b, _ := json.Marshal(body)
	d.calls = append(d.calls, method+" "+path+" "+string(b))
	return 200, json.RawMessage(`{}`), nil
}

func newService(t *testing.T, facts *Facts) (*Service, *fakeDoer) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.DB.Close() })
	d := &fakeDoer{}
	now := t0
	s := &Service{DB: st.DB, Doer: d, Now: func() time.Time { return now },
		Facts: func(context.Context) (Facts, error) { f := *facts; f.Now = now; return f, nil }}
	return s, d
}

func TestChanges(t *testing.T) {
	f := fixture()
	s, _ := newService(t, &f)
	ctx := context.Background()
	s.load(ctx)
	s.Rebuild(ctx)
	if c, _ := s.Changes(ctx, t0.Add(-time.Hour), 0, ""); len(c) != 0 {
		t.Fatalf("first build counted as changes: %v", c)
	}
	// A restart with the same facts changes nothing.
	s2 := &Service{DB: s.DB, Doer: s.Doer, Now: s.Now, Facts: s.Facts}
	s2.load(ctx)
	v := s2.version
	s2.Rebuild(ctx)
	if s2.version != v {
		t.Fatal("restart bumped the version")
	}
	// A new container, one gone, one status change, and a container added then removed.
	cs := f.Containers[1]
	f.Containers = map[int64][]fleet.ContainerView{1: append([]fleet.ContainerView{}, cs...)}
	p := "x"
	f.Containers[1] = append(f.Containers[1], fleet.ContainerView{ID: "1:new", MachineID: 1, Name: "new", Image: "n", State: "running", ComposeProject: &p})
	f.Containers[1] = append(f.Containers[1], fleet.ContainerView{ID: "1:flash", MachineID: 1, Name: "flash", Image: "n", State: "running", ComposeProject: &p})
	f.Monitors = map[int64]Monitor{10: {ID: 10, Status: "down"}, 11: {ID: 11, Status: "down"}, 20: {ID: 20, Status: "degraded"}, 21: {ID: 21, Status: "up"}}
	s2.Rebuild(ctx)
	var keep []fleet.ContainerView
	for _, c := range f.Containers[1] {
		if c.Name != "flash" && c.Name != "speedtest" {
			keep = append(keep, c)
		}
	}
	f.Containers[1] = keep
	s2.Rebuild(ctx)
	if c, _ := s2.Changes(ctx, t0.Add(-time.Hour), 0, "ctr:1:speedtest"); len(c) == 0 {
		t.Fatal("node changes not found")
	}
}

// The dependencies of a monitor marked as hands off are left as they are.
func TestParentsLeaveHandsOffAlone(t *testing.T) {
	f := fixture()
	s, d := newService(t, &f)
	s.DB.Exec(`INSERT INTO monitors(id,config,created_at) VALUES(10,'{"name":"a"}',0)`)
	s.HandsOff = &handsoff.Marks{DB: s.DB}
	if err := s.HandsOff.Set(context.Background(), "monitor", "10", "sam"); err != nil {
		t.Fatal(err)
	}
	s.load(context.Background())
	s.Rebuild(context.Background())
	for _, c := range d.calls {
		if strings.HasPrefix(c, "PATCH /api/v1/monitors/10 ") {
			t.Fatal(c)
		}
	}
}

func TestParentsFromFacts(t *testing.T) {
	f := fixture()
	s, d := newService(t, &f)
	ctx := context.Background()
	s.load(ctx)
	s.Rebuild(ctx)
	found := false
	for _, c := range d.calls {
		if strings.HasPrefix(c, "PATCH /api/v1/monitors/10 ") && strings.Contains(c, `"parentIds":[11]`) {
			found = true
		}
	}
	if !found {
		t.Fatalf("parents not set: %v", d.calls)
	}
	// Not again, even if the monitor still shows none (the person undid it).
	d.calls = nil
	s.UndoParents(ctx, json.RawMessage(`{"child":10,"parents":[11],"previous":[]}`))
	s.Rebuild(ctx)
	for _, c := range d.calls {
		if strings.Contains(c, `"parentIds":[11]`) {
			t.Fatalf("re-added after undo: %v", d.calls)
		}
	}
}

func TestRoutesAndSince(t *testing.T) {
	f := fixture()
	s, _ := newService(t, &f)
	ctx := context.Background()
	s.load(ctx)
	s.Rebuild(ctx)
	mux := http.NewServeMux()
	for _, r := range s.Routes() {
		h := r.Handler
		mux.HandleFunc(r.Method+" "+r.Path, func(w http.ResponseWriter, req *http.Request) { h(w, req, caller.Caller{Actor: "sam"}) })
	}
	for _, id := range []string{"lan:192.168.1.0/24", "ctr:1:immich-postgres", "route:photos.home.arpa"} {
		req := httptest.NewRequest("GET", "/api/v1/homelab/nodes/"+strings.ReplaceAll(strings.ReplaceAll(id, ":", "%3A"), "/", "%2F"), nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("node %s: %d %s", id, w.Code, w.Body)
		}
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/homelab?layer=route", nil))
	var g Graph
	json.Unmarshal(w.Body.Bytes(), &g)
	for _, n := range g.Nodes {
		if n.Layer != "route" {
			t.Fatalf("layer filter let %s through", n.ID)
		}
	}
	if len(g.Nodes) == 0 {
		t.Fatal("no routes")
	}
	for v, ok := range map[string]bool{"24h": true, "7d": true, "2026-11-26T10:00:00Z": true, "": true, "ayer": false, "90d": false} {
		if _, got := ParseSince(v, t0); got != ok {
			t.Errorf("ParseSince(%q) = %v", v, got)
		}
	}
	_ = fmt.Sprint
}

func TestEgressProps(t *testing.T) {
	f := fixture()
	f.Egress = map[int64]fleet.EgressView{1: {Since: t0.Add(-24 * time.Hour), Last: t0, Owners: map[string][]fleet.EgressFlow{
		"container:immich-server": {{Proto: "tcp", Remote: "142.70.42.42:443", First: t0.Add(-time.Hour), Last: t0, Seen: 40}},
	}}}
	g := Build(f)
	node := func(id string) Node {
		for _, n := range g.Nodes {
			if n.ID == id {
				return n
			}
		}
		t.Fatalf("no node %s", id)
		return Node{}
	}
	e, ok := node("ctr:1:immich-server").Props["egress"].(map[string]any)
	if !ok || e["total"] != 1 || e["since"] != t0.Add(-24*time.Hour).UnixMilli() {
		t.Fatalf("immich egress: %+v", node("ctr:1:immich-server").Props["egress"])
	}
	// watched machine, nothing seen: the prop is there with no destinations («no egress»)
	e, ok = node("ctr:1:immich-redis").Props["egress"].(map[string]any)
	if !ok || e["total"] != 0 {
		t.Fatalf("redis egress: %+v", e)
	}
	// no observation for the machine: no prop («No data»)
	f.Egress = nil
	g = Build(f)
	if _, ok := node("ctr:1:immich-redis").Props["egress"]; ok {
		t.Fatal("egress prop without observation")
	}
}

// Every check publishes «monitor»: rebuilding the map on it meant reading
// every monitor's uptime every 2 s instead of every minute.
func TestChecksDoNotRebuildTheMap(t *testing.T) {
	if triggers["monitor"] {
		t.Fatal("«monitor» fires on every check: it must not rebuild the map")
	}
	if !triggers["incident"] {
		t.Fatal("status changes arrive as «incident» and must rebuild the map")
	}
}

// cycleDoer rejects a parent list for monitor 11 that closes the loop through 10.
type cycleDoer struct{ fakeDoer }

func (d *cycleDoer) Do(ctx context.Context, c caller.Caller, method, path string, body any, h map[string]string) (int, json.RawMessage, error) {
	st, res, err := d.fakeDoer.Do(ctx, c, method, path, body, h)
	if m, _ := body.(map[string]any); path == "/api/v1/monitors/11" && slices.Contains(m["parentIds"].([]int64), 10) {
		return 400, json.RawMessage(`{"error":"dependency_cycle"}`), nil
	}
	return st, res, err
}

func TestParentsSkipOnlyTheLoop(t *testing.T) {
	f := Facts{Monitors: map[int64]Monitor{10: {ID: 10}, 11: {ID: 11}, 12: {ID: 12}}}
	s, _ := newService(t, &f)
	d := &cycleDoer{}
	s.Doer = d
	node := func(id string, mon int64) Node {
		return Node{ID: id, Label: id, Props: map[string]any{"monitorId": mon}}
	}
	g := &Graph{Nodes: []Node{node("frontend", 10), node("backend", 11), node("postgres", 12)}, Edges: []Edge{
		{Kind: "references", From: "frontend", To: "backend"},
		{Kind: "references", From: "backend", To: "frontend"},
		{Kind: "depends_on", From: "backend", To: "postgres"},
	}}
	s.parents(context.Background(), g, f)
	want := `PATCH /api/v1/monitors/11 {"parentIds":[12]}`
	if !slices.Contains(d.calls, want) {
		t.Fatalf("missing %s in %v", want, d.calls)
	}
	d.calls = nil
	s.parents(context.Background(), g, f)
	if len(d.calls) != 0 {
		t.Fatalf("asked again: %v", d.calls)
	}
}

func TestCardWithoutAddressLinksNoDevice(t *testing.T) {
	g := Build(Facts{Now: t0, Services: []InicioService{{ID: 1, Name: "Worker"}}, Devices: []Device{
		{MAC: "02:00:00:00:00:01", IP: "192.0.2.10", Online: true, LastSeen: t0},
		{MAC: "02:00:00:00:00:02", IP: "192.0.2.11", Online: true, LastSeen: t0},
	}})
	for _, e := range g.Edges {
		if e.From == "svc:1" {
			t.Errorf("edge %s -> %s", e.From, e.To)
		}
	}
}

func TestDeviceHourInTheZoneOfSettings(t *testing.T) {
	f := Facts{Now: t0.In(time.FixedZone("", 2*3600)), Devices: []Device{{MAC: "02:00:00:00:00:01", IP: "192.0.2.10", LastSeen: t0}}}
	for _, n := range Build(f).Nodes {
		if n.StatusText != nil && strings.HasPrefix(*n.StatusText, "Not responding since ") {
			if *n.StatusText != "Not responding since 27/11 12:00" {
				t.Error(*n.StatusText)
			}
			return
		}
	}
	t.Fatal("the device is missing")
}
