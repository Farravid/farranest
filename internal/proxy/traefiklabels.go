package proxy

import (
	"context"
	"strconv"
	"strings"

	"github.com/farravid/farranest/internal/catalog"
	"github.com/farravid/farranest/internal/dockerapi"
)

// traefikLabels reads the routers declared with Traefik v3 Docker labels.
//
// Format, from Traefik's Docker provider reference:
//   - traefik.http.routers.<r>.{rule,service,middlewares,priority,tls...}
//   - traefik.http.services.<s>.loadbalancer.server.{port,scheme}
//   - traefik.http.middlewares.<m>.{forwardauth.address,basicauth...,digestauth...,chain.middlewares}
//   - traefik.enable=false hides a container
//   - case does not matter in keys: Authelia's guide writes forwardAuth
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
	guards := newTraefikGuards()
	for i, c := range cs {
		labels := make(map[string]string, len(c.Labels))
		for k, v := range c.Labels {
			labels[strings.ToLower(k)] = v
		}
		cs[i].Labels = labels
		for k, v := range labels {
			rest, ok := strings.CutPrefix(k, traefikMiddlePrefix)
			if !ok {
				continue
			}
			name, field, _ := strings.Cut(rest, ".")
			name += "@docker"
			switch kind, _, _ := strings.Cut(field, "."); kind {
			case "forwardauth":
				if field == "forwardauth.address" {
					guards.auth[name] = catalog.Login(v)
				}
			case "basicauth", "digestauth":
				guards.auth[name] = ""
			case "chain":
				if field == "chain.middlewares" {
					guards.chains[name] = strings.Split(v, ",")
				}
			case "redirectscheme", "redirectregex":
				guards.redirect[name] = true
			}
		}
	}
	var out []hostRoute
	for _, c := range cs {
		if strings.EqualFold(c.Labels["traefik.enable"], "false") {
			continue
		}
		out = append(out, traefikContainerRoutes(containerName(c), c.Labels, guards)...)
	}
	return pickRoutes(out), nil
}

func traefikContainerRoutes(name string, labels map[string]string, guards traefikGuards) []hostRoute {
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
	var out []hostRoute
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
		for key, v := range labels {
			if key == p+".tls" && !strings.EqualFold(v, "false") || strings.HasPrefix(key, p+".tls.") {
				rt.Scheme = "https"
			}
		}
		svc := strings.ToLower(strings.TrimSuffix(labels[p+".service"], "@docker"))
		if svc == "" && len(services) == 1 {
			for s := range services {
				svc = s
			}
		}
		if up, ok := services[svc]; ok {
			rt.Upstream = up
		}
		priority, _ := strconv.Atoi(labels[p+".priority"])
		var middlewares []string
		if v := labels[p+".middlewares"]; v != "" {
			middlewares = strings.Split(v, ",")
		}
		redirects := guards.apply(&rt, middlewares, "docker")
		out = append(out, traefikRoutes(rt, labels[k], priority, redirects)...)
	}
	return out
}
