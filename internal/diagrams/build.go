package diagrams

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/farravid/farranest/internal/l10n"
)

// The deterministic diagrams: what the hub draws without AI. Positions and
// sizes are set here, because archify's automatic layout gives one long
// column with clipped text for an architecture. The canvas stays within
// archify's readable width (1240 px).

const (
	maxWidth = 1240
	margin   = 40
	nodeH    = 58
	gapX     = 26
	gapY     = 24
	// Room above a framed group for its title.
	frameTop = 34
	framePad = 14
	// MaxDiagrams is the most diagrams the map keeps.
	MaxDiagrams = 10
	// Overview is the general diagram's name.
	Overview = "overview"
)

// Spec is one diagram ready for archify: its name (the page's file name),
// type, IR and, optionally, its story brief.
type Spec struct {
	Name  string          `json:"name"`
	Type  string          `json:"type"`
	IR    json.RawMessage `json:"ir"`
	Story json.RawMessage `json:"story,omitempty"`
}

// The architecture IR, as much of it as the hub writes.
type arch struct {
	SchemaVersion int        `json:"schema_version"`
	DiagramType   string     `json:"diagram_type"`
	Meta          archMeta   `json:"meta"`
	Components    []comp     `json:"components"`
	Boundaries    []boundary `json:"boundaries,omitempty"`
	Connections   []conn     `json:"connections,omitempty"`
	Cards         []card     `json:"cards,omitempty"`
}

type archMeta struct {
	Title          string `json:"title"`
	Output         string `json:"output"`
	QualityProfile string `json:"quality_profile"`
	Locale         string `json:"locale"`
	ParentHref     string `json:"parentHref,omitempty"`
}

type comp struct {
	ID          string     `json:"id"`
	Type        string     `json:"type"`
	Label       string     `json:"label"`
	Sublabel    string     `json:"sublabel,omitempty"`
	Tag         string     `json:"tag,omitempty"`
	Brand       string     `json:"brand,omitempty"`
	Href        string     `json:"href,omitempty"`
	Explanation string     `json:"explanation,omitempty"`
	Pos         [2]float64 `json:"pos"`
	Size        [2]float64 `json:"size"`
}

type boundary struct {
	Kind  string   `json:"kind"`
	Label string   `json:"label"`
	Wraps []string `json:"wraps"`
	Pad   float64  `json:"pad,omitempty"`
}

type conn struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Label   string `json:"label,omitempty"`
	Variant string `json:"variant,omitempty"`
}

type card struct {
	Dot   string   `json:"dot"`
	Title string   `json:"title"`
	Items []string `json:"items"`
}

// Build draws the homelab from its facts: a general view and one diagram
// per machine that runs something, at most MaxDiagrams in all. brands are
// the brand-mark ids archify knows (nil: no logos). lang is "en" or "es".
func Build(f Facts, lang string, brands []string) []Spec {
	b := builder{lang: lang, brands: map[string]bool{}}
	for _, id := range brands {
		b.brands[id] = true
	}
	children := withDiagram(f)
	specs := []Spec{b.overview(f, children)}
	for _, m := range f.Machines {
		if children[m.Slug] {
			specs = append(specs, b.machine(f, m, children))
		}
	}
	return specs
}

// withDiagram says which machines, by slug, have a diagram of their own: the
// first ones that run something, as many as fit next to the overview.
func withDiagram(f Facts) map[string]bool {
	out := map[string]bool{}
	for _, m := range f.Machines {
		if len(m.Containers)+len(m.Units) > 0 && len(out) < MaxDiagrams-1 {
			out[m.Slug] = true
		}
	}
	return out
}

// MachineDiagram is the name of a machine's diagram.
func MachineDiagram(slug string) string { return "machine-" + slug }

type builder struct {
	lang   string
	brands map[string]bool
}

func (b builder) t(format string, a ...any) string {
	return l10n.Translate(b.lang, fmt.Sprintf(format, a...))
}

