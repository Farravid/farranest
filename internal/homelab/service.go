package homelab

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/review"
)

// Service keeps the map current and answers the API.
type Service struct {
	DB *sql.DB
	// Facts gathers what Build reads.
	Facts     func(ctx context.Context) (Facts, error)
	Publish   func(typ string, data any)
	Subscribe func() (<-chan events.Event, func())
	Doer      caller.Doer
	Review    *review.Store
	// HandsOff: the monitors marked there keep the dependencies they have.
	HandsOff *handsoff.Marks
	Audit    func(ctx context.Context, actor, action, target, summary string)
	Log      *slog.Logger
	Now      func() time.Time

	mu      sync.Mutex
	facts   *Graph // last facts-only build
	graph   *Graph // facts at the current version
	version int64
	dirty   chan struct{}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// triggers are the live events that may change the map. Not «monitor»: it
// fires on every check (several a second), and each rebuild reads every
// monitor's uptime; status changes come as «incident», the rest with the tick.
var triggers = map[string]bool{"machine": true, "container": true, "unit": true, "device": true, "scanner": true,
	"discovered": true, "services": true, "incident": true, "settings": true}

// Start loads the last map and keeps it current.
func (s *Service) Start(ctx context.Context) {
	s.dirty = make(chan struct{}, 1)
	s.load(ctx)
	s.Rebuild(ctx)
	go s.loop(ctx)
}

func (s *Service) load(ctx context.Context) {
	var raw string
	var built int64
	if err := s.DB.QueryRowContext(ctx, `SELECT version, graph, built_at FROM homelab_state WHERE id=1`).Scan(&s.version, &raw, &built); err == nil {
		var g Graph
		if json.Unmarshal([]byte(raw), &g) == nil {
			s.facts = &g
		}
	}
}

func (s *Service) loop(ctx context.Context) {
	var evs <-chan events.Event
	if s.Subscribe != nil {
		c, cancel := s.Subscribe()
		defer cancel()
		evs = c
	}
	tick := time.NewTicker(60 * time.Second)
	defer tick.Stop()
	pending := false
	debounce := time.NewTimer(time.Hour)
	debounce.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-evs:
			if triggers[ev.Type] && !pending {
				pending = true
				debounce.Reset(2 * time.Second)
			}
		case <-s.dirty:
			if !pending {
				pending = true
				debounce.Reset(100 * time.Millisecond)
			}
		case <-debounce.C:
			pending = false
			s.Rebuild(ctx)
		case <-tick.C:
			s.Rebuild(ctx)
		}
	}
}

// Kick asks for a rebuild soon.
func (s *Service) Kick() {
	if s.dirty == nil {
		return
	}
	select {
	case s.dirty <- struct{}{}:
	default:
	}
}

// Rebuild gathers the facts, rebuilds the map and records what changed.
func (s *Service) Rebuild(ctx context.Context) {
	f, err := s.Facts(ctx)
	if err != nil {
		s.log().Warn("homelab map: could not gather the facts", "err", err)
		return
	}
	if f.Now.IsZero() {
		f.Now = s.now()
	}
	g := Build(f)
	s.mu.Lock()
	prev := s.facts
	changes := diffGraphs(prev, g, f.Now)
	if prev != nil {
		keepChangedAt(prev, g, changes)
	}
	s.facts = g
	changed := prev == nil || len(changes) > 0
	if changed {
		s.version++
	}
	s.composeLocked()
	ver := s.version
	s.mu.Unlock()
	if changed {
		s.persist(ctx, g, ver, changes)
		s.publish()
	}
	s.parents(ctx, g, f)
}

// composeLocked stamps the current version on a copy of the facts graph.
func (s *Service) composeLocked() {
	if s.facts == nil {
		return
	}
	g := *s.facts
	g.Version = s.version
	s.graph = &g
}

func (s *Service) publish() {
	if s.Publish != nil {
		s.mu.Lock()
		v := s.version
		s.mu.Unlock()
		s.Publish("homelab", map[string]int64{"version": v})
	}
}

// Graph is the current map.
func (s *Service) Graph() *Graph {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.graph == nil {
		return &Graph{Zones: []Zone{}, Nodes: []Node{}, Edges: []Edge{}}
	}
	g := *s.graph
	return &g
}

// --- changes ---

var kindNames = map[string]string{"internet": "internet", "router": "router", "network": "network", "vpn": "VPN", "machine": "machine",
	"container": "container", "unit": "system service", "route": "proxy route", "device": "device", "service": "service"}

var statusNames = map[string]string{"up": "Working", "down": "Down", "degraded": "Having problems", "paused": "Paused", "off": "Powered off", "unknown": "No data"}

