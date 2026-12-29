// Package diagrams keeps the homelab map's diagrams (docs: website "Homelab
// map"; ARCHITECTURE.md, "Homelab map diagrams"): archify pages built from
// the fact graph of internal/homelab, never from guesses. Without AI the hub
// lays them out itself (build.go); with AI the "diagrams" agent improves
// them (agent.go) under the same checks. Both render through the optional
// farranest-archify container (internal/archify).
package diagrams

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/farravid/farranest/internal/homelab"
)

// Facts are what the diagrams draw, and nothing else. Statuses, metrics and
// times are left out on purpose: they change all day and no diagram shows
// them. Every text comes from outside (container, device and host names) and
// is cleaned (clean) before it is kept.
type Facts struct {
	Router   *Router   `json:"router,omitempty"`
	LANs     []string  `json:"lans,omitempty"`
	Tailnet  bool      `json:"tailnet,omitempty"`
	Machines []Machine `json:"machines"`
	Proxy    *Proxy    `json:"proxy,omitempty"`
	Routes   []Route   `json:"routes,omitempty"`
	// Devices is how many LAN devices the scanner sees that are not a
	// machine or the router.
	Devices int `json:"devices,omitempty"`
	// Jobs are the backups and tasks the machines run on a schedule, and
	// Stores the backup stores and what they keep: what the diagrams of the
	// copies draw. They come from Service.Jobs, not from the graph.
	Jobs   []Job         `json:"jobs,omitempty"`
	Stores []BackupStore `json:"stores,omitempty"`
	// Unconfirmed are deductions of the graph (inferred edges) and routes
	// whose destination is unknown: they go to the "Unconfirmed" card, never
	// drawn as a fact.
	Unconfirmed []string `json:"unconfirmed,omitempty"`
}

type Router struct {
	Label string `json:"label"`
	IP    string `json:"ip"`
}

type Machine struct {
	Slug        string      `json:"slug"`
	Name        string      `json:"name"`
	IP          string      `json:"ip,omitempty"`
	OS          string      `json:"os,omitempty"`
	TailscaleIP string      `json:"tailscaleIp,omitempty"`
	Containers  []Container `json:"containers,omitempty"`
	Units       []Unit      `json:"units,omitempty"`
	// Node is the machine's id in the graph (Summarize reads its status there).
	Node string `json:"-"`
}

type Container struct {
	Name    string `json:"name"`
	Image   string `json:"image,omitempty"` // without registry path or tag
	Project string `json:"project,omitempty"`
	// Via is the container whose network this one uses; VPN says that one
	// is a VPN client.
	Via       string   `json:"via,omitempty"`
	VPN       bool     `json:"vpn,omitempty"`
	HostNet   bool     `json:"hostNetwork,omitempty"`
	Ports     []string `json:"ports,omitempty"`
	DependsOn []string `json:"dependsOn,omitempty"`
	// Uses are containers an environment variable of this one names
	// ("db (DB_HOST)"): who talks to whom, beyond compose's depends_on.
	Uses []string `json:"uses,omitempty"`
	// Hosts are the proxy routes that end here.
	Hosts []string `json:"hosts,omitempty"`
}

type Unit struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Ports       []string `json:"ports,omitempty"`
	Hosts       []string `json:"hosts,omitempty"`
}

// Job is a backup or a task a machine runs on a schedule. Machine is the
// machine's name in what Service.Jobs returns and its slug in the facts.
type Job struct {
	Machine  string `json:"machine"`
	Name     string `json:"name"`
	Kind     string `json:"kind"` // backup | task
	Tool     string `json:"tool,omitempty"`
	Schedule string `json:"schedule,omitempty"`
	// What a backup saves, where it goes and how much it keeps, when
	// Farranest knows it (a backup plan).
	Paths []string `json:"paths,omitempty"`
	To    string   `json:"to,omitempty"`
	Keep  string   `json:"keep,omitempty"`
}

