package discovery

import (
	"context"
	"strings"

	"github.com/farravid/farranest/internal/catalog"
	"github.com/farravid/farranest/internal/proxy"
)

// Temporary shim over internal/proxy until the generic proxyProvider
// replaces it (E4 in the extension plan).

// UpstreamURL turns a reverse_proxy target into a URL Farranest can check directly.
func UpstreamURL(up string) string { return proxy.UpstreamURL(up) }

// Caddyfile reads a Caddyfile mounted read-only into the container.
type Caddyfile struct {
	Path string
	last []ProxyRoute
}

func (c *Caddyfile) Kind() string { return "caddyfile" }

func (c *Caddyfile) Discover(ctx context.Context) ([]Candidate, error) {
	src, err := proxy.New(proxy.Conf{Kind: proxy.Caddyfile, Endpoint: c.Path}, proxy.Deps{})
	if err != nil {
		return nil, err
	}
	routes, err := src.Routes(ctx)
	if err != nil {
		return nil, err
	}
	var out []Candidate
	c.last = nil
	for _, s := range routes {
		c.last = append(c.last, ProxyRoute{Host: s.Host, Upstream: s.Upstream, Protected: s.Protected, Source: "caddyfile"})
		label := s.Host
		if i := strings.IndexAny(label, ".:"); i > 0 {
			label = label[:i]
		}
		icon, group := proxyIcon(label, s.Host)
		out = append(out, Candidate{
			Name: catalog.Name(titleCase(label)), URL: s.Scheme + "://" + s.Host, Icon: icon, Group: group,
			Source: "caddyfile", SourceRef: s.Host, CheckURL: proxy.UpstreamURL(s.Upstream), Protected: s.Protected,
		})
	}
	return out, nil
}
