// Package proxy reads the routes a reverse proxy serves, whatever the proxy.
package proxy

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/farravid/farranest/internal/dockerapi"
)

// Route is one host the reverse proxy serves, as its own configuration says.
type Route struct {
	Host      string `json:"host"`                // "app.example.com" or "app.example.com:8443"
	Scheme    string `json:"scheme"`              // "https" | "http"
	Upstream  string `json:"upstream"`            // as the proxy writes it: "app:80", "http://192.0.2.5:8080"; "" if not a reverse proxy
	Protected bool   `json:"protected"`           // forward auth / access list in front of it
	Login     string `json:"login,omitempty"`     // the sign-in service forward auth asks ("Authelia"); "" if unknown or an access list
	Container string `json:"container,omitempty"` // container that declares the route (label adapters, Traefik @docker); "" if unknown
	PathOnly  bool   `json:"pathOnly,omitempty"`  // Upstream serves some paths of the host, not its front page
}

// Source reads the routes of one reverse proxy. Routes never returns a
// partial list: on error the caller keeps the previous one.
type Source interface {
	Routes(ctx context.Context) ([]Route, error)
}

type Kind string

const (
	Caddyfile     Kind = "caddyfile"      // Endpoint: path of the read-only mounted Caddyfile
	CaddyLabels   Kind = "caddy-labels"   // caddy-docker-proxy labels, read from Docker
	TraefikAPI    Kind = "traefik-api"    // Endpoint: http://traefik:8080 (api@internal)
	TraefikLabels Kind = "traefik-labels" // traefik.http.* labels, read from Docker
	NPM           Kind = "npm"            // Endpoint: http://npm:81; User/Secret: login
)

var Kinds = []Kind{Caddyfile, CaddyLabels, TraefikAPI, TraefikLabels, NPM}

type Deps struct {
	HTTP       *http.Client                                             // from outbound; adapters never build their own
	Containers func(ctx context.Context) ([]dockerapi.Container, error) // label adapters
	ReadFile   func(path string) ([]byte, error)                        // nil means os.ReadFile
}

type Conf struct {
	Kind         Kind
	Endpoint     string
	User, Secret string // Secret already revealed
}

// New builds the adapter for c.Kind; an unknown kind is an error.
func New(c Conf, d Deps) (Source, error) {
	if d.ReadFile == nil {
		d.ReadFile = os.ReadFile
	}
	if (c.Kind == CaddyLabels || c.Kind == TraefikLabels) && d.Containers == nil {
		return nil, fmt.Errorf("proxy: %s needs Docker access", c.Kind)
	}
	switch c.Kind {
	case Caddyfile:
		return caddyfile{path: c.Endpoint, readFile: d.ReadFile}, nil
	case CaddyLabels:
		return caddyLabels{containers: d.Containers}, nil
	case TraefikLabels:
		return traefikLabels{containers: d.Containers}, nil
	case TraefikAPI:
		return traefikAPI{base: strings.TrimRight(c.Endpoint, "/"), http: d.HTTP}, nil
	case NPM:
		return &npm{base: strings.TrimRight(c.Endpoint, "/"), user: c.User, secret: c.Secret, http: d.HTTP}, nil
	}
	return nil, fmt.Errorf("proxy: unknown kind %q", c.Kind)
}
