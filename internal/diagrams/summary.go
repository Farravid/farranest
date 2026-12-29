package diagrams

import (
	"fmt"

	"github.com/farravid/farranest/internal/homelab"
)

// Summary is the map in a few lines, for Overview: each machine with what
// runs on it, grouped as its diagram groups it. It comes from the same facts
// as the diagrams, so it needs neither archify nor a model.
type Summary struct {
	Machines []MachineSummary `json:"machines"`
	Router   bool             `json:"router"`
	Routes   int              `json:"routes"`
	Devices  int              `json:"devices"`
}

type MachineSummary struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	IP     string `json:"ip,omitempty"`
	OS     string `json:"os,omitempty"`
	Status string `json:"status"`
	// Diagram is the machine's own diagram ("" when it has none).
	Diagram    string         `json:"diagram,omitempty"`
	Containers int            `json:"containers"`
	Units      int            `json:"units"`
	Services   int            `json:"services"`
	Groups     []SummaryGroup `json:"groups"`
	Native     []string       `json:"native"`
	Problems   []Problem      `json:"problems"`
}

// SummaryGroup is a compose project (or a lone container) and its apps.
type SummaryGroup struct {
	Label string   `json:"label"`
	Apps  []string `json:"apps"`
}

// Problem is a container or native service that is down or degraded.
type Problem struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Text   string `json:"text,omitempty"`
}

func Summarize(g *homelab.Graph) Summary {
	f := From(g)
	out := Summary{Machines: []MachineSummary{}, Router: f.Router != nil, Routes: len(f.Routes), Devices: f.Devices}
	if g == nil {
		return out
	}
	nodes := map[string]homelab.Node{}
	for _, n := range g.Nodes {
		nodes[n.ID] = n
	}
	// A service counts on the machine its node runs on, or the node its route or link points at.
	services := map[string]map[float64]bool{}
	count := func(on homelab.Node, svc float64) {
		key := on.ID
		if on.Kind != "machine" {
			if on.MachineID == nil {
				return
			}
			key = fmt.Sprintf("machine:%d", *on.MachineID)
		}
		if services[key] == nil {
			services[key] = map[float64]bool{}
		}
		services[key][svc] = true
	}
	for _, n := range g.Nodes {
		if id := propN(n, "serviceId"); id != 0 {
			count(n, id)
		}
	}
	for _, e := range g.Edges {
		if id := propN(nodes[e.From], "serviceId"); e.Kind == "routes_to" && id != 0 {
			if to, ok := nodes[e.To]; ok {
				count(to, id)
			}
		}
	}
	b, children := builder{lang: "en"}, withDiagram(f)
	for _, m := range f.Machines {
		n := nodes[m.Node]
		s := MachineSummary{Name: m.Name, IP: m.IP, OS: m.OS, Status: n.Status, Containers: len(m.Containers), Units: len(m.Units),
			Services: len(services[m.Node]), Groups: []SummaryGroup{}, Native: []string{}, Problems: []Problem{}}
		if n.MachineID != nil {
			s.ID = *n.MachineID
		}
		if children[m.Slug] {
			s.Diagram = MachineDiagram(m.Slug)
		}
		// The native services group is the last one groups adds; it is listed apart, untranslated here.
		for _, gr := range b.groups(f, Machine{Slug: m.Slug, Name: m.Name, Containers: m.Containers}) {
			apps := gr.apps
			if gr.proxy {
				apps = append([]string{f.Proxy.Name}, apps...)
			}
			s.Groups = append(s.Groups, SummaryGroup{Label: gr.label, Apps: apps})
		}
		for _, u := range m.Units {
			s.Native = append(s.Native, u.Name)
		}
		for _, w := range g.Nodes {
			if w.Layer != "workload" || w.MachineID == nil || fmt.Sprintf("machine:%d", *w.MachineID) != m.Node {
				continue
			}
			if w.Status == "down" || w.Status == "degraded" {
				s.Problems = append(s.Problems, Problem{Name: clean(w.Label), Status: w.Status, Text: clean(deref(w.StatusText), 200)})
			}
		}
		out.Machines = append(out.Machines, s)
	}
	return out
}

func propN(n homelab.Node, k string) float64 {
	switch v := n.Props[k].(type) {
	case int64:
		return float64(v)
	case int:
		return float64(v)
	case float64:
		return v
	}
	return 0
}
