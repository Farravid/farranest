package homelab

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/proxy"
)

// Facts is everything the map is built from. Build reads nothing else.
type Facts struct {
	Now        time.Time // in the time zone of Settings
	Machines   []fleet.Machine
	Containers map[int64][]fleet.ContainerView
	Units      map[int64][]agentproto.Unit
	Devices    []Device
	Subnets    []string // the scanner's
	Routes     []discovery.ProxyRoute
	Services   []InicioService
	Monitors   map[int64]Monitor
	// Egress: what each machine's agent saw connect to public addresses.
	// A machine absent here has no observation (no agent, or an old one).
	Egress map[int64]fleet.EgressView
}

type Device struct {
	MAC, IP, Name, Hostname, Vendor, Group string
	Online                                 bool
	LastSeen                               time.Time
}

type InicioService struct {
	ID                                 int64
	Name, URL, Icon, Source, SourceRef string
	MonitorID                          *int64
}

type Monitor struct {
	ID        int64
	Name      string
	Status    string
	Message   string
	ParentIDs []int64
}

var tailnetRange = netip.MustParsePrefix("100.64.0.0/10")

// vpnImages are images whose only job is to carry other containers' traffic
// through a VPN.
var vpnImages = []string{"gluetun", "wireguard", "openvpn", "tailscale", "wg-easy", "nordvpn", "protonvpn"}

func isVPNImage(image string) bool {
	image = strings.ToLower(image)
	for _, v := range vpnImages {
		if strings.Contains(image, v) {
			return true
		}
	}
	return false
}

type builder struct {
	f     Facts
	nodes map[string]*Node
	edges map[string]*Edge
	zones map[string]*Zone
	ctrs  []*cref
	lanOf func(netip.Addr) string
	// merged: scanned device → the node it was folded into (machine or router).
	merged map[string]string
}

func (b *builder) src(kind, ref string) Source { return Source{Kind: kind, Ref: ref, At: b.f.Now} }

func (b *builder) node(n Node) *Node {
	if old, ok := b.nodes[n.ID]; ok {
		old.Sources = append(old.Sources, n.Sources...)
		return old
	}
	if n.Props == nil {
		n.Props = map[string]any{}
	}
	if n.Status == "" {
		n.Status = "unknown"
	}
	n.ChangedAt = b.f.Now
	b.nodes[n.ID] = &n
	return &n
}

func (b *builder) edge(kind, from, to, label string, s ...Source) *Edge {
	if from == to || b.nodes[from] == nil || b.nodes[to] == nil {
		return nil
	}
	id := edgeID(kind, from, to)
	if e, ok := b.edges[id]; ok {
		e.Sources = append(e.Sources, s...)
		return e
	}
	e := &Edge{ID: id, From: from, To: to, Kind: kind, Label: strp(label), Sources: s}
	b.edges[id] = e
	return e
}

func (b *builder) inferred(kind, from, to, label string, conf float64, why string, s Source) {
	if e := b.edge(kind, from, to, label, s); e != nil {
		e.Inferred, e.Confidence, e.Why = true, &conf, &why
	}
}

func (b *builder) zone(id, name, source string, nodeID string) {
	z, ok := b.zones[id]
	if !ok {
		z = &Zone{ID: id, Name: name, Source: source}
		b.zones[id] = z
	}
	z.NodeIDs = append(z.NodeIDs, nodeID)
	if n := b.nodes[nodeID]; n != nil && n.Zone == nil {
		n.Zone = &id
	}
}

func machineNode(id int64) string          { return fmt.Sprintf("machine:%d", id) }
func ctrNode(m int64, name string) string  { return fmt.Sprintf("ctr:%d:%s", m, name) }
func unitNode(m int64, name string) string { return fmt.Sprintf("unit:%d:%s", m, name) }
func netNode(m int64, name string) string  { return fmt.Sprintf("net:%d:%s", m, name) }
func devNode(mac string) string            { return "dev:" + strings.ToLower(mac) }

func monitorStatus(s string) string {
	switch s {
	case "up", "down", "degraded":
		return s
	case "maintenance", "paused":
		return "paused"
	case "retired", "off":
		return "off"
	}
	return "unknown"
}

