package proxy

import (
	"cmp"
	"context"
	"strings"

	"github.com/farravid/farranest/internal/catalog"
	"github.com/farravid/farranest/internal/dockerapi"
)

// traefikLabels reads the routers declared with Traefik v3 Docker labels.
//
// Format, from Traefik's Docker provider reference:
//   - traefik.http.routers.<r>.{rule,service,middlewares,tls...}
//   - traefik.http.services.<s>.loadbalancer.server.{port,scheme}
//   - traefik.http.middlewares.<m>.forwardauth.address
//   - traefik.enable=false hides a container
//
// A router without `service` uses the container's only service when it
// declares one. A middleware referenced as `name@docker` or `name` is resolved
// among the labels of every container; one from another provider (`@file`)
// cannot be seen here and counts as not protecting.
//
// https://doc.traefik.io/traefik/reference/routing-configuration/other-providers/docker/
// https://doc.traefik.io/traefik/reference/routing-configuration/http/middlewares/forwardauth/
type traefikLabels struct {
	containers func(context.Context) ([]dockerapi.Container, error)
}

const (
	traefikRouterPrefix  = "traefik.http.routers."
	traefikServicePrefix = "traefik.http.services."
	traefikMiddlePrefix  = "traefik.http.middlewares."
)

func (t traefikLabels) Routes(ctx context.Context) ([]Route, error) {
	cs, err := labelContainers(ctx, t.containers)
	if err != nil {
		return nil, err
	}
	auth := map[string]string{} // forwardauth middleware -> who it asks
	for _, c := range cs {
		for k, v := range c.Labels {
			if rest, ok := strings.CutPrefix(k, traefikMiddlePrefix); ok {
				if name, ok := strings.CutSuffix(rest, ".forwardauth.address"); ok {
					auth[name] = catalog.Login(v)
				}
			}
		}
	}
	var out []Route
	for _, c := range cs {
		if c.Labels["traefik.enable"] == "false" {
			continue
		}
		out = append(out, traefikContainerRoutes(containerName(c), c.Labels, auth)...)
	}
	return out, nil
}

func traefikContainerRoutes(name string, labels map[string]string, auth map[string]string) []Route {
	services := map[string]string{} // service -> upstream
	for _, k := range sortedKeys(labels) {
		rest, ok := strings.CutPrefix(k, traefikServicePrefix)
		if !ok {
			continue
		}
		svc, ok := strings.CutSuffix(rest, ".loadbalancer.server.port")
		if !ok {
			continue
		}
		scheme := "http"
		if s := labels[traefikServicePrefix+svc+".loadbalancer.server.scheme"]; s != "" {
			scheme = s
		}
		services[svc] = scheme + "://" + name + ":" + labels[k]
	}
	var out []Route
	for _, k := range sortedKeys(labels) {
		rest, ok := strings.CutPrefix(k, traefikRouterPrefix)
		if !ok {
			continue
		}
		router, ok := strings.CutSuffix(rest, ".rule")
		if !ok {
			continue
		}
		rt := Route{Scheme: "http", Upstream: "http://" + name, Container: name}
		p := traefikRouterPrefix + router
		for key := range labels {
			if key == p+".tls" || strings.HasPrefix(key, p+".tls.") {
				rt.Scheme = "https"
			}
		}
		svc := labels[p+".service"]
		if svc == "" && len(services) == 1 {
			for s := range services {
				svc = s
			}
		}
		if up, ok := services[svc]; ok {
			rt.Upstream = up
		}
		for _, m := range strings.Split(labels[p+".middlewares"], ",") {
			m = strings.TrimSuffix(strings.TrimSpace(m), "@docker")
			if login, ok := auth[m]; ok {
				rt.Protected = true
				rt.Login = cmp.Or(rt.Login, login)
			}
		}
		for _, host := range traefikHosts(labels[k]) {
			rt.Host = host
			out = append(out, rt)
		}
	}
	return out
}