func (b builder) meta(title, name, parent string) archMeta {
	m := archMeta{Title: title, Output: name + ".html", QualityProfile: "showcase", Locale: b.lang}
	if parent != "" {
		m.ParentHref = parent + ".html"
	}
	return m
}

// brandAlias maps image names to archify's brand ids.
var brandAlias = map[string]string{"postgres": "postgresql", "pgvector": "postgresql", "postgis": "postgresql", "mongo": "mongodb",
	"kafka": "apache-kafka", "node": "node-js", "mysql": "mysql", "influxdb": "influxdb"}

// brand is the archify mark for an image or name, when it has one.
func (b builder) brand(names ...string) string {
	for _, n := range names {
		k := strings.ToLower(n)
		k = strings.TrimSuffix(k, "-ngx")
		first := strings.SplitN(k, "-", 2)[0]
		for _, cand := range []string{k, strings.ReplaceAll(k, "-", ""), first, brandAlias[first]} {
			if b.brands[cand] {
				return cand
			}
		}
	}
	return ""
}

// textW is a node width that fits its label (13 px mono) and sublabel (9 px).
func textW(label, sub string, min float64) float64 {
	w := float64(utf8.RuneCountInString(label))*8.2 + 58
	if s := float64(utf8.RuneCountInString(sub))*5.6 + 50; s > w {
		w = s
	}
	if w < min {
		w = min
	}
	if w > 260 {
		w = 260
	}
	return float64(int(w+1) / 2 * 2)
}

// fit cuts a list into what fits a sublabel of width w: "a · b · c +2".
func longer(a, b string) string {
	if utf8.RuneCountInString(b) > utf8.RuneCountInString(a) {
		return b
	}
	return a
}

func fit(items []string, w float64) string {
	max := int((w - 50) / 5.6)
	out := ""
	for i, it := range items {
		next := it
		if out != "" {
			next = out + " · " + it
		}
		rest := ""
		if i < len(items)-1 {
			rest = fmt.Sprintf(" +%d", len(items)-1-i)
		}
		if utf8.RuneCountInString(next+rest) > max && out != "" {
			return out + fmt.Sprintf(" +%d", len(items)-i)
		}
		out = next
	}
	return out
}

var idRe = strings.NewReplacer(".", "_", ":", "_", "/", "_", " ", "_", "@", "_")

func nodeID(prefix, s string) string {
	id := prefix + "_" + idRe.Replace(strings.ToLower(s))
	var out strings.Builder
	for _, r := range id {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			out.WriteRune(r)
		}
	}
	return out.String()
}

// group is the overview's unit of a machine: a compose project with
// several containers, or a container on its own.
type group struct {
	label string
	apps  []string
	hosts []string
	brand string
	proxy bool
}

func (b builder) groups(f Facts, m Machine) []group {
	byProject := map[string][]Container{}
	var keys []string
	for _, c := range m.Containers {
		if ignored(c.Project, c.Name) {
			continue
		}
		k := c.Project
		if k == "" {
			k = "\x00" + c.Name
		}
		if _, ok := byProject[k]; !ok {
			keys = append(keys, k)
		}
		byProject[k] = append(byProject[k], c)
	}
	sort.Strings(keys)
	var out []group
	for _, k := range keys {
		cs := byProject[k]
		g := group{label: strings.TrimPrefix(k, "\x00")}
		for _, a := range Apps(Facts{Machines: []Machine{{Slug: m.Slug, Name: m.Name, Containers: cs}}}) {
			name := a.Key
			if len(a.Members) == 1 {
				// One container: its own name, not the project's stem.
				name = strings.SplitN(strings.SplitN(a.Members[0], "/", 2)[1], "|", 2)[0]
			}
			if f.Proxy != nil && f.Proxy.Machine == m.Slug && name == f.Proxy.Name {
				continue
			}
			g.apps = append(g.apps, name)
		}
		for _, c := range cs {
			g.hosts = append(g.hosts, c.Hosts...)
			if f.Proxy != nil && f.Proxy.Machine == m.Slug && f.Proxy.Name == c.Name {
				g.proxy = true
			}
		}
		if len(cs) == 1 {
			g.brand = b.brand(cs[0].Image, cs[0].Name)
		}
		out = append(out, g)
	}
	if len(m.Units) > 0 {
		g := group{label: b.t("Native services")}
		for _, u := range m.Units {
			g.apps = append(g.apps, u.Name)
			g.hosts = append(g.hosts, u.Hosts...)
		}
		out = append(out, g)
	}
	return out
}

