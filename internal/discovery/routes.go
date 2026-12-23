package discovery

import (
	"cmp"
	"context"
	"maps"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/catalog"
	"github.com/farravid/farranest/internal/proxy"
	"github.com/farravid/farranest/internal/store"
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

	old bool // its proxy has not been read for keepLogins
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
		if i := strings.IndexAny(label, ".:"); i > 0 && label[0] != '[' {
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
// proxies serve the same host, one read lately wins, then the first kind in
// proxy.Kinds.
//
// The routes of a proxy that cannot be read stay, because the pilot archives
// the card of a route that is gone. Only their logins expire.
func (r *Runner) Routes() []ProxyRoute {
	r.mu.Lock()
	defer r.mu.Unlock()
	kinds := make([]proxy.Kind, 0, len(r.routes))
	for k := range r.routes {
		kinds = append(kinds, k)
	}
	old := func(k proxy.Kind) bool { return !r.Demo && time.Since(r.readAt[k]) > keepLogins } // the demo reads no proxy
	sort.Slice(kinds, func(i, j int) bool {
		if a, b := old(kinds[i]), old(kinds[j]); a != b {
			return b
		}
		return slices.Index(proxy.Kinds, kinds[i]) < slices.Index(proxy.Kinds, kinds[j])
	})
	seen := map[string]bool{}
	var out []ProxyRoute
	for _, k := range kinds {
		for _, rt := range r.routes[k] {
			if !seen[rt.Host] {
				seen[rt.Host] = true
				rt.Kind, rt.old = k, old(k)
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
	if r.readAt == nil {
		r.readAt = map[proxy.Kind]time.Time{}
	}
	r.routes[kind], r.readAt[kind] = routes, time.Now()
}

func (r *Runner) dropRoutes(kind proxy.Kind) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.routes, kind)
	delete(r.readAt, kind)
}

// SetHub keeps the hub's own container (the scan, and the demo).
func (r *Runner) SetHub(h HubContainer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hub = h
}

// HubContainer is the container this hub runs in, zero outside Docker or
// while Docker has never been read.
func (r *Runner) HubContainer() HubContainer {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hub
}

// HubRef is the SourceRef of the container this hub runs in, "" outside
// Docker or while Docker has never been read.
func (r *Runner) HubRef() string { return r.HubContainer().Ref }

// lastRead is what the scans knew, kept in kv: a hub that starts while the
// proxy or Docker does not answer still has it.
type lastRead struct {
	Routes map[proxy.Kind][]ProxyRoute `json:"routes"`
	ReadAt map[proxy.Kind]time.Time    `json:"readAt"`
	Hub    HubContainer                `json:"hub"`
}

const lastReadKey = "discovery.last"

// Restore loads what the last scan knew, before the first one.
func (r *Runner) Restore(ctx context.Context) error {
	var l lastRead
	if ok, err := (&store.Store{DB: r.DB}).GetJSON(ctx, lastReadKey, &l); !ok {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.routes, r.readAt, r.hub = l.Routes, l.ReadAt, l.Hub
	return nil
}

func (r *Runner) save(ctx context.Context) {
	r.mu.Lock()
	l := lastRead{Routes: make(map[proxy.Kind][]ProxyRoute, len(r.routes)), ReadAt: maps.Clone(r.readAt), Hub: r.hub}
	for k, v := range r.routes {
		l.Routes[k] = v
	}
	r.mu.Unlock()
	if err := (&store.Store{DB: r.DB}).PutJSON(ctx, lastReadKey, l); err != nil {
		r.Log.Warn("keeping the proxy routes", "err", err)
	}
}

// Who asks for a sign-in.
const (
	LoginProxy = "proxy" // before the link opens
	LoginApp   = "app"   // the app itself, with a sign-in service (OIDC)
)

// Login is the sign-in someone who opens a link is asked for.
type Login struct {
	// Provider is the sign-in service ("Authelia"), or "" when Farranest
	// cannot tell or the proxy uses an access list.
	Provider string `json:"provider"`
	By       string `json:"by"` // LoginProxy or LoginApp
}

// keepLogins is how long the logins of a proxy that cannot be read count.
// Longer, they would say what the proxy may no longer do.
const keepLogins = 24 * time.Hour

// Logins reads the proxies' routes once and answers, for each link, the
// login in front of it, or nil. A link to another port of the same name does
// not go through the proxy.
func (r *Runner) Logins() func(link string) *Login {
	byHost := map[string]*Login{}
	for _, rt := range r.Routes() {
		if host := LinkHost(cmp.Or(rt.Scheme, "https") + "://" + rt.Host); rt.Protected && !rt.old && host != "" {
			byHost[host] = &Login{Provider: rt.Login, By: LoginProxy}
		}
	}
	return func(link string) *Login {
		if len(byHost) == 0 {
			return nil
		}
		return byHost[LinkHost(link)]
	}
}

// LinkHost is the host of a link as a route writes it: in lower case, with
// the port only when it isn't the scheme's own. "" when it has none.
func LinkHost(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if host == "" || port == "" || port == "80" && u.Scheme == "http" || port == "443" && u.Scheme == "https" {
		return host
	}
	return host + ":" + port
}
