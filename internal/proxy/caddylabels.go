package proxy

import (
	"context"
	"regexp"
	"strings"

	"github.com/farravid/farranest/internal/catalog"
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
// Only a `forward_auth` directive on the site marks it protected: an `import`
// of a snippet declared in another container cannot be resolved here.
type caddyLabels struct {
	containers func(context.Context) ([]dockerapi.Container, error)
}

var (
	caddySiteKey  = regexp.MustCompile(`^caddy(_\d+)?$`)
	caddyUpstream = regexp.MustCompile(`^\{\{\s*upstreams(?:\s+(https?))?(?:\s+(\w+))?\s*\}\}$`)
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
	var out []Route
	for _, ct := range cs {
		name := containerName(ct)
		for _, key := range sortedKeys(ct.Labels) {
			group, ok := caddySiteGroup(key)
			if !ok {
				continue
			}
			prefix := "caddy" + group + "."
			var upstream, auth string
			var protected bool
			for _, k := range sortedKeys(ct.Labels) {
				rest, ok := strings.CutPrefix(k, prefix)
				if !ok {
					continue
				}
				first, _, _ := strings.Cut(rest, ".")
				switch caddyOrder.ReplaceAllString(first, "") {
				case "forward_auth":
					protected = true
					if _, sub, _ := strings.Cut(rest, "."); sub == "" || sub == "uri" || sub == "to" {
						auth += " " + ct.Labels[k]
					}
				case "reverse_proxy":
					if upstream == "" {
						upstream = caddyUpstreamOf(name, ct.Labels[k])
					}
				}
			}
			for _, addr := range strings.FieldsFunc(ct.Labels[key], func(r rune) bool { return r == ',' || r == ' ' }) {
				if strings.HasPrefix(addr, "(") {
					continue
				}
				host, scheme := splitCaddyAddress(addr)
				out = append(out, Route{Host: host, Scheme: scheme, Upstream: upstream, Protected: protected, Login: catalog.Login(auth), Container: name})
			}
		}
	}
	return out, nil
}

// caddyUpstreamOf writes a reverse_proxy label value the way a Caddyfile would.
func caddyUpstreamOf(container, value string) string {
	value = strings.TrimSpace(value)
	m := caddyUpstream.FindStringSubmatch(value)
	if m == nil {
		return firstUpstream(append([]string{""}, strings.Fields(value)...))
	}
	up := container
	if m[2] != "" && m[2][0] >= '0' && m[2][0] <= '9' {
		up += ":" + m[2]
	}
	if m[1] == "https" {
		up = "https://" + up
	}
	return up
}