func diffGraphs(prev, next *Graph, at time.Time) []Change {
	if prev == nil {
		return nil
	}
	var out []Change
	pn := map[string]Node{}
	for _, n := range prev.Nodes {
		pn[n.ID] = n
	}
	nn := map[string]Node{}
	for _, n := range next.Nodes {
		nn[n.ID] = n
	}
	ref := func(id string) *string { return &id }
	for _, n := range next.Nodes {
		o, ok := pn[n.ID]
		switch {
		case !ok:
			out = append(out, Change{At: at, Kind: "node_added", NodeID: ref(n.ID), Label: n.Label,
				Summary: fmt.Sprintf("New %s: %s", kindNames[n.Kind], n.Label)})
		case o.Status != n.Status:
			out = append(out, Change{At: at, Kind: "status_changed", NodeID: ref(n.ID), Label: n.Label, From: ref(o.Status), To: ref(n.Status),
				Summary: fmt.Sprintf("Status of %s: %s → %s", n.Label, statusNames[o.Status], statusNames[n.Status])})
		case o.Label != n.Label:
			out = append(out, Change{At: at, Kind: "label_changed", NodeID: ref(n.ID), Label: n.Label, From: ref(o.Label), To: ref(n.Label),
				Summary: fmt.Sprintf("'%s' is now called '%s'", o.Label, n.Label)})
		}
	}
	for _, o := range prev.Nodes {
		if _, ok := nn[o.ID]; !ok {
			b, _ := json.Marshal(o)
			out = append(out, Change{At: at, Kind: "node_removed", NodeID: ref(o.ID), Label: o.Label,
				Summary: fmt.Sprintf("No longer there: %s %s", kindNames[o.Kind], o.Label), payload: b})
		}
	}
	pe := map[string]Edge{}
	for _, e := range prev.Edges {
		if !e.Inferred {
			pe[e.ID] = e
		}
	}
	ne := map[string]Edge{}
	for _, e := range next.Edges {
		if !e.Inferred {
			ne[e.ID] = e
		}
	}
	label := func(g map[string]Node, id string) string {
		if n, ok := g[id]; ok {
			return n.Label
		}
		return id
	}
	for _, e := range next.Edges {
		if _, ok := pe[e.ID]; !ok && !e.Inferred {
			out = append(out, Change{At: at, Kind: "edge_added", EdgeID: ref(e.ID), Label: e.Kind,
				Summary: fmt.Sprintf("New relation: %s → %s (%s)", label(nn, e.From), label(nn, e.To), e.Kind)})
		}
	}
	for _, e := range prev.Edges {
		if _, ok := ne[e.ID]; !ok && !e.Inferred {
			b, _ := json.Marshal(e)
			out = append(out, Change{At: at, Kind: "edge_removed", EdgeID: ref(e.ID), Label: e.Kind,
				Summary: fmt.Sprintf("Relation gone: %s → %s (%s)", label(pn, e.From), label(pn, e.To), e.Kind), payload: b})
		}
	}
	return out
}

func keepChangedAt(prev, next *Graph, changes []Change) {
	touched := map[string]bool{}
	for _, c := range changes {
		if c.NodeID != nil {
			touched[*c.NodeID] = true
		}
	}
	old := map[string]time.Time{}
	for _, n := range prev.Nodes {
		old[n.ID] = n.ChangedAt
	}
	for i := range next.Nodes {
		if t, ok := old[next.Nodes[i].ID]; ok && !touched[next.Nodes[i].ID] && !t.IsZero() {
			next.Nodes[i].ChangedAt = t
		}
	}
}

func (s *Service) persist(ctx context.Context, g *Graph, version int64, changes []Change) {
	b, _ := json.Marshal(g)
	s.DB.ExecContext(ctx, `INSERT INTO homelab_state(id,version,graph,built_at) VALUES(1,?,?,?)
		ON CONFLICT(id) DO UPDATE SET version=excluded.version, graph=excluded.graph, built_at=excluded.built_at`, version, string(b), g.BuiltAt.UnixMilli())
	nodes := map[string]Node{}
	edges := map[string]Edge{}
	for _, n := range g.Nodes {
		nodes[n.ID] = n
	}
	for _, e := range g.Edges {
		edges[e.ID] = e
	}
	for _, c := range changes {
		var payload []byte
		if c.NodeID != nil {
			if n, ok := nodes[*c.NodeID]; ok {
				payload, _ = json.Marshal(n)
			} else if c.payload != nil {
				payload = c.payload
			}
		}
		if c.EdgeID != nil {
			if e, ok := edges[*c.EdgeID]; ok {
				payload, _ = json.Marshal(e)
			} else if c.payload != nil {
				payload = c.payload
			}
		}
		s.DB.ExecContext(ctx, `INSERT INTO homelab_changes(at,kind,node_id,edge_id,label,from_v,to_v,summary,payload) VALUES(?,?,?,?,?,?,?,?,?)`,
			c.At.UnixMilli(), c.Kind, c.NodeID, c.EdgeID, c.Label, c.From, c.To, c.Summary, nullStr(payload))
	}
	s.DB.ExecContext(ctx, `DELETE FROM homelab_changes WHERE at < ?`, s.now().Add(-30*24*time.Hour).UnixMilli())
}

