package discovery

import (
	"sort"
)

// ProxyRoute is one host the reverse proxy serves and where it sends it, as
// the proxy's own configuration says (homelab map, ARCHITECTURE.md «Fase 7»).
type ProxyRoute struct {
	Host      string `json:"host"`
	Upstream  string `json:"upstream"` // as written: "immich-server:2283", "http://bookstack:80", "" when it isn't a reverse_proxy
	Protected bool   `json:"protected"`
	Source    string `json:"source"` // caddyfile
}

// routeSource is a provider that also reports the routes it read.
type routeSource interface {
	Routes() []ProxyRoute
}

// Routes is the last list the Caddyfile provider read, one entry per host.
func (r *Runner) Routes() []ProxyRoute {
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := map[string]bool{}
	var out []ProxyRoute
	for _, rt := range r.routes["caddyfile"] {
		if !seen[rt.Host] {
			seen[rt.Host] = true
			out = append(out, rt)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out
}

// SetRoutes replaces one provider's routes (the scan, and the demo).
func (r *Runner) SetRoutes(kind string, routes []ProxyRoute) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.routes == nil {
		r.routes = map[string][]ProxyRoute{}
	}
	r.routes[kind] = routes
}

func (c *Caddyfile) Routes() []ProxyRoute { return c.last }