// BackupStore is a backup store on a machine (a PBS datastore) and the guests and
// hosts it keeps ("vm/101", "host/atlas").
type BackupStore struct {
	Machine string   `json:"machine"`
	Kind    string   `json:"kind"`
	Name    string   `json:"name"`
	Keeps   []string `json:"keeps,omitempty"`
}

// maxJobs bounds the jobs and stores per machine that go to the facts.
const maxJobs = 40

// AddJobs puts jobs and stores into the facts, each on the machine whose
// name it carries (dropped when there is no such machine), cleaned.
func (f *Facts) AddJobs(jobs []Job, stores []BackupStore) {
	slug := map[string]string{}
	for _, m := range f.Machines {
		slug[m.Name] = m.Slug
	}
	per := map[string]int{}
	for _, j := range jobs {
		s, ok := slug[clean(j.Machine)]
		if !ok || per[s] == maxJobs || (j.Kind != "backup" && j.Kind != "task") {
			continue
		}
		per[s]++
		paths := cleanAll(j.Paths)
		if len(paths) > 10 {
			paths = append(paths[:10], fmt.Sprintf("+%d more", len(j.Paths)-10))
		}
		f.Jobs = append(f.Jobs, Job{Machine: s, Name: clean(j.Name), Kind: j.Kind, Tool: clean(j.Tool, 40), Schedule: clean(j.Schedule, 60),
			Paths: paths, To: clean(j.To, 160), Keep: clean(j.Keep, 80)})
	}
	for _, st := range stores {
		s, ok := slug[clean(st.Machine)]
		if !ok || per[s] == maxJobs {
			continue
		}
		per[s]++
		keeps := cleanAll(st.Keeps)
		if len(keeps) > 30 {
			keeps = append(keeps[:30], fmt.Sprintf("+%d more", len(st.Keeps)-30))
		}
		f.Stores = append(f.Stores, BackupStore{Machine: s, Kind: clean(st.Kind, 20), Name: clean(st.Name), Keeps: keeps})
	}
	*f = f.Clean()
}

type Proxy struct {
	Name    string `json:"name"`    // the container
	Machine string `json:"machine"` // its machine's slug
	Image   string `json:"image,omitempty"`
}

type Route struct {
	Host      string `json:"host"`
	Protected bool   `json:"protected,omitempty"`
	// Target is "<machine slug>/<container or unit>", "device:<label>",
	// "machine:<slug>" or "" when the destination is unknown.
	Target string `json:"target,omitempty"`
}