// overview: Internet → router → each machine, with its apps grouped by
// compose project; the proxy and what it routes to other machines and LAN
// devices. Each machine links to its own diagram.
func (b builder) overview(f Facts, children map[string]bool) Spec {
	a := arch{SchemaVersion: 1, DiagramType: "architecture", Meta: b.meta(b.t("Homelab overview"), Overview, "")}
	x := float64(margin)
	add := func(c comp) { a.Components = append(a.Components, c) }
	used := map[string]bool{}
	add(comp{ID: "internet", Type: "external", Label: "Internet", Pos: [2]float64{x, margin}, Size: [2]float64{120, nodeH}})
	x += 120 + 90
	routerID := ""
	if f.Router != nil {
		routerID = "router"
		label, tag := f.Router.Label, b.t("default gateway")
		w := textW(label, longer(f.Router.IP, tag), 140)
		add(comp{ID: routerID, Type: "security", Label: label, Sublabel: f.Router.IP, Tag: tag, Pos: [2]float64{x, margin}, Size: [2]float64{w, nodeH}})
		a.Connections = append(a.Connections, conn{From: "internet", To: routerID, Label: "WAN"})
		x += w + 90
	}
	devicesID := ""
	if f.Devices > 0 {
		devicesID = "lan_devices"
		sub := b.t("%d seen by the scanner", f.Devices)
		if len(f.LANs) > 0 {
			sub = f.LANs[0] + " · " + sub
		}
		label := b.t("LAN devices")
		w := textW(label, sub, 160)
		add(comp{ID: devicesID, Type: "frontend", Label: label, Sublabel: sub, Pos: [2]float64{x, margin}, Size: [2]float64{w, nodeH}})
		if routerID != "" {
			a.Connections = append(a.Connections, conn{From: routerID, To: devicesID, Label: "LAN"})
		}
	}

	// Machines in columns, wrapping to a new row past the canvas width.
	type column struct {
		m      Machine
		ids    []string
		header string
		w, h   float64
		cols   int
		groups []group
	}
	var cols []column
	for _, m := range f.Machines {
		gs := b.groups(f, m)
		c := column{m: m, groups: gs, cols: 1}
		if len(gs) > 5 {
			c.cols = 2
		}
		cellW := 0.0
		for _, g := range gs {
			if w := textW(g.label, strings.Join(g.apps[:min(len(g.apps), 2)], " · "), 150); w > cellW {
				cellW = w
			}
		}
		if cellW == 0 {
			cellW = 150
		}
		headSub := strings.TrimPrefix(m.IP+" · "+m.OS, " · ")
		c.w = max(float64(c.cols)*cellW+float64(c.cols-1)*gapX, textW(m.Name, headSub, 170))
		rows := (len(gs) + c.cols - 1) / c.cols
		c.h = nodeH + float64(rows)*(nodeH+gapY)
		cols = append(cols, c)
	}
	y := float64(margin) + nodeH + 110
	x = margin + framePad
	rowH := 0.0
	proxyHere := map[string]string{}
	for i := range cols {
		c := &cols[i]
		if x+c.w+framePad > maxWidth && x > margin+framePad {
			x = margin + framePad
			y += rowH + frameTop + framePad*2 + 50
			rowH = 0
		}
		m := c.m
		href := ""
		if children[m.Slug] {
			href = MachineDiagram(m.Slug) + ".html"
		}
		c.header = nodeID("m", m.Slug)
		head := comp{ID: c.header, Type: "backend", Label: m.Name, Sublabel: strings.TrimPrefix(m.IP+" · "+m.OS, " · "), Href: href,
			Pos: [2]float64{x, y}, Size: [2]float64{c.w, nodeH}}
		if m.TailscaleIP != "" {
			head.Tag = "Tailscale " + m.TailscaleIP
		}
		add(head)
		c.ids = append(c.ids, c.header)
		cellW := (c.w - float64(c.cols-1)*gapX) / float64(c.cols)
		for j, g := range c.groups {
			r, k := j/c.cols, j%c.cols
			id := unique(nodeID("g_"+m.Slug, g.label), used)
			typ, sub := "backend", fit(g.apps, cellW)
			if g.label == b.t("Native services") {
				typ = "messagebus"
			}
			if g.proxy {
				typ = "security"
				sub = fit(append([]string{b.t("%s: reverse proxy", f.Proxy.Name)}, g.apps...), cellW)
				proxyHere[m.Slug] = id
			}
			if len(g.apps) == 1 && g.apps[0] == g.label || g.proxy && len(g.apps) == 0 {
				sub = ""
				if len(g.hosts) > 0 {
					sub = g.hosts[0]
				}
				if g.proxy {
					sub = b.t("reverse proxy · %d routes", len(f.Routes))
				}
			}
			add(comp{ID: id, Type: typ, Label: g.label, Sublabel: sub, Brand: g.brand, Href: href,
				Pos: [2]float64{x + float64(k)*(cellW+gapX), y + nodeH + gapY + float64(r)*(nodeH+gapY)}, Size: [2]float64{cellW, nodeH}})
			c.ids = append(c.ids, id)
		}
		a.Boundaries = append(a.Boundaries, boundary{Kind: "region", Label: m.Name, Wraps: c.ids, Pad: framePad})
		if routerID != "" && m.IP != "" {
			a.Connections = append(a.Connections, conn{From: routerID, To: c.header, Label: "LAN"})
		}
		x += c.w + framePad*2 + 48
		rowH = max(rowH, c.h)
	}
	// What the proxy routes outside its own machine.
	if f.Proxy != nil {
		if pid, ok := proxyHere[f.Proxy.Machine]; ok {
			per := map[string]int{}
			for _, r := range f.Routes {
				switch {
				case strings.Contains(r.Target, "/"):
					if s, _, _ := strings.Cut(r.Target, "/"); s != f.Proxy.Machine {
						per[s]++
					}
				}
			}
			for _, c := range cols {
				if n := per[c.m.Slug]; n > 0 {
					a.Connections = append(a.Connections, conn{From: pid, To: c.header, Label: b.t("%d routes", n), Variant: "dashed"})
				}
			}
		}
	}
	a.Cards = b.cards(f.Unconfirmed)
	return Spec{Name: Overview, Type: "architecture", IR: mustJSON(a), Story: b.overviewStory(f, a)}
}

