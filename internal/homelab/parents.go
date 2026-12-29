package homelab

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/review"
)

// parentKinds are fact edges that mean «from stops working when to falls».
var parentKinds = map[string]bool{"depends_on": true, "references": true, "vpn": true, "network_of": true}

type parentsAction struct {
	Child    int64   `json:"child"`
	Parents  []int64 `json:"parents"`
	Previous []int64 `json:"previous"`
}

func monitorOf(n Node) int64 {
	switch v := n.Props["monitorId"].(type) {
	case int64:
		return v
	case float64:
		return int64(v)
	case int:
		return int64(v)
	}
	return 0
}

// parents turns fact dependencies between monitored nodes into Disponibilidad
// dependencies (one alert when the database falls), only for monitors that
// have none, and never from a deduction (docs/architecture/homelab-map.md).
func (s *Service) parents(ctx context.Context, g *Graph, f Facts) {
	if s.Doer == nil {
		return
	}
	nodes := map[string]Node{}
	for _, n := range g.Nodes {
		nodes[n.ID] = n
	}
	want := map[int64]map[int64]bool{}
	names := map[int64]string{}
	for _, e := range g.Edges {
		if e.Inferred || !parentKinds[e.Kind] {
			continue
		}
		child, parent := monitorOf(nodes[e.From]), monitorOf(nodes[e.To])
		if child == 0 || parent == 0 || child == parent {
			continue
		}
		if m, ok := f.Monitors[child]; !ok || len(m.ParentIDs) > 0 {
			continue
		}
		if _, ok := f.Monitors[parent]; !ok {
			continue
		}
		var seen int
		s.DB.QueryRowContext(ctx, `SELECT count(*) FROM homelab_parents WHERE child=? AND parent=?`, child, parent).Scan(&seen)
		if seen > 0 {
			continue
		}
		if want[child] == nil {
			want[child] = map[int64]bool{}
		}
		want[child][parent] = true
		names[child], names[parent] = nodes[e.From].Label, nodes[e.To].Label
	}
	var children []int64
	for c := range want {
		children = append(children, c)
	}
	sort.Slice(children, func(i, j int) bool { return children[i] < children[j] })
	for _, child := range children {
		if s.HandsOff.Touched(ctx, []string{fmt.Sprintf("monitor:%d", child)}) != nil {
			continue
		}
		var ps []int64
		for p := range want[child] {
			ps = append(ps, p)
		}
		sort.Slice(ps, func(i, j int) bool { return ps[i] < ps[j] })
		// One at a time: a loop through one parent (two containers naming each
		// other) makes the API reject the whole list.
		var added []int64
		var pn []string
		for _, p := range ps {
			next := append(slices.Clone(added), p)
			st, body, err := s.Doer.Do(ctx, caller.System("admin"), "PATCH", fmt.Sprintf("/api/v1/monitors/%d", child), map[string]any{"parentIds": next}, nil)
			var e struct {
				Error string `json:"error"`
			}
			json.Unmarshal(body, &e)
			state := "added"
			switch {
			case err == nil && st < 300:
				added, pn = next, append(pn, names[p])
			case err == nil && e.Error == "dependency_cycle":
				state = "cycle" // remembered, so it is not asked again
			default:
				s.log().Warn("homelab map: could not add the dependency to Uptime", "monitor", child, "parent", p, "status", st, "err", err)
				continue
			}
			s.DB.ExecContext(ctx, `INSERT OR REPLACE INTO homelab_parents(child,parent,state,at) VALUES(?,?,?,?)`, child, p, state, s.now().UnixMilli())
		}
		if len(added) == 0 {
			continue
		}
		if s.Review != nil {
			s.Review.Added(ctx, "monitor", child, fmt.Sprintf("%s depends on %s", names[child], strings.Join(pn, ", ")),
				fmt.Sprintf("According to its Docker configuration, %s needs: %s. If one of those goes down, Farranest sends a single notice instead of one per service.", names[child], strings.Join(pn, ", ")),
				review.NewAction("homelab.parents", parentsAction{Child: child, Parents: added, Previous: []int64{}}))
		}
	}
}

// UndoParents restores a monitor's dependencies and remembers not to add them again.
func (s *Service) UndoParents(ctx context.Context, data json.RawMessage) error {
	var a parentsAction
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	prev := a.Previous
	if prev == nil {
		prev = []int64{}
	}
	st, _, err := s.Doer.Do(ctx, caller.System("admin"), "PATCH", fmt.Sprintf("/api/v1/monitors/%d", a.Child), map[string]any{"parentIds": prev}, nil)
	if err != nil {
		return err
	}
	if st >= 300 && st != 404 {
		return fmt.Errorf("could not restore the dependencies of monitor %d (HTTP %d)", a.Child, st)
	}
	for _, p := range a.Parents {
		s.DB.ExecContext(ctx, `INSERT OR REPLACE INTO homelab_parents(child,parent,state,at) VALUES(?,?,?,?)`, a.Child, p, "undone", s.now().UnixMilli())
	}
	return nil
}
