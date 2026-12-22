// Package proxycheck finds out whether the Docker socket proxies let Farranest do
// what it needs. A proxy that starts refusing a route after an image update
// answers 403 «forbidden by administrative rules» and Farranest would otherwise
// keep going green with logs or restarts silently broken.
package proxycheck

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/uptime"
)

// Endpoints are the proxies' addresses; an empty one is not probed.
type Endpoints struct {
	Read, Ops, Prune, Updater func() string
}

// ghost is a name no container, image or network has: write probes aimed at it
// reach Docker, get a 404 and change nothing.
const ghost = "farranest-probe-no-existe"

type probe struct {
	method, path, body string
	route              string // what the message shows; {id} stands for a real container id
	// mustDeny: the proxy has to refuse it (403); getting through means the
	// proxy allows more than Farranest needs.
	mustDeny bool
}

type proxy struct {
	label  string // «de lectura»
	get    func() string
	probes []probe
}

func proxies(e Endpoints) []proxy {
	post := func(p string) probe {
		return probe{method: "POST", path: p, route: "POST " + strings.SplitN(p, "?", 2)[0]}
	}
	return []proxy{
		{label: "read", get: e.Read, probes: []probe{
			{method: "GET", path: "/containers/json?limit=1", route: "GET /containers/json"},
			// The logs probe needs a real container; Run fills {id} in or skips it.
			{method: "GET", path: "/containers/{id}/logs?stdout=1&stderr=1&tail=1", route: "GET /containers/{id}/logs"},
			{method: "GET", path: "/images/json?limit=1", route: "GET /images/json"},
		}},
		{label: "actions", get: e.Ops, probes: []probe{
			post("/containers/" + ghost + "/start"),
			post("/containers/" + ghost + "/stop"),
			post("/containers/" + ghost + "/restart"),
		}},
		// Docker answers 400 to a malformed filter before it prunes. A valid
		// filter that matches nothing is not harmless: with the containerd
		// store an image prune first drops the leases of the pulls in
		// progress. /build/prune is not probed: prune.cfg allows both routes
		// in the same rule. Tagging must be denied: a proxy that allows it
		// (tecnativa's IMAGES=1) can replace any image.
		{label: "prune", get: e.Prune, probes: []probe{
			{method: "POST", path: "/images/prune?filters=x", route: "POST /images/prune"},
			{method: "POST", path: "/images/" + ghost + "/tag?repo=" + ghost, route: "POST /images/{name}/tag", mustDeny: true},
		}},
		{label: "updater", get: e.Updater, probes: []probe{
			{method: "GET", path: "/containers/json?limit=1", route: "GET /containers/json"},
			{method: "GET", path: "/images/" + ghost + "/json", route: "GET /images/{name}/json"},
			// An image that doesn't exist makes create fail with 404 before it creates anything.
			{method: "POST", path: "/containers/create", body: `{"Image":"` + ghost + `"}`, route: "POST /containers/create"},
			post("/containers/" + ghost + "/start"),
			post("/containers/" + ghost + "/stop"),
			post("/containers/" + ghost + "/rename?name=" + ghost + "-2"),
			{method: "DELETE", path: "/containers/" + ghost, route: "DELETE /containers/{id}"},
			{method: "POST", path: "/networks/" + ghost + "/connect", body: `{"Container":"` + ghost + `"}`, route: "POST /networks/{id}/connect"},
		}},
	}
}

// Result of one pass. Unreachable names the proxies that did not answer: a
// proxy that is down is the container monitor's business, not a denial.
type Result struct {
	Denied      []string // one sentence per proxy that refused something
	Open        []string // one sentence per proxy that allowed what it must refuse
	Unreachable []string
}

var hc = &http.Client{Timeout: 10 * time.Second}

// Run probes every configured proxy once.
func Run(ctx context.Context, e Endpoints) Result {
	var r Result
	for _, p := range proxies(e) {
		base := baseURL(p.get)
		if base == "" {
			continue
		}
		var denied, open []string
		down := false
		id := ""
		for _, pr := range p.probes {
			path := pr.path
			if strings.Contains(path, "{id}") {
				if id == "" {
					continue // no container to read logs from
				}
				path = strings.Replace(path, "{id}", url.PathEscape(id), 1)
			}
			code, body, err := do(ctx, pr.method, base+path, pr.body)
			if err != nil {
				down = true
				break
			}
			switch {
			case pr.mustDeny && code != http.StatusForbidden:
				open = append(open, pr.route)
			case !pr.mustDeny && code == http.StatusForbidden:
				denied = append(denied, pr.route)
			}
			if pr.path == "/containers/json?limit=1" && id == "" && code == http.StatusOK {
				var list []struct{ ID string }
				if json.Unmarshal(body, &list) == nil && len(list) > 0 {
					id = list[0].ID
				}
			}
		}
		if len(open) > 0 {
			r.Open = append(r.Open, fmt.Sprintf("The %s proxy allows %s, which can replace images run with the Docker socket: give it the restricted config of the current docker-compose.yml (deploy/socket-proxy/prune.cfg)", p.label, strings.Join(open, ", ")))
		}
		if len(denied) > 0 {
			r.Denied = append(r.Denied, fmt.Sprintf("The %s proxy denies %s (403): compare its service with the current docker-compose.yml", p.label, strings.Join(denied, ", ")))
		} else if down {
			r.Unreachable = append(r.Unreachable, p.label)
		}
	}
	return r
}

// Observe is the monitor's probe: down while a proxy denies something.
func Observe(ctx context.Context, e Endpoints) uptime.Observation {
	r := Run(ctx, e)
	switch {
	case len(r.Denied) > 0:
		return uptime.Observation{Outcome: uptime.OutcomeFail, Kind: "proxy_denied", Message: strings.Join(append(r.Denied, r.Open...), " · ")}
	case len(r.Open) > 0:
		return uptime.Observation{Outcome: uptime.OutcomeFail, Kind: "proxy_open", Message: strings.Join(r.Open, " · ")}
	case len(r.Unreachable) > 0:
		return uptime.Observation{Outcome: uptime.OutcomeInconclusive, Message: fmt.Sprintf("The %s proxy does not respond: could not check", strings.Join(r.Unreachable, ", "))}
	}
	return uptime.Observation{Outcome: uptime.OutcomeOK, Message: "The Docker proxies allow what Farranest needs"}
}

// Configured reports whether any proxy would be probed.
func Configured(e Endpoints) bool {
	for _, p := range proxies(e) {
		if baseURL(p.get) != "" {
			return true
		}
	}
	return false
}

// baseURL is empty for unset endpoints and for unix sockets, which no proxy
// sits in front of.
func baseURL(get func() string) string {
	if get == nil {
		return ""
	}
	ep := get()
	switch {
	case strings.HasPrefix(ep, "tcp://"):
		return "http://" + strings.TrimRight(strings.TrimPrefix(ep, "tcp://"), "/")
	case strings.HasPrefix(ep, "http://"):
		return strings.TrimRight(ep, "/")
	}
	return ""
}

func do(ctx context.Context, method, u, body string) (int, []byte, error) {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, b, nil
}