// machine: one machine's containers by compose project, each framed, with
// the routes that reach them and what they depend on.
func (b builder) machine(f Facts, m Machine, children map[string]bool) Spec {
	name := MachineDiagram(m.Slug)
	a := arch{SchemaVersion: 1, DiagramType: "architecture", Meta: b.meta(b.t("%s: what runs on it", m.Name), name, Overview)}
	add := func(c comp) { a.Components = append(a.Components, c) }
	ids := map[string]string{}
	used := map[string]bool{}

	// Top row: the machine and the proxy that reaches it.
	head := nodeID("m", m.Slug)
	headSub := strings.TrimPrefix(m.IP+" · "+m.OS, " · ")
	hw := textW(m.Name, headSub, 200)
	add(comp{ID: head, Type: "backend", Label: m.Name, Sublabel: headSub, Href: Overview + ".html", Pos: [2]float64{margin, margin}, Size: [2]float64{hw, nodeH}})
	if m.TailscaleIP != "" {
		a.Components[0].Tag = "Tailscale " + m.TailscaleIP
	}
	routed := 0
	for _, r := range f.Routes {
		if strings.HasPrefix(r.Target, m.Slug+"/") || r.Target == "machine:"+m.Slug {
			routed++
		}
	}
	proxyID := ""
	if f.Proxy != nil && routed > 0 && f.Proxy.Machine != m.Slug {
		proxyID = "proxy"
		sub := b.t("on %s · %d routes here", f.Proxy.Machine, routed)
		href := ""
		if children[f.Proxy.Machine] {
			href = MachineDiagram(f.Proxy.Machine) + ".html"
		}
		add(comp{ID: proxyID, Type: "security", Label: f.Proxy.Name, Sublabel: sub, Brand: b.brand(f.Proxy.Image, f.Proxy.Name),
			Href: href, Pos: [2]float64{margin + hw + 90, margin}, Size: [2]float64{textW(f.Proxy.Name, sub, 180), nodeH}})
	}

	// Frames: compose projects (several containers), then the loose ones,
	// then the native services. Shelf packing within the width.
	type frame struct {
		label string
		nodes []comp
	}
	byProject := map[string][]Container{}
	var keys []string
	var loose []Container
	for _, c := range m.Containers {
		if c.Project == "" {
			loose = append(loose, c)
			continue
		}
		if _, ok := byProject[c.Project]; !ok {
			keys = append(keys, c.Project)
		}
		byProject[c.Project] = append(byProject[c.Project], c)
	}
	sort.Strings(keys)
	ctrNode := func(c Container) comp {
		sub, tag := c.Image, ""
		isProxy := f.Proxy != nil && f.Proxy.Machine == m.Slug && f.Proxy.Name == c.Name
		if isProxy {
			sub = b.t("reverse proxy · %d routes", len(f.Routes))
		} else if len(c.Hosts) > 0 {
			sub = c.Hosts[0]
			if len(c.Hosts) > 1 {
				sub += fmt.Sprintf(" +%d", len(c.Hosts)-1)
			}
		}
		switch {
		case c.Via != "":
			tag = b.t("network of %s", c.Via)
		case c.HostNet:
			tag = b.t("host network")
		}
		typ := "backend"
		switch {
		case isInfra(c.Image):
			typ = "database"
		case c.VPN || isProxy:
			typ = "security"
		}
		id := unique(nodeID("c", c.Name), used)
		ids[c.Name] = id
		return comp{ID: id, Type: typ, Label: c.Name, Sublabel: sub, Tag: tag, Brand: b.brand(c.Image, c.Name), Size: [2]float64{textW(c.Name, longer(sub, tag), 160), nodeH}}
	}
	var frames []frame
	for _, k := range keys {
		fr := frame{label: k}
		for _, c := range orderByDeps(byProject[k]) {
			fr.nodes = append(fr.nodes, ctrNode(c))
		}
		frames = append(frames, fr)
	}
	if len(loose) > 0 {
		fr := frame{label: b.t("Standalone containers")}
		for _, c := range loose {
			fr.nodes = append(fr.nodes, ctrNode(c))
		}
		frames = append(frames, fr)
	}
	if len(m.Units) > 0 {
		fr := frame{label: b.t("Native services")}
		for _, u := range m.Units {
			sub := u.Description
			if len(u.Hosts) > 0 {
				sub = u.Hosts[0]
			}
			tag := ""
			if len(u.Ports) > 0 {
				tag = ":" + strings.Join(u.Ports[:min(len(u.Ports), 3)], " :")
			}
			id := unique(nodeID("u", u.Name), used)
			fr.nodes = append(fr.nodes, comp{ID: id, Type: "messagebus", Label: u.Name, Sublabel: sub, Tag: tag, Size: [2]float64{textW(u.Name, sub, 160), nodeH}})
		}
		frames = append(frames, fr)
	}
	// Routes of this machine's proxy that end outside a container: a LAN
	// device, a machine's own port.
	if f.Proxy != nil && f.Proxy.Machine == m.Slug {
		fr := frame{label: b.t("Other routes")}
		for _, r := range f.Routes {
			var sub string
			switch {
			case strings.HasPrefix(r.Target, "device:"):
				sub = b.t("LAN device %s", strings.TrimPrefix(r.Target, "device:"))
			case strings.HasPrefix(r.Target, "machine:"):
				sub = b.t("machine %s", strings.TrimPrefix(r.Target, "machine:"))
			default:
				continue
			}
			fr.nodes = append(fr.nodes, comp{ID: unique(nodeID("r", r.Host), used), Type: "external", Label: r.Host, Sublabel: sub, Size: [2]float64{textW(r.Host, sub, 160), nodeH}})
		}
		if len(fr.nodes) > 0 {
			frames = append(frames, fr)
		}
	}
	x, y := float64(margin+framePad), float64(margin+nodeH+70+frameTop)
	shelfH := 0.0
	for _, fr := range frames {
		// Four columns of the widest node are what fits in maxWidth.
		rowsPerCol := max(4, (len(fr.nodes)+3)/4)
		cols := (len(fr.nodes) + rowsPerCol - 1) / rowsPerCol
		rows := min(len(fr.nodes), rowsPerCol)
		colW := 0.0
		for _, n := range fr.nodes {
			colW = max(colW, n.Size[0])
		}
		colW = max(colW, textW(fr.label, "", 0)-20)
		w := float64(cols)*colW + float64(cols-1)*gapX
		h := float64(rows)*nodeH + float64(rows-1)*gapY
		if x+w+framePad > maxWidth && x > margin+framePad {
			x = margin + framePad
			y += shelfH + framePad*2 + frameTop + 30
			shelfH = 0
		}
		var wraps []string
		for i, n := range fr.nodes {
			n.Pos = [2]float64{x + float64(i/rowsPerCol)*(colW+gapX), y + float64(i%rowsPerCol)*(nodeH+gapY)}
			n.Size[0] = colW
			add(n)
			wraps = append(wraps, n.ID)
		}
		a.Boundaries = append(a.Boundaries, boundary{Kind: "region", Label: fr.label, Wraps: wraps, Pad: framePad})
		x += w + framePad*2 + 40
		shelfH = max(shelfH, h)
	}
	for _, c := range m.Containers {
		from, ok := ids[c.Name]
		if !ok {
			continue
		}
		if c.Via != "" {
			if to, ok := ids[c.Via]; ok {
				label := b.t("shared network")
				if containsName(m.Containers, c.Via, func(t Container) bool { return t.VPN }) {
					label = "VPN"
				}
				a.Connections = append(a.Connections, conn{From: from, To: to, Label: label, Variant: "security"})
			}
		}
		for _, d := range c.DependsOn {
			if d == c.Via {
				continue
			}
			if to, ok := ids[d]; ok {
				a.Connections = append(a.Connections, conn{From: from, To: to, Variant: "dashed"})
			}
		}
	}
	if proxyID != "" {
		a.Connections = append(a.Connections, conn{From: proxyID, To: head, Label: b.t("%d routes", routed), Variant: "dashed"})
	}
	var mine []string
	for _, u := range f.Unconfirmed {
		for _, c := range m.Containers {
			if strings.Contains(u, c.Name) {
				mine = append(mine, u)
				break
			}
		}
	}
	a.Cards = b.cards(mine)
	return Spec{Name: name, Type: "architecture", IR: mustJSON(a)}
}

