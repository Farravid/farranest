package proxy

import (
	"context"
	"sort"
	"strings"

	"github.com/farravid/farranest/internal/dockerapi"
)

// labelContainers lists the running containers, the ones both caddy-docker-proxy
// and Traefik read labels from by default.
func labelContainers(ctx context.Context, list func(context.Context) ([]dockerapi.Container, error)) ([]dockerapi.Container, error) {
	cs, err := list(ctx)
	if err != nil {
		return nil, err
	}
	var out []dockerapi.Container
	for _, c := range cs {
		if c.State == "" || c.State == "running" {
			out = append(out, c)
		}
	}
	return out, nil
}

func containerName(c dockerapi.Container) string {
	if len(c.Names) == 0 {
		return ""
	}
	return strings.TrimPrefix(c.Names[0], "/")
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// HasLabels reports whether any container carries labels the adapter of kind
// reads, so discovery can switch that adapter on by itself.
func HasLabels(kind Kind, cs []dockerapi.Container) bool {
	for _, c := range cs {
		if c.State != "" && c.State != "running" {
			continue
		}
		for k := range c.Labels {
			switch kind {
			case CaddyLabels:
				if _, ok := caddySiteGroup(k); ok || strings.HasPrefix(k, "caddy.") || strings.HasPrefix(k, "caddy_") {
					return true
				}
			case TraefikLabels:
				if strings.HasPrefix(k, "traefik.http.routers.") {
					return true
				}
			}
		}
	}
	return false
}
