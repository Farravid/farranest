package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/farravid/farranest/internal/catalog"
)

// traefikAPI reads Traefik v3's runtime configuration from its API.
//
// Schema, from Traefik's source (v3.1):
//   - routers:     https://github.com/traefik/traefik/blob/v3.1/pkg/api/handler_http.go
//     and pkg/config/dynamic/http_config.go: name, provider, status, rule,
//     service, middlewares, priority, tls
//   - services:    loadBalancer.servers[].url, name
//   - middlewares: name, type (lower-cased: "forwardauth"), forwardAuth.address,
//     chain.middlewares
//
// Lists are paginated (per_page, page); the X-Next-Page response header is 1
// on the last page (pkg/api/criterion.go, func pagination).
// API overview: https://doc.traefik.io/traefik/operations/api/
type traefikAPI struct {
	base string
	http *http.Client
}

type traefikRouter struct {
	Name        string          `json:"name"`
	Rule        string          `json:"rule"`
	Service     string          `json:"service"`
	Middlewares []string        `json:"middlewares"`
	Status      string          `json:"status"`
	Priority    int             `json:"priority"`
	TLS         json.RawMessage `json:"tls"`
}

type traefikService struct {
	Name         string `json:"name"`
	LoadBalancer struct {
		Servers []struct {
			URL string `json:"url"`
		} `json:"servers"`
	} `json:"loadBalancer"`
}

type traefikMiddleware struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	ForwardAuth struct {
		Address string `json:"address"`
	} `json:"forwardAuth"`
	Chain struct {
		Middlewares []string `json:"middlewares"`
	} `json:"chain"`
}

const traefikPerPage = 100

var traefikHostRule = regexp.MustCompile("Host\\(([^)]*)\\)")
var traefikQuoted = regexp.MustCompile("[`\"]([^`\"]+)[`\"]")

func (t traefikAPI) Routes(ctx context.Context) ([]Route, error) {
	var routers []traefikRouter
	var services []traefikService
	var middlewares []traefikMiddleware
	for path, dst := range map[string]any{
		"/api/http/routers":     &routers,
		"/api/http/services":    &services,
		"/api/http/middlewares": &middlewares,
	} {
		if err := t.list(ctx, path, dst); err != nil {
			return nil, err
		}
	}
	upstream := map[string]string{}
	for _, s := range services {
		if len(s.LoadBalancer.Servers) > 0 {
			upstream[s.Name] = s.LoadBalancer.Servers[0].URL
		}
	}
	guards := newTraefikGuards()
	for _, m := range middlewares {
		name := strings.ToLower(m.Name)
		switch strings.ToLower(m.Type) {
		case "forwardauth":
			guards.auth[name] = catalog.Login(m.ForwardAuth.Address)
		case "basicauth", "digestauth":
			guards.auth[name] = ""
		case "chain":
			guards.chains[name] = m.Chain.Middlewares
		case "redirectscheme", "redirectregex":
			guards.redirect[name] = true
		}
	}

	var out []hostRoute
	for _, r := range routers {
		if r.Status == "disabled" {
			continue
		}
		// The router names its service as configured: "app" for one of its
		// own provider, "app@file" for another's. The service list is qualified.
		svc := r.Service
		if svc != "" && !strings.Contains(svc, "@") {
			svc += "@" + providerOf(r.Name)
		}
		rt := Route{Scheme: "http", Upstream: upstream[svc]}
		if len(r.TLS) > 0 && string(r.TLS) != "null" {
			rt.Scheme = "https"
		}
		redirects := guards.apply(&rt, r.Middlewares, providerOf(r.Name))
		if name, ok := strings.CutSuffix(svc, "@docker"); ok && rt.Upstream != "" {
			rt.Container = name
		}
		out = append(out, traefikRoutes(rt, r.Rule, r.Priority, redirects)...)
	}
	return pickRoutes(out), nil
}

func providerOf(qualified string) string {
	_, p, _ := strings.Cut(qualified, "@")
	return p
}

// traefikHosts returns the hosts of every Host(`a`, `b`) in a router rule.
func traefikHosts(rule string) []string {
	var hosts []string
	for _, m := range traefikHostRule.FindAllStringSubmatch(rule, -1) {
		for _, q := range traefikQuoted.FindAllStringSubmatch(m[1], -1) {
			if !strings.Contains(q[1], "*") {
				hosts = append(hosts, q[1])
			}
		}
	}
	return hosts
}

// list appends every page of path to dst, a pointer to a slice.
func (t traefikAPI) list(ctx context.Context, path string, dst any) error {
	var all []json.RawMessage
	for page := 1; page <= 100; page++ {
		q := url.Values{"page": {strconv.Itoa(page)}, "per_page": {strconv.Itoa(traefikPerPage)}}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.base+path+"?"+q.Encode(), nil)
		if err != nil {
			return err
		}
		resp, err := t.http.Do(req)
		if err != nil {
			return fmt.Errorf("traefik %s: %w", path, err)
		}
		var items []json.RawMessage
		err = json.NewDecoder(resp.Body).Decode(&items)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("traefik %s: %s", path, resp.Status)
		}
		if err != nil {
			return fmt.Errorf("traefik %s: %w", path, err)
		}
		all = append(all, items...)
		if resp.Header.Get("X-Next-Page") == "1" || resp.Header.Get("X-Next-Page") == "" {
			b, _ := json.Marshal(all)
			return json.Unmarshal(b, dst)
		}
	}
	return fmt.Errorf("traefik %s: more than 100 pages", path)
}