// orderByDeps puts each container right after the one that depends on it,
// so a dependency arrow joins neighbours.
func orderByDeps(cs []Container) []Container {
	byName := map[string]Container{}
	needed := map[string]bool{}
	for _, c := range cs {
		byName[c.Name] = c
		for _, d := range c.DependsOn {
			needed[d] = true
		}
		if c.Via != "" {
			needed[c.Via] = true
		}
	}
	var out []Container
	done := map[string]bool{}
	var put func(c Container)
	put = func(c Container) {
		if done[c.Name] {
			return
		}
		done[c.Name] = true
		out = append(out, c)
		for _, d := range append(append([]string{}, c.DependsOn...), c.Via) {
			if t, ok := byName[d]; ok {
				put(t)
			}
		}
	}
	for _, c := range cs {
		if !needed[c.Name] {
			put(c)
		}
	}
	for _, c := range cs {
		put(c)
	}
	return out
}

func containsName(cs []Container, name string, ok func(Container) bool) bool {
	for _, c := range cs {
		if c.Name == name && ok(c) {
			return true
		}
	}
	return false
}

// cards: what the facts could not confirm. Never drawn as a node or edge.
func (b builder) cards(unconfirmed []string) []card {
	if len(unconfirmed) == 0 {
		return nil
	}
	items := unconfirmed
	if len(items) > 6 {
		items = append(append([]string{}, items[:5]...), b.t("%d more in Infrastructure › Map", len(unconfirmed)-5))
	}
	return []card{{Dot: "amber", Title: b.t("Unconfirmed"), Items: items}}
}

