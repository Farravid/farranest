package proxy

import (
	"context"
	"regexp"
	"strings"

	"github.com/farravid/farranest/internal/dockerapi"
)

// caddyLabels reads the sites declared with caddy-docker-proxy labels.
//
// Format, from the project's README (container labels, default prefix `caddy`):
//   - `caddy` or `caddy_N` holds the site addresses; `caddy_N.<directive>` the
//     directives of that site; the `_N` suffix keeps several sites in one container;
//   - `{{upstreams [http|https] [port]}}` stands for the container's own address;
//   - an empty `caddy` is global options and `(name)` is a snippet: neither is a site.
//
// https://github.com/lucaslorentz/caddy-docker-proxy#labels-to-caddyfile-conversion
// The rest of the key nests directives, `caddy.handle.forward_auth`. Snippets
// are looked up in the labels of every container; one that lives in a base
// Caddyfile cannot be seen here and counts as not protecting.
type caddyLabels struct {
	containers func(context.Context) ([]dockerapi.Container, error)
}

var (
	caddySiteKey  = regexp.MustCompile(`^caddy(_\d+)?$`)
	caddyUpstream = regexp.MustCompile(`\{\{\s*upstreams(?:\s+(https?))?(?:\s+(\w+))?\s*\}\}`)
	caddyOrder    = regexp.MustCompile(`^\d+_|_\d+$`)
)

// caddySiteGroup returns the `_N` suffix of a site label key.
func caddySiteGroup(key string) (string, bool) {
	m := caddySiteKey.FindStringSubmatch(key)
	if m == nil {
		return "", false
	}
	return m[1], true
}

func (c caddyLabels) Routes(ctx context.Context) ([]Route, error) {
	cs, err := labelContainers(ctx, c.containers)
	if err != nil {
		return nil, err
	}
	type site struct {
		addrs, container string
		body             []*cfNode
	}
	var sites []site
	snippets := cfSnippets{}
	for _, ct := range cs {
		name := containerName(ct)
		for _, key := range sortedKeys(ct.Labels) {
			group, ok := caddySiteGroup(key)
			if !ok {
				continue
			}
			body := caddyLabelTree(name, "caddy"+group+".", ct.Labels)
			if snippet, ok := snippetName(strings.Fields(ct.Labels[key])); ok {
				snippets[snippet] = append(snippets[snippet], body...)
				continue
			}
			sites = append(sites, site{ct.Labels[key], name, body})
		}
	}
	var out []hostRoute
	for _, s := range sites {
		out = append(out, caddySites(caddyAddresses(s.addrs), snippets.expand(s.body, nil, 0), s.container)...)
	}
	return pickRoutes(out), nil
}

// caddyLabelTree nests the labels under prefix the way the Caddyfile they
// stand for does.
func caddyLabelTree(container, prefix string, labels map[string]string) []*cfNode {
	root := &cfNode{}
	nodes := map[string]*cfNode{"": root}
	var node func(path string) *cfNode
	node = func(path string) *cfNode {
		if n := nodes[path]; n != nil {
			return n
		}
		parent, name := "", path
		if i := strings.LastIndexByte(path, '.'); i >= 0 {
			parent, name = path[:i], path[i+1:]
		}
		n := &cfNode{}
		n.tokens = []string{caddyOrder.ReplaceAllString(name, "")}
		nodes[path] = n
		p := node(parent)
		p.children = append(p.children, n)
		return n
	}
	for _, k := range sortedKeys(labels) {
		if path, ok := strings.CutPrefix(k, prefix); ok && path != "" {
			n := node(path)
			n.tokens = append(n.tokens, strings.Fields(caddyUpstreams(container, labels[k]))...)
		}
	}
	return root.children
}

// caddyUpstreams writes the container's address where value asks for it.
func caddyUpstreams(container, value string) string {
	return caddyUpstream.ReplaceAllStringFunc(value, func(tpl string) string {
		m := caddyUpstream.FindStringSubmatch(tpl)
		up := container
		if m[2] != "" && m[2][0] >= '0' && m[2][0] <= '9' {
			up += ":" + m[2]
		}
		if m[1] == "https" {
			up = "https://" + up
		}
		return up
	})
}