func nullStr(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return string(b)
}

const changeCols = `id,at,kind,node_id,edge_id,label,from_v,to_v,summary,payload`

func scanChange(row interface{ Scan(...any) error }) (Change, []byte, error) {
	var c Change
	var at int64
	var node, edge, from, to, payload sql.NullString
	if err := row.Scan(&c.ID, &at, &c.Kind, &node, &edge, &c.Label, &from, &to, &c.Summary, &payload); err != nil {
		return c, nil, err
	}
	c.At = time.UnixMilli(at)
	ns := func(v sql.NullString) *string {
		if !v.Valid {
			return nil
		}
		s := v.String
		return &s
	}
	c.NodeID, c.EdgeID, c.From, c.To = ns(node), ns(edge), ns(from), ns(to)
	return c, []byte(payload.String), nil
}

// Changes lists what changed since a moment, newest first.
func (s *Service) Changes(ctx context.Context, since time.Time, limit int, nodeID string) ([]Change, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	q := `SELECT ` + changeCols + ` FROM homelab_changes WHERE at >= ?`
	args := []any{since.UnixMilli()}
	if nodeID != "" {
		q += ` AND (node_id = ? OR edge_id LIKE ? OR edge_id LIKE ?)`
		args = append(args, nodeID, "%:"+nodeID+">%", "%>"+nodeID)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Change{}
	for rows.Next() {
		c, _, err := scanChange(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// --- node detail and impact ---

var usage = map[string]bool{"depends_on": true, "references": true, "uses": true, "vpn": true, "network_of": true, "routes_to": true}
var containment = map[string]bool{"hosts": true, "member": true, "runs": true, "uplink": true, "proxies": true}

// impact is everything that stops working if id falls: what is inside it and
// what uses it, following facts (and deductions a person confirmed).
func impact(g *Graph, id string) []string {
	deps := map[string][]string{}
	for _, e := range g.Edges {
		if e.Inferred {
			continue
		}
		switch {
		case containment[e.Kind] && e.From != "internet":
			deps[e.From] = append(deps[e.From], e.To)
		case usage[e.Kind]:
			deps[e.To] = append(deps[e.To], e.From)
		}
	}
	seen := map[string]bool{id: true}
	queue := []string{id}
	var out []string
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, d := range deps[cur] {
			if !seen[d] {
				seen[d] = true
				out = append(out, d)
				queue = append(queue, d)
			}
		}
	}
	sort.Strings(out)
	return out
}

func impactText(g *Graph, id string, ids []string) string {
	labels := map[string]Node{}
	for _, n := range g.Nodes {
		labels[n.ID] = n
	}
	var names []string
	for _, i := range ids {
		n := labels[i]
		if n.Kind == "network" || n.Kind == "vpn" {
			continue
		}
		names = append(names, n.Label)
	}
	self := labels[id].Label
	if len(names) == 0 {
		return "If " + self + " goes down, nothing else depends on it as far as Farranest knows."
	}
	sort.Strings(names)
	if len(names) > 8 {
		extra := len(names) - 8
		return fmt.Sprintf("If %s goes down, these stop working: %s and %d more.", self, strings.Join(names[:8], ", "), extra)
	}
	return fmt.Sprintf("If %s goes down, these stop working: %s.", self, strings.Join(names, ", "))
}

// Node is one node with its edges, neighbours, impact and recent changes.
func (s *Service) Node(ctx context.Context, id string) (NodeDetail, bool) {
	g := s.Graph()
	var d NodeDetail
	found := false
	nodes := map[string]Node{}
	for _, n := range g.Nodes {
		nodes[n.ID] = n
		if n.ID == id {
			d.Node, found = n, true
		}
	}
	if !found {
		return d, false
	}
	d.Edges, d.Neighbors = []Edge{}, []Node{}
	seen := map[string]bool{}
	for _, e := range g.Edges {
		if e.From != id && e.To != id {
			continue
		}
		d.Edges = append(d.Edges, e)
		other := e.To
		if other == id {
			other = e.From
		}
		if !seen[other] {
			seen[other] = true
			d.Neighbors = append(d.Neighbors, nodes[other])
		}
	}
	ids := impact(g, id)
	if ids == nil {
		ids = []string{}
	}
	d.Impact = Impact{NodeIDs: ids, Text: impactText(g, id, ids)}
	d.Changes, _ = s.Changes(ctx, s.now().Add(-30*24*time.Hour), 50, id)
	return d, true
}