// Build turns facts into the map. It is deterministic: the same facts give
// the same graph.
func Build(f Facts) *Graph {
	b := &builder{f: f, nodes: map[string]*Node{}, edges: map[string]*Edge{}, zones: map[string]*Zone{}, merged: map[string]string{}}
	b.node(Node{ID: "internet", Kind: "internet", Layer: "internet", Label: "Internet", Sources: []Source{b.src("rule", "always")}})

	machines := b.machines()
	b.networks(machines)
	b.devices(machines)
	b.containers(machines)
	b.units(machines)
	b.routes(machines)
	b.services(machines)

	g := &Graph{BuiltAt: f.Now, Zones: []Zone{}, Nodes: []Node{}, Edges: []Edge{}, Merged: b.merged}
	for _, n := range b.nodes {
		g.Nodes = append(g.Nodes, *n)
	}
	for _, e := range b.edges {
		g.Edges = append(g.Edges, *e)
	}
	for _, z := range b.zones {
		sort.Strings(z.NodeIDs)
		g.Zones = append(g.Zones, *z)
	}
	sortGraph(g)
	return g
}

func sortGraph(g *Graph) {
	sort.Slice(g.Nodes, func(i, j int) bool { return g.Nodes[i].ID < g.Nodes[j].ID })
	sort.Slice(g.Edges, func(i, j int) bool { return g.Edges[i].ID < g.Edges[j].ID })
	sort.Slice(g.Zones, func(i, j int) bool { return g.Zones[i].ID < g.Zones[j].ID })
}

// --- machines, LAN, router, Tailscale ---

type mfacts struct {
	m       fleet.Machine
	id      string
	ips     []netip.Addr // LAN addresses
	prefix  []netip.Prefix
	macs    []string
	claims  []netip.Addr // ips no other machine holds
	names   []string     // name, hostname, short hostname (lower case)
	tailnet bool
	off     bool
}

func (b *builder) machines() []*mfacts {
	var out []*mfacts
	for _, m := range b.f.Machines {
		if m.Status == "pending" {
			continue
		}
		mf := &mfacts{m: m, id: machineNode(m.ID), off: m.Status == "off"}
		for _, n := range []string{m.Name, m.Hostname} {
			n = strings.ToLower(n)
			if _, err := netip.ParseAddr(n); n != "" && err != nil { // an address is only taken from Addrs
				mf.names = append(mf.names, n)
				if short, _, ok := strings.Cut(n, "."); ok {
					mf.names = append(mf.names, short)
				}
			}
		}
		var tsIP string
		for _, a := range m.Addrs {
			p, err := netip.ParsePrefix(a.CIDR)
			if err != nil {
				continue
			}
			ip := p.Addr()
			iface := strings.ToLower(a.Iface)
			if tailnetRange.Contains(ip) || strings.HasPrefix(iface, "tailscale") || strings.HasPrefix(iface, "ts") {
				mf.tailnet = true
				tsIP = ip.String()
				continue
			}
			if ip.IsLoopback() || !ip.Is4() {
				continue
			}
			mf.ips = append(mf.ips, ip)
			mf.prefix = append(mf.prefix, p.Masked())
			if a.Contested {
				continue
			}
			mf.claims = append(mf.claims, ip)
			if a.MAC != "" {
				mf.macs = append(mf.macs, strings.ToLower(a.MAC))
			}
		}
		id := m.ID
		props := map[string]any{"os": m.OS, "osVersion": m.OSVersion, "hostname": m.Hostname, "chassis": m.Chassis}
		var ips []string
		for _, ip := range mf.ips {
			ips = append(ips, ip.String())
		}
		if len(ips) > 0 {
			props["ip"] = ips[0]
			props["ips"] = ips
		}
		if tsIP != "" {
			props["tailscaleIp"] = tsIP
		}
		if m.MonitorID != 0 {
			props["monitorId"] = m.MonitorID
		}
		sub := m.OS
		if len(ips) > 0 {
			sub = ips[0]
		}
		n := b.node(Node{ID: mf.id, Kind: "machine", Layer: "machine", Label: m.Name, Sublabel: strp(sub), MachineID: &id, Props: props,
			Sources: []Source{b.src("agent", fmt.Sprintf("machine:%d", m.ID))}, Link: strp(fmt.Sprintf("/machines/%d", m.ID))})
		switch m.Status {
		case "up":
			n.Status = "up"
		case "down":
			n.Status = "down"
			n.StatusText = strp("Not responding")
		case "off":
			n.Status = "off"
			if m.Power == "intermittent" {
				n.StatusText = strp("Switched off: normal for a machine that is on only now and then")
			} else {
				n.StatusText = strp("Switched off")
			}
		}
		if mon, ok := b.f.Monitors[m.MonitorID]; ok && m.MonitorID != 0 && n.Status == "unknown" {
			n.Status = monitorStatus(mon.Status)
		}
		out = append(out, mf)
	}
	return out
}