// From takes the facts out of the homelab graph.
func From(g *homelab.Graph) Facts {
	var f Facts
	if g == nil {
		return f
	}
	nodes := map[string]homelab.Node{}
	for _, n := range g.Nodes {
		nodes[n.ID] = n
	}
	machines := map[string]*Machine{}
	ctrs := map[string]*Container{}
	units := map[string]*Unit{}
	slugs := map[string]bool{}
	var order []string
	for _, n := range g.Nodes {
		switch n.Kind {
		case "machine":
			m := &Machine{Name: clean(n.Label), IP: propS(n, "ip"), TailscaleIP: propS(n, "tailscaleIp"), Node: n.ID}
			m.OS = clean(firstNonEmpty(propS(n, "osVersion"), propS(n, "os")))
			m.Slug = unique(slugify(m.Name), slugs)
			machines[n.ID] = m
			order = append(order, n.ID)
			if m.TailscaleIP != "" {
				f.Tailnet = true
			}
		case "router":
			if f.Router == nil || n.ID == "router" {
				f.Router = &Router{Label: clean(n.Label), IP: propS(n, "ip")}
			}
		case "network":
			if strings.HasPrefix(n.ID, "lan:") {
				f.LANs = append(f.LANs, propS(n, "subnet"))
			}
		case "device":
			f.Devices++
		}
	}
	mid := func(n homelab.Node) string {
		if n.MachineID == nil {
			return ""
		}
		return fmt.Sprintf("machine:%d", *n.MachineID)
	}
	for _, n := range g.Nodes {
		m := machines[mid(n)]
		if m == nil {
			continue
		}
		switch n.Kind {
		case "container":
			c := Container{Name: clean(n.Label), Image: clean(imageName(propS(n, "image"))), Project: clean(propS(n, "project")),
				HostNet: propS(n, "networkMode") == "host", Ports: cleanAll(propList(n, "ports"))}
			if Ephemeral(c) {
				continue
			}
			m.Containers = append(m.Containers, c)
		case "unit":
			m.Units = append(m.Units, Unit{Name: clean(n.Label), Description: clean(deref(n.Sublabel)), Ports: cleanAll(propList(n, "ports"))})
		}
	}
	// Pointers only once the slices stop growing.
	for id, m := range machines {
		for i := range m.Containers {
			ctrs[fmt.Sprintf("ctr:%s:%s", strings.TrimPrefix(id, "machine:"), m.Containers[i].Name)] = &m.Containers[i]
		}
		for i := range m.Units {
			units[fmt.Sprintf("unit:%s:%s", strings.TrimPrefix(id, "machine:"), m.Units[i].Name)] = &m.Units[i]
		}
	}
	ctrOf := func(id string) *Container {
		n, ok := nodes[id]
		if !ok {
			return nil
		}
		return ctrs[fmt.Sprintf("ctr:%s:%s", strings.TrimPrefix(mid(n), "machine:"), clean(n.Label))]
	}
	unitOf := func(id string) *Unit {
		n, ok := nodes[id]
		if !ok {
			return nil
		}
		return units[fmt.Sprintf("unit:%s:%s", strings.TrimPrefix(mid(n), "machine:"), clean(n.Label))]
	}
	for _, e := range g.Edges {
		if e.Inferred {
			why := clean(deref(e.Why), 240)
			if why == "" {
				why = clean(nodes[e.From].Label + " → " + nodes[e.To].Label + ": " + deref(e.Label))
			}
			f.Unconfirmed = append(f.Unconfirmed, why)
			continue
		}
		switch e.Kind {
		case "vpn", "network_of":
			if c, t := ctrOf(e.From), ctrOf(e.To); c != nil && t != nil {
				c.Via = t.Name
				t.VPN = t.VPN || e.Kind == "vpn"
			}
		case "depends_on":
			if c, t := ctrOf(e.From), ctrOf(e.To); c != nil && t != nil {
				c.DependsOn = append(c.DependsOn, t.Name)
			}
		case "references":
			if c, t := ctrOf(e.From), ctrOf(e.To); c != nil && t != nil {
				u := t.Name
				if k := clean(deref(e.Label), 60); k != "" {
					u += " (" + k + ")"
				}
				c.Uses = append(c.Uses, u)
			}
		case "proxies":
			if f.Proxy == nil {
				if n, ok := nodes[e.From]; ok {
					if m := machines[mid(n)]; m != nil {
						f.Proxy = &Proxy{Name: clean(n.Label), Machine: m.Slug, Image: clean(imageName(propS(n, "image")))}
					}
				}
			}
		}
	}
	for _, n := range g.Nodes {
		if n.Kind != "route" {
			continue
		}
		r := Route{Host: clean(n.Label), Protected: propB(n, "protected")}
		for _, e := range g.Edges {
			if e.Kind != "routes_to" || e.From != n.ID {
				continue
			}
			t := nodes[e.To]
			switch t.Kind {
			case "container":
				if c := ctrOf(t.ID); c != nil {
					r.Target = machines[mid(t)].Slug + "/" + c.Name
					c.Hosts = append(c.Hosts, r.Host)
				}
			case "unit":
				if u := unitOf(t.ID); u != nil {
					r.Target = machines[mid(t)].Slug + "/" + u.Name
					u.Hosts = append(u.Hosts, r.Host)
				}
			case "machine":
				r.Target = "machine:" + machines[t.ID].Slug
			case "device":
				r.Target = "device:" + clean(t.Label)
			}
		}
		if r.Target == "" {
			why := clean(deref(n.StatusText), 200)
			if why == "" {
				why = "destination not found"
			}
			f.Unconfirmed = append(f.Unconfirmed, fmt.Sprintf("%s → %s: %s", r.Host, clean(propS(n, "upstream")), why))
		}
		f.Routes = append(f.Routes, r)
	}
	for _, id := range order {
		f.Machines = append(f.Machines, *machines[id])
	}
	return f.Clean()
}

