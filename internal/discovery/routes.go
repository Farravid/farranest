package discovery

import (
	"context"
	"slices"
	"sort"
	"strings"

	"github.com/farravid/farranest/internal/catalog"
	"github.com/farravid/farranest/internal/proxy"
)

// ProxySource is the source of every service and candidate a reverse proxy
// gives, whatever the proxy: switching from one proxy to another keeps the
// host as the same source_ref, so no card is orphaned.
const ProxySource = "proxy"

// ProxyRoute is one route and the kind of proxy it came from, so the UI can
// say which.
type ProxyRoute struct {
	proxy.Route
	Kind proxy.Kind `json:"kind"`
}

// UpstreamURL turns a proxy upstream into a URL Farranest can check directly.
func UpstreamURL(up string) string { return proxy.UpstreamURL(up) }

// defaultEndpoint is where the image expects a proxy's configuration when
// no one set it.
var defaultEndpoint = map[proxy.Kind]string{proxy.Caddyfile: "/host/caddy/Caddyfile"}

// proxyProvider turns the routes of one reverse proxy into candidates.
type proxyProvider struct {
	kind proxy.Kind
	src  proxy.Source
	err  error // the adapter could not be built
	last []ProxyRoute
}

func (p *proxyProvider) Kind() string { return string(p.kind) }

func (p *proxyProvider) Discover(ctx context.Context) ([]Candidate, error) {
	if p.err != nil {
		return nil, p.err
	}
	routes, err := p.src.Routes(ctx)
	if err != nil {
		return nil, err
	}
	p.last = nil
	var out []Candidate
	for _, s := range routes {
		p.last = append(p.last, ProxyRoute{Route: s, Kind: p.kind})
		label := s.Host
		if i := strings.IndexAny(label, ".:"); i > 0 {
			label = label[:i]
		}
		icon, group := proxyIcon(label, s.Host)
		out = append(out, Candidate{
			Name: catalog.Name(titleCase(label)), URL: s.Scheme + "://" + s.Host, Icon: icon, Group: group,
			Source: ProxySource, SourceRef: s.Host, CheckURL: proxy.UpstreamURL(s.Upstream), Protected: s.Protected,
		})
	}
	return out, nil
}

func (p *proxyProvider) Routes() []ProxyRoute { return p.last }

// routeSource is a provider that also reports the routes it read.
type routeSource interface {
	Routes() []ProxyRoute
}

// Routes joins the last routes of every proxy, one entry per host. When two
// proxies serve the same host, the first kind in proxy.Kinds wins.
func (r *Runner) Routes() []ProxyRoute {
	r.mu.Lock()
	defer r.mu.Unlock()
	kinds := make([]proxy.Kind, 0, len(r.routes))
	for k := range r.routes {
		kinds = append(kinds, k)
	}
	sort.Slice(kinds, func(i, j int) bool {
		return slices.Index(proxy.Kinds, kinds[i]) < slices.Index(proxy.Kinds, kinds[j])
	})
	seen := map[string]bool{}
	var out []ProxyRoute
	for _, k := range kinds {
		for _, rt := range r.routes[k] {
			if !seen[rt.Host] {
				seen[rt.Host] = true
				rt.Kind = k
				out = append(out, rt)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out
}

// SetRoutes replaces one proxy's routes (the scan, and the demo).
func (r *Runner) SetRoutes(kind proxy.Kind, routes []ProxyRoute) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.routes == nil {
		r.routes = map[proxy.Kind][]ProxyRoute{}
	}
	r.routes[kind] = routes
}