func (b *builder) networks(ms []*mfacts) {
	// LANs: the scanner's subnets, then the machines' own.
	lans := map[netip.Prefix]string{}
	for _, s := range b.f.Subnets {
		if p, err := netip.ParsePrefix(s); err == nil {
			lans[p.Masked()] = "scan"
		}
	}
	for _, mf := range ms {
		for _, p := range mf.prefix {
			if _, ok := lans[p]; !ok && p.Addr().IsPrivate() {
				lans[p] = "agent"
			}
		}
	}
	var keys []netip.Prefix
	for p := range lans {
		keys = append(keys, p)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
	for _, p := range keys {
		b.node(Node{ID: "lan:" + p.String(), Kind: "network", Layer: "network", Label: "LAN", Sublabel: strp(p.String()), Status: "up",
			Props: map[string]any{"subnet": p.String()}, Sources: []Source{b.src(lans[p], p.String())}})
	}
	lanOf := func(ip netip.Addr) string {
		for _, p := range keys {
			if p.Contains(ip) {
				return "lan:" + p.String()
			}
		}
		return ""
	}
	for _, mf := range ms {
		for _, ip := range mf.ips {
			if l := lanOf(ip); l != "" {
				b.edge("member", l, mf.id, ip.String(), b.src("agent", mf.id))
			}
		}
	}
	// Router: the machines' default gateway, merged with the device that has its IP.
	gws := map[string]int{}
	for _, mf := range ms {
		if mf.m.Gateway != "" {
			gws[mf.m.Gateway]++
		}
	}
	var gwList []string
	for g := range gws {
		gwList = append(gwList, g)
	}
	sort.Slice(gwList, func(i, j int) bool {
		if gws[gwList[i]] != gws[gwList[j]] {
			return gws[gwList[i]] > gws[gwList[j]]
		}
		return gwList[i] < gwList[j]
	})
	for i, gw := range gwList {
		id := "router"
		if i > 0 {
			id = "router:" + gw
		}
		n := b.node(Node{ID: id, Kind: "router", Layer: "internet", Label: "Router", Sublabel: strp(gw), Status: "unknown",
			Props: map[string]any{"ip": gw}, Sources: []Source{b.src("agent", "gateway "+gw)}})
		for _, d := range b.f.Devices {
			if d.IP == gw {
				if d.Name != "" {
					n.Label = d.Name
				} else if d.Hostname != "" {
					n.Label = d.Hostname
				}
				n.Props["mac"] = strings.ToLower(d.MAC)
				n.Props["vendor"] = d.Vendor
				n.Status = "off"
				if d.Online {
					n.Status = "up"
				}
				n.Link = strp("/network/" + strings.ToLower(d.MAC))
				n.Sources = append(n.Sources, b.src("scan", strings.ToLower(d.MAC)))
				b.merged[devNode(d.MAC)] = id
			}
		}
		b.edge("uplink", "internet", id, "", b.src("agent", "gateway "+gw))
		if ip, err := netip.ParseAddr(gw); err == nil {
			if l := lanOf(ip); l != "" {
				b.edge("uplink", id, l, "", b.src("agent", "gateway "+gw))
			}
		}
	}
	// Tailscale.
	for _, mf := range ms {
		if !mf.tailnet {
			continue
		}
		b.node(Node{ID: "tailnet", Kind: "vpn", Layer: "network", Label: "Tailscale", Status: "up",
			Sources: []Source{b.src("agent", "100.64.0.0/10")}})
		b.edge("member", mf.id, "tailnet", fmt.Sprint(b.nodes[mf.id].Props["tailscaleIp"]), b.src("agent", mf.id))
	}
	b.lanOf = lanOf
}

// named is the machine with that name, or nil when several have it: names
// are not unique, and any agent chooses its own.
func named(ms []*mfacts, name string) *mfacts {
	var h *mfacts
	for _, mf := range ms {
		if slices.Contains(mf.names, name) {
			if h != nil {
				return nil
			}
			h = mf
		}
	}
	return h
}

// holder is the machine with that IP or MAC. Two may have it when one is off
// and DHCP gave its address to the other: the one that is on wins. Otherwise
// there is no telling, and neither does.
func holder(ms []*mfacts, ip netip.Addr, mac string) *mfacts {
	var h *mfacts
	tie := false
	for _, mf := range ms {
		if !slices.Contains(mf.macs, mac) && !slices.Contains(mf.claims, ip) {
			continue
		}
		switch {
		case h == nil || (h.off && !mf.off):
			h, tie = mf, false
		case h.off == mf.off:
			tie = true
		}
	}
	if tie {
		return nil
	}
	return h
}

func (b *builder) devices(ms []*mfacts) {
	for _, d := range b.f.Devices {
		mac := strings.ToLower(d.MAC)
		ip, _ := netip.ParseAddr(d.IP)
		if b.isRouter(d.IP) {
			continue
		}
		merged := holder(ms, ip, mac)
		if merged != nil {
			b.merged[devNode(mac)] = merged.id
			n := b.nodes[merged.id]
			n.Props["mac"] = mac
			n.Props["vendor"] = d.Vendor
			n.Sources = append(n.Sources, b.src("scan", mac))
			continue
		}
		label := firstNonEmpty(d.Name, d.Hostname, d.Vendor, mac)
		n := b.node(Node{ID: devNode(mac), Kind: "device", Layer: "device", Label: label, Sublabel: strp(d.IP),
			Props:   map[string]any{"ip": d.IP, "mac": mac, "vendor": d.Vendor, "hostname": d.Hostname},
			Sources: []Source{b.src("scan", mac)}, Link: strp("/network/" + mac)})
		if d.Online {
			n.Status = "up"
		} else {
			n.Status = "off"
			if !d.LastSeen.IsZero() {
				n.StatusText = strp("Not responding since " + d.LastSeen.In(b.f.Now.Location()).Format("02/01 15:04"))
			}
		}
		if ip.IsValid() {
			if l := b.lanOf(ip); l != "" {
				b.edge("member", l, n.ID, d.IP, b.src("scan", mac))
			}
		}
		if d.Group != "" {
			b.zone("group:"+d.Group, d.Group, "fact", n.ID)
		}
	}
}

func (b *builder) isRouter(ip string) bool {
	for _, id := range []string{"router", "router:" + ip} {
		if n := b.nodes[id]; n != nil && n.Props["ip"] == ip {
			return true
		}
	}
	return false
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if strings.TrimSpace(x) != "" {
			return x
		}
	}
	return ""
}