// Clean orders everything (and the lists inside), so the same homelab always
// gives the same facts and the same fingerprint.
func (f Facts) Clean() Facts {
	for i := range f.Machines {
		m := &f.Machines[i]
		for j := range m.Containers {
			c := &m.Containers[j]
			sort.Strings(c.Ports)
			sort.Strings(c.DependsOn)
			sort.Strings(c.Uses)
			sort.Strings(c.Hosts)
		}
		for j := range m.Units {
			sort.Strings(m.Units[j].Ports)
			sort.Strings(m.Units[j].Hosts)
		}
		sort.Slice(m.Containers, func(a, b int) bool { return m.Containers[a].Name < m.Containers[b].Name })
		sort.Slice(m.Units, func(a, b int) bool { return m.Units[a].Name < m.Units[b].Name })
	}
	sort.Slice(f.Machines, func(a, b int) bool { return f.Machines[a].Name < f.Machines[b].Name })
	sort.Slice(f.Routes, func(a, b int) bool { return f.Routes[a].Host < f.Routes[b].Host })
	sort.Slice(f.Jobs, func(a, b int) bool {
		x, y := f.Jobs[a], f.Jobs[b]
		return x.Machine+"\x00"+x.Name+"\x00"+x.Schedule < y.Machine+"\x00"+y.Name+"\x00"+y.Schedule
	})
	sort.Slice(f.Stores, func(a, b int) bool {
		return f.Stores[a].Machine+"\x00"+f.Stores[a].Name < f.Stores[b].Machine+"\x00"+f.Stores[b].Name
	})
	sort.Strings(f.LANs)
	sort.Strings(f.Unconfirmed)
	return f
}

// Empty: nothing to draw yet (no machine has reported).
func (f Facts) Empty() bool { return len(f.Machines) == 0 }

// Machine finds a machine by slug.
func (f Facts) Machine(slug string) (Machine, bool) {
	for _, m := range f.Machines {
		if m.Slug == slug {
			return m, true
		}
	}
	return Machine{}, false
}

// Lines are the facts as sorted lines, each prefixed with the scope it
// belongs to ("*" for the whole homelab, a machine's slug for its own), for
// the fingerprint and to know which diagrams a change touches.
func (f Facts) Lines() []string {
	var l []string
	if f.Router != nil {
		l = append(l, "*|router|"+f.Router.Label+"|"+f.Router.IP)
	}
	for _, s := range f.LANs {
		l = append(l, "*|lan|"+s)
	}
	l = append(l, fmt.Sprintf("*|tailnet|%t", f.Tailnet), fmt.Sprintf("*|devices|%d", bucket(f.Devices)))
	if f.Proxy != nil {
		l = append(l, "*|proxy|"+f.Proxy.Machine+"|"+f.Proxy.Name)
	}
	for _, r := range f.Routes {
		scope := "*"
		if s, _, ok := strings.Cut(r.Target, "/"); ok {
			scope = s
		}
		l = append(l, fmt.Sprintf("%s|route|%s|%s|login=%t", scope, r.Host, r.Target, r.Protected))
	}
	for _, u := range f.Unconfirmed {
		l = append(l, "*|unconfirmed|"+u)
	}
	for _, j := range f.Jobs {
		l = append(l, fmt.Sprintf("%s|job|%s|%s|%s|%s|to=%s|paths=%s|keep=%s", j.Machine, j.Name, j.Kind, j.Tool, j.Schedule, j.To, strings.Join(j.Paths, ","), j.Keep))
	}
	for _, s := range f.Stores {
		l = append(l, fmt.Sprintf("%s|store|%s|%s|keeps=%s", s.Machine, s.Name, s.Kind, strings.Join(s.Keeps, ",")))
	}
	for _, m := range f.Machines {
		l = append(l, fmt.Sprintf("%s|machine|%s|%s|%s|ts=%s", m.Slug, m.Name, m.IP, m.OS, m.TailscaleIP))
		for _, c := range m.Containers {
			l = append(l, fmt.Sprintf("%s|container|%s|%s|%s|via=%s|vpn=%t|host=%t|ports=%s|deps=%s|uses=%s", m.Slug, c.Name, c.Image, c.Project,
				c.Via, c.VPN, c.HostNet, strings.Join(c.Ports, ","), strings.Join(c.DependsOn, ","), strings.Join(c.Uses, ",")))
		}
		for _, u := range m.Units {
			l = append(l, fmt.Sprintf("%s|unit|%s|%s|ports=%s", m.Slug, u.Name, u.Description, strings.Join(u.Ports, ",")))
		}
	}
	sort.Strings(l)
	return l
}