// overviewStory walks the reader from the internet to each machine.
func (b builder) overviewStory(f Facts, a arch) json.RawMessage {
	type point struct {
		Anchor  string `json:"anchor"`
		Title   string `json:"title"`
		Text    string `json:"text"`
		Caption string `json:"caption"`
	}
	type scene struct {
		Title  string  `json:"title"`
		Points []point `json:"points"`
	}
	has := map[string]bool{}
	for _, c := range a.Components {
		has[c.ID] = true
	}
	var entry []point
	entry = append(entry, point{Anchor: "internet", Title: "Internet", Text: b.t("Everything outside the home network."), Caption: b.t("Traffic from outside starts here.")})
	if has["router"] {
		entry = append(entry, point{Anchor: "router", Title: f.Router.Label, Text: b.t("The default gateway the machines report: %s.", f.Router.IP), Caption: b.t("The router joins the internet and the LAN.")})
	}
	if has["lan_devices"] {
		entry = append(entry, point{Anchor: "lan_devices", Title: b.t("LAN devices"), Text: b.t("%d devices the network scanner sees that are not machines with an agent.", f.Devices), Caption: b.t("Phones, TVs and appliances share the LAN.")})
	}
	scenes := []scene{{Title: b.t("How the home network is reached"), Points: entry}}
	var ms []point
	for _, m := range f.Machines {
		id := nodeID("m", m.Slug)
		if !has[id] {
			continue
		}
		n := len(m.Containers)
		ms = append(ms, point{Anchor: id, Title: m.Name, Text: b.t("%d containers and %d native services with open ports.", n, len(m.Units)), Caption: b.t("%s: %s", m.Name, strings.TrimPrefix(m.IP+" · "+m.OS, " · "))})
	}
	if len(ms) > 0 {
		scenes = append(scenes, scene{Title: b.t("What each machine runs"), Points: ms})
	}
	if f.Proxy != nil {
		pid := nodeID("g_"+f.Proxy.Machine, "")
		for _, c := range a.Components {
			if strings.HasPrefix(c.ID, pid) && c.Type == "security" {
				scenes = append(scenes, scene{Title: b.t("How apps are published"), Points: []point{{Anchor: c.ID, Title: f.Proxy.Name,
					Text:    b.t("The reverse proxy serves %d hostnames; each app's diagram shows its own.", len(f.Routes)),
					Caption: b.t("Hostnames reach the apps through the reverse proxy.")}}})
				break
			}
		}
	}
	return mustJSON(map[string]any{"version": 2, "title": b.t("Homelab overview"), "intro": b.t("From the internet to each machine, as Farranest sees it."),
		"outro": b.t("Open a machine to see each container."), "scenes": scenes})
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