// --- containers ---

type cref struct {
	m    *mfacts
	c    fleet.ContainerView
	id   string
	keys []string // name, compose service, aliases (lower case)
}

func (b *builder) containers(ms []*mfacts) {
	b.ctrs = nil
	for _, mf := range ms {
		for _, c := range b.f.Containers[mf.m.ID] {
			r := &cref{m: mf, c: c, id: ctrNode(mf.m.ID, c.Name)}
			r.keys = append(r.keys, strings.ToLower(c.Name))
			if c.ComposeService != nil {
				r.keys = append(r.keys, strings.ToLower(*c.ComposeService))
			}
			for _, n := range c.Networks {
				for _, a := range n.Aliases {
					r.keys = append(r.keys, strings.ToLower(a))
				}
			}
			b.ctrs = append(b.ctrs, r)
			b.containerNode(r)
		}
	}
	for _, r := range b.ctrs {
		b.containerEdges(r)
	}
}

func (b *builder) containerNode(r *cref) {
	c, mf := r.c, r.m
	mid := mf.m.ID
	props := map[string]any{"image": c.Image, "ports": nonNil(c.Ports), "containerId": c.ID}
	if len(c.ExposedPorts) > 0 {
		props["exposedPorts"] = c.ExposedPorts
	}
	if c.NetworkMode != "" {
		props["networkMode"] = c.NetworkMode
	}
	if c.ComposeProject != nil {
		props["project"] = *c.ComposeProject
	}
	if c.MonitorID != nil {
		props["monitorId"] = *c.MonitorID
	}
	if c.ServiceID != nil {
		props["serviceId"] = *c.ServiceID
	}
	if len(c.EnvHints) > 0 {
		env := make([]string, len(c.EnvHints))
		for i, h := range c.EnvHints {
			env[i] = h.Key + "=" + h.Value
		}
		props["env"] = env
	}
	if e := b.egressProp(mid, "container:"+c.Name); e != nil {
		props["egress"] = e
	}
	n := b.node(Node{ID: r.id, Kind: "container", Layer: "workload", Label: c.Name, Sublabel: strp(shortImage(c.Image)), MachineID: &mid,
		Props: props, Sources: []Source{b.src("docker", fmt.Sprintf("container %s on %s", c.Name, mf.m.Name))}, Link: strp("/containers/" + url.PathEscape(c.ID))})
	n.Status, n.StatusText = containerStatus(c)
	if c.MonitorID != nil {
		if mon, ok := b.f.Monitors[*c.MonitorID]; ok {
			if s := monitorStatus(mon.Status); s != "unknown" {
				n.Status = s
				n.Sources = append(n.Sources, b.src("uptime", fmt.Sprintf("monitor:%d", mon.ID)))
			}
		}
	}
	if mf.off {
		n.Status, n.StatusText = "unknown", strp("The machine is off: this is the last known state")
	}
	if c.ComposeProject != nil {
		b.zone(fmt.Sprintf("project:%d:%s", mid, *c.ComposeProject), *c.ComposeProject, "fact", n.ID)
	}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func shortImage(img string) string {
	if i := strings.Index(img, "@sha256:"); i > 0 {
		img = img[:i]
	}
	if i := strings.LastIndex(img, "/"); i >= 0 {
		img = img[i+1:]
	}
	return img
}

func containerStatus(c fleet.ContainerView) (string, *string) {
	switch c.State {
	case "running":
		if c.Health != nil && *c.Health == "unhealthy" {
			return "degraded", strp("Running but its health check fails")
		}
		return "up", nil
	case "restarting":
		if c.RestartCount == 1 {
			return "degraded", strp("Restarting (1 restart)")
		}
		return "degraded", strp(fmt.Sprintf("Restarting (%d restarts)", c.RestartCount))
	case "paused":
		return "paused", strp("Paused")
	case "exited", "dead", "created":
		if c.ExitCode == 0 && c.State == "exited" {
			return "off", strp("Stopped (exited with code 0)")
		}
		return "down", strp(fmt.Sprintf("Stopped (code %d)", c.ExitCode))
	}
	return "unknown", nil
}

func (b *builder) findCtr(m *mfacts, key string, project *string) *cref {
	key = strings.ToLower(key)
	var any *cref
	for _, r := range b.ctrs {
		if r.m != m {
			continue
		}
		for _, k := range r.keys {
			if k != key {
				continue
			}
			if project != nil && r.c.ComposeProject != nil && *r.c.ComposeProject == *project {
				return r
			}
			if any == nil {
				any = r
			}
		}
	}
	return any
}

func (b *builder) containerEdges(r *cref) {
	c, mf := r.c, r.m
	mode := c.NetworkMode
	attached := false
	for _, n := range c.Networks {
		if n.Name == "host" || n.Name == "none" || n.Name == "" {
			continue
		}
		nid := netNode(mf.m.ID, n.Name)
		sub := n.Driver
		if n.Subnet != "" {
			sub = strings.TrimPrefix(sub+" · "+n.Subnet, " · ")
		}
		mid := mf.m.ID
		nn := b.node(Node{ID: nid, Kind: "network", Layer: "network", Label: n.Name, Sublabel: strp(sub), MachineID: &mid, Status: "up",
			Props: map[string]any{"driver": n.Driver, "subnet": n.Subnet}, Sources: []Source{b.src("docker", "network "+n.Name+" on "+mf.m.Name)}})
		if mf.off {
			nn.Status = "unknown"
		}
		b.edge("hosts", mf.id, nid, "", b.src("docker", "network "+n.Name))
		b.edge("member", nid, r.id, n.IP, b.src("docker", c.Name))
		attached = true
	}
	switch {
	case strings.HasPrefix(mode, "container:"):
		target := strings.TrimPrefix(mode, "container:")
		if t := b.findCtr(mf, target, nil); t != nil {
			kind, label := "network_of", "uses the network of "+t.c.Name
			if isVPNImage(t.c.Image) {
				kind, label = "vpn", "exits through "+t.c.Name
			}
			b.edge(kind, r.id, t.id, label, b.src("docker", "network_mode "+mode))
		}
	case mode == "host" || !attached:
		label := "host network"
		if mode != "host" {
			label = ""
		}
		b.edge("runs", mf.id, r.id, label, b.src("docker", c.Name))
	}
	if isVPNImage(c.Image) && c.State == "running" && b.usedAsNetwork(r) {
		b.inferred("vpn", r.id, "internet", "VPN tunnel", 0.9,
			"The image "+shortImage(c.Image)+" is a VPN client and other containers use its network: their traffic leaves to the internet through the tunnel.",
			b.src("rule", "image "+shortImage(c.Image)))
	}
	// depends_on: "svc:condition:restart,…" (Compose v2 label).
	if dep := c.Labels["com.docker.compose.depends_on"]; dep != "" {
		for _, part := range strings.Split(dep, ",") {
			svc, _, _ := strings.Cut(strings.TrimSpace(part), ":")
			if t := b.findCtr(mf, svc, c.ComposeProject); t != nil {
				b.edge("depends_on", r.id, t.id, "", b.src("docker", "depends_on: "+svc))
			}
		}
	}
	for _, h := range c.EnvHints {
		host := hintHost(h.Value)
		if host == "" {
			continue
		}
		t := b.findCtr(mf, host, c.ComposeProject)
		if t == nil || t == r {
			continue
		}
		s := b.src("docker", h.Key+"="+h.Value)
		if e := b.edges[edgeID("depends_on", r.id, t.id)]; e != nil {
			e.Sources = append(e.Sources, s)
			continue
		}
		b.edge("references", r.id, t.id, h.Key, s)
	}
}

func (b *builder) usedAsNetwork(r *cref) bool {
	for _, o := range b.ctrs {
		if o.m == r.m && strings.HasPrefix(o.c.NetworkMode, "container:") {
			t := strings.ToLower(strings.TrimPrefix(o.c.NetworkMode, "container:"))
			for _, k := range r.keys {
				if k == t {
					return true
				}
			}
		}
	}
	return false
}

// hintHost is the host an env value names: "immich-postgres",
// "redis:6379", "mqtt://mosquitto:1883".
func hintHost(v string) string {
	v = strings.TrimSpace(v)
	if strings.Contains(v, "://") {
		u, err := url.Parse(v)
		if err != nil {
			return ""
		}
		return u.Hostname()
	}
	if h, _, err := net.SplitHostPort(v); err == nil {
		return h
	}
	if strings.ContainsAny(v, " /=") {
		return ""
	}
	return v
}

// --- units ---

func (b *builder) units(ms []*mfacts) {
	for _, mf := range ms {
		for _, u := range b.f.Units[mf.m.ID] {
			if len(u.Ports) == 0 {
				continue
			}
			mid := mf.m.ID
			ports := make([]string, len(u.Ports))
			for i, p := range u.Ports {
				ports[i] = strconv.Itoa(p)
			}
			n := b.node(Node{ID: unitNode(mid, u.Name), Kind: "unit", Layer: "workload", Label: strings.TrimSuffix(u.Name, ".service"),
				Sublabel: strp(u.Description), MachineID: &mid, Props: unitProps(u.Name, ports, b.egressProp(mid, "unit:"+u.Name)),
				Sources: []Source{b.src("agent", "unit "+u.Name+" on "+mf.m.Name)}, Link: strp(fmt.Sprintf("/machines/%d", mid))})
			switch u.ActiveState {
			case "active", "reloading":
				n.Status = "up"
			case "failed":
				n.Status, n.StatusText = "down", strp("The unit has failed")
			case "inactive":
				n.Status = "off"
			}
			if mf.off {
				n.Status, n.StatusText = "unknown", strp("The machine is off: this is the last known state")
			}
			b.edge("runs", mf.id, n.ID, "", b.src("agent", u.Name))
			b.zone(fmt.Sprintf("machine:%d", mid), mf.m.Name, "fact", n.ID)
		}
	}
}

func unitProps(name string, ports []string, egress map[string]any) map[string]any {
	p := map[string]any{"unit": name, "ports": ports}
	if egress != nil {
		p["egress"] = egress
	}
	return p
}

// egressProp is what the agent saw this owner connected to: the start of the
// observation and the public endpoints (most seen first). nil when the
// machine has no observation, which the map shows as «No data».
func (b *builder) egressProp(mid int64, owner string) map[string]any {
	v, ok := b.f.Egress[mid]
	if !ok {
		return nil
	}
	flows := v.Owners[owner]
	dests := make([]map[string]any, 0, min(len(flows), 20))
	for i, f := range flows {
		if i == 20 {
			break
		}
		dests = append(dests, map[string]any{"remote": f.Remote, "proto": f.Proto, "first": f.First.UnixMilli(), "last": f.Last.UnixMilli()})
	}
	return map[string]any{"since": v.Since.UnixMilli(), "total": len(flows), "destinations": dests}
}

// --- proxy routes ---

func (b *builder) proxy() *cref {
	var best *cref
	for _, r := range b.ctrs {
		img := strings.ToLower(r.c.Image + " " + r.c.Name)
		if !strings.Contains(img, "caddy") {
			continue
		}
		if best == nil || (r.c.State == "running" && best.c.State != "running") || (r.c.Local && !best.c.Local) {
			best = r
		}
	}
	return best
}

// nativeProxy is the machine whose proxy is a service and not a container; nil
// when several could be.
func (b *builder) nativeProxy(kind proxy.Kind, ms []*mfacts) (pm *mfacts) {
	unit := map[proxy.Kind]string{proxy.Caddyfile: "caddy.service", proxy.TraefikAPI: "traefik.service"}[kind]
	for _, mf := range ms {
		if !slices.ContainsFunc(b.f.Units[mf.m.ID], func(u agentproto.Unit) bool {
			return u.ActiveState == "active" && u.Name == unit
		}) {
			continue
		}
		if mf.m.Local {
			return mf
		}
		if pm != nil {
			return nil
		}
		pm = mf
	}
	return pm
}

func (b *builder) routes(ms []*mfacts) {
	px := b.proxy()
	for _, rt := range b.f.Routes {
		id := "route:" + strings.ToLower(rt.Host)
		props := map[string]any{"host": rt.Host, "upstream": rt.Upstream, "protected": rt.Protected}
		n := b.node(Node{ID: id, Kind: "route", Layer: "route", Label: rt.Host, Sublabel: strp(rt.Upstream), Props: props,
			Sources: []Source{b.src(discovery.ProxySource, rt.Host)}})
		if px != nil {
			b.edge("proxies", px.id, id, "", b.src(discovery.ProxySource, rt.Host))
		}
		target, why := b.resolve(rt.Upstream, rt.Kind, px, ms)
		if target != "" {
			b.edge("routes_to", id, target, upstreamPort(rt.Upstream), b.src(discovery.ProxySource, rt.Host+" → "+rt.Upstream))
			n.Status, n.StatusText = b.nodes[target].Status, nil
		} else {
			n.StatusText = strp(why)
		}
	}
}

func upstreamPort(up string) string {
	h := up
	if strings.Contains(h, "://") {
		if u, err := url.Parse(h); err == nil {
			return u.Port()
		}
	}
	if _, p, err := net.SplitHostPort(h); err == nil {
		return p
	}
	return ""
}

// resolve finds what a reverse_proxy upstream points at.
func (b *builder) resolve(up string, kind proxy.Kind, px *cref, ms []*mfacts) (string, string) {
	if strings.TrimSpace(up) == "" {
		return "", "The route does not forward to any service (it has no reverse_proxy)"
	}
	raw := up
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return "", "Can't understand the destination '" + up + "'"
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	var pm *mfacts
	if px != nil {
		pm = px.m
	} else {
		pm = b.nativeProxy(kind, ms)
	}
	// The host itself: localhost, host.docker.internal, a machine's address or name.
	var onMachine *mfacts
	switch host {
	case "localhost", "127.0.0.1", "::1", "host.docker.internal", "172.17.0.1":
		onMachine = pm
	default:
		if ip, err := netip.ParseAddr(host); err == nil {
			onMachine = holder(ms, ip, "")
		} else if px == nil || b.findCtr(pm, host, nil) == nil { // Docker resolves its containers first
			onMachine = named(ms, host)
		}
	}
	if onMachine != nil {
		for _, r := range b.ctrs {
			if r.m != onMachine {
				continue
			}
			for _, p := range r.c.Ports {
				if strings.SplitN(p, "/", 2)[0] == port {
					return r.id, ""
				}
			}
			if r.c.NetworkMode == "host" {
				for _, p := range r.c.ExposedPorts {
					if strings.SplitN(p, "/", 2)[0] == port {
						return r.id, ""
					}
				}
			}
		}
		for _, un := range b.f.Units[onMachine.m.ID] {
			for _, p := range un.Ports {
				if strconv.Itoa(p) == port {
					if id := unitNode(onMachine.m.ID, un.Name); b.nodes[id] != nil {
						return id, ""
					}
				}
			}
		}
		return onMachine.id, ""
	}
	// A container name, compose service or alias: the proxy's machine first.
	if px != nil {
		if r := b.findCtr(pm, host, nil); r != nil {
			return r.id, ""
		}
	}
	for _, mf := range ms {
		if r := b.findCtr(mf, host, nil); r != nil {
			return r.id, ""
		}
	}
	// A LAN device.
	for _, d := range b.f.Devices {
		if d.IP == host {
			if id := devNode(d.MAC); b.nodes[id] != nil {
				return id, ""
			}
		}
	}
	// Only a name of Docker's has to be in the house: an address may be of a
	// machine that nobody watches, and localhost is of the proxy's.
	if host == "localhost" || strings.ContainsAny(host, ".:") {
		return "", "Farranest doesn't know what is at '" + up + "'"
	}
	return "", "Can't find '" + up + "' among the containers, machines or devices"
}

// --- Inicio services ---

func (b *builder) services(ms []*mfacts) {
	byService := map[int64]string{}
	for _, r := range b.ctrs {
		if r.c.ServiceID != nil {
			byService[*r.c.ServiceID] = r.id
		}
	}
	for _, s := range b.f.Services {
		target := byService[s.ID]
		u, _ := url.Parse(s.URL)
		host := ""
		if u != nil {
			host = strings.ToLower(u.Hostname())
		}
		if target == "" && s.Source == discovery.ProxySource {
			if id := "route:" + strings.ToLower(s.SourceRef); b.nodes[id] != nil {
				target = id
			}
		}
		if target == "" && host != "" && b.nodes["route:"+host] != nil {
			target = "route:" + host
		}
		if target == "" && s.Source == "systemd" {
			for _, mf := range ms {
				if mf.m.Local {
					if id := unitNode(mf.m.ID, s.SourceRef); b.nodes[id] != nil {
						target = id
					}
				}
			}
		}
		var mon *Monitor
		if s.MonitorID != nil {
			if m, ok := b.f.Monitors[*s.MonitorID]; ok {
				mon = &m
			}
		}
		if target == "" {
			n := b.node(Node{ID: fmt.Sprintf("svc:%d", s.ID), Kind: "service", Layer: "route", Label: s.Name, Sublabel: strp(host),
				Props: map[string]any{"url": s.URL, "serviceId": s.ID}, Sources: []Source{b.src("home", fmt.Sprintf("service:%d", s.ID))}})
			if s.MonitorID != nil {
				n.Props["monitorId"] = *s.MonitorID
				n.Link = strp(fmt.Sprintf("/uptime/%d", *s.MonitorID))
			}
			if mon != nil {
				n.Status = monitorStatus(mon.Status)
				n.StatusText = strp(mon.Message)
			}
			// The device or machine its URL points at. A card with no address
			// points at none: nameless devices would all match it.
			if host != "" {
				for _, d := range b.f.Devices {
					if d.IP == host || strings.EqualFold(d.Hostname, host) {
						if b.nodes[devNode(d.MAC)] != nil {
							b.edge("routes_to", n.ID, devNode(d.MAC), "", b.src("home", s.URL))
						}
					}
				}
				if mf := named(ms, host); mf != nil {
					b.edge("routes_to", n.ID, mf.id, "", b.src("home", s.URL))
				}
			}
			continue
		}
		n := b.nodes[target]
		n.Props["serviceId"] = s.ID
		n.Props["serviceName"] = s.Name
		if s.Icon != "" {
			n.Props["icon"] = s.Icon
		}
		n.Sources = append(n.Sources, b.src("home", fmt.Sprintf("service:%d", s.ID)))
		if mon != nil && n.Kind == "route" {
			n.Props["monitorId"] = mon.ID
			n.Status = monitorStatus(mon.Status)
			if mon.Message != "" && n.Status != "up" {
				n.StatusText = strp(mon.Message)
			}
			n.Link = strp(fmt.Sprintf("/uptime/%d", mon.ID))
			n.Sources = append(n.Sources, b.src("uptime", fmt.Sprintf("monitor:%d", mon.ID)))
		}
	}
}
