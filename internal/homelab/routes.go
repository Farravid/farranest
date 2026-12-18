package homelab

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/caller"
)

// Route is one API operation; cmd/farranest mounts them through the API registry.
type Route struct {
	Method, Path, Summary, OperationID string
	Request, Response                  string
	Scope                              string
	Handler                            func(w http.ResponseWriter, r *http.Request, c caller.Caller)
}

func (s *Service) Routes() []Route {
	return []Route{
		{Method: "GET", Path: "/api/v1/homelab", Scope: "read", OperationID: "homelabGraph", Response: "HomelabGraph",
			Summary: "Los hechos del homelab: nodos, aristas y zonas; filtros layer, zone y q", Handler: s.hGraph},
		{Method: "GET", Path: "/api/v1/homelab/nodes/{id}", Scope: "read", OperationID: "homelabNode", Response: "HomelabNodeDetail",
			Summary: "Un nodo del mapa con sus relaciones, el radio de impacto y sus cambios", Handler: s.hNode},
		{Method: "GET", Path: "/api/v1/homelab/changes", Scope: "read", OperationID: "homelabChanges", Response: "[]HomelabChange",
			Summary: "Qué ha cambiado en el homelab (since: 24h, 7d o fecha RFC 3339)", Handler: s.hChanges},
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": code, "message": msg})
}

// Filter keeps the nodes of a layer, a zone or matching a text, with the
// edges between them (the MCP tool uses it to keep answers small).
func Filter(g *Graph, layer, zone, q string) *Graph {
	if layer == "" && zone == "" && q == "" {
		return g
	}
	q = strings.ToLower(q)
	out := *g
	keep := map[string]bool{}
	out.Nodes = []Node{}
	for _, n := range g.Nodes {
		if layer != "" && n.Layer != layer {
			continue
		}
		if zone != "" && (n.Zone == nil || *n.Zone != zone) && !inZone(g, zone, n.ID) {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(n.ID+" "+n.Label+" "+deref(n.Sublabel)), q) {
			continue
		}
		keep[n.ID] = true
		out.Nodes = append(out.Nodes, n)
	}
	out.Edges = []Edge{}
	for _, e := range g.Edges {
		if keep[e.From] && keep[e.To] {
			out.Edges = append(out.Edges, e)
		}
	}
	return &out
}

func inZone(g *Graph, zone, id string) bool {
	for _, z := range g.Zones {
		if z.ID == zone {
			for _, n := range z.NodeIDs {
				if n == id {
					return true
				}
			}
		}
	}
	return false
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (s *Service) hGraph(w http.ResponseWriter, r *http.Request, _ caller.Caller) {
	q := r.URL.Query()
	writeJSON(w, 200, Filter(s.Graph(), q.Get("layer"), q.Get("zone"), q.Get("q")))
}

func (s *Service) hNode(w http.ResponseWriter, r *http.Request, _ caller.Caller) {
	d, ok := s.Node(r.Context(), r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "not_found", "Ese nodo no está en el mapa")
		return
	}
	writeJSON(w, 200, d)
}

// ParseSince reads «24h», «7d», «30m» or an RFC 3339 time.
func ParseSince(v string, now time.Time) (time.Time, bool) {
	if v == "" {
		return now.Add(-24 * time.Hour), true
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, true
	}
	if strings.HasSuffix(v, "d") {
		if n, err := strconv.Atoi(strings.TrimSuffix(v, "d")); err == nil && n > 0 && n <= 30 {
			return now.Add(-time.Duration(n) * 24 * time.Hour), true
		}
		return time.Time{}, false
	}
	if d, err := time.ParseDuration(v); err == nil && d > 0 {
		return now.Add(-d), true
	}
	return time.Time{}, false
}

func (s *Service) hChanges(w http.ResponseWriter, r *http.Request, _ caller.Caller) {
	since, ok := ParseSince(r.URL.Query().Get("since"), s.now())
	if !ok {
		writeErr(w, 400, "bad_since", "since debe ser 24h, 7d o una fecha RFC 3339")
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	out, err := s.Changes(r.Context(), since, limit, "")
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, out)
}