// bucket rounds the device count so a phone joining the wifi does not
// redraw the map: the diagram says "about N".
func bucket(n int) int {
	switch {
	case n < 10:
		return n
	case n < 100:
		return n / 10 * 10
	}
	return n / 50 * 50
}

// Fingerprint changes only when what the diagrams draw does.
func (f Facts) Fingerprint() string {
	h := sha256.New()
	for _, l := range f.Lines() {
		fmt.Fprintln(h, l)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// Diff says, line by line, what changed from prev to f.
func (f Facts) Diff(prev Facts) (added, removed []string) {
	was := map[string]bool{}
	for _, l := range prev.Lines() {
		was[l] = true
	}
	now := map[string]bool{}
	for _, l := range f.Lines() {
		now[l] = true
		if !was[l] {
			added = append(added, l)
		}
	}
	for _, l := range prev.Lines() {
		if !now[l] {
			removed = append(removed, l)
		}
	}
	return
}

// A container nobody named (docker run without --name: "happy_turing") or
// one Farranest runs for a moment is a one-off that no diagram draws.
var randomName = regexp.MustCompile(`^[a-z]+_[a-z]+$`)

func Ephemeral(c Container) bool {
	if c.Project != "" {
		return false
	}
	return randomName.MatchString(c.Name) || strings.HasPrefix(c.Name, "farranest-run-") || strings.HasPrefix(c.Name, "farranest-task-")
}

// clean makes an outside text safe to keep and to put in a prompt as data:
// one line, no control characters, at most 120 runes (or max).
func clean(s string, max ...int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == 0x2028 || r == 0x2029 {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	limit := 120
	if len(max) > 0 {
		limit = max[0]
	}
	if r := []rune(s); len(r) > limit {
		s = string(r[:limit])
	}
	return s
}

func cleanAll(in []string) []string {
	var out []string
	for _, s := range in {
		if s = clean(s, 40); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// imageName is the image without its registry path, tag or digest: an
// update of a version does not change what a diagram draws.
func imageName(img string) string {
	if i := strings.IndexByte(img, '@'); i >= 0 {
		img = img[:i]
	}
	if i := strings.LastIndexByte(img, ':'); i > strings.LastIndexByte(img, '/') {
		img = img[:i]
	}
	if i := strings.LastIndexByte(img, '/'); i >= 0 {
		img = img[i+1:]
	}
	return img
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

func slugify(s string) string {
	s = strings.Trim(slugRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > 24 {
		s = strings.Trim(s[:24], "-")
	}
	if s == "" {
		s = "machine"
	}
	return s
}

// unique is s, or s with the first number after it that seen does not have yet.
func unique(s string, seen map[string]bool) string {
	out := s
	for i := 2; seen[out]; i++ {
		out = fmt.Sprintf("%s-%d", s, i)
	}
	seen[out] = true
	return out
}

func propS(n homelab.Node, k string) string {
	if v, ok := n.Props[k].(string); ok {
		return clean(v)
	}
	return ""
}

func propB(n homelab.Node, k string) bool {
	v, _ := n.Props[k].(bool)
	return v
}

func propList(n homelab.Node, k string) []string {
	switch v := n.Props[k].(type) {
	case []string:
		return v
	case []any:
		var out []string
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}
