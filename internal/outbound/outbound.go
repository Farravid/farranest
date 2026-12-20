// Package outbound is the single gate for connections Farranest starts. Every
// destination is registered with its purpose; optional ones are refused while
// airgap mode is on. The «Outgoing connections» page lists this same registry.
package outbound

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"sync"
	"time"

	"golang.org/x/net/http/httpproxy"
)

type Destination struct {
	ID              string     `json:"id"`
	Destination     string     `json:"destination"`
	Purpose         string     `json:"purpose"`
	Module          string     `json:"module"`
	Optional        bool       `json:"optional"`
	Enabled         bool       `json:"enabled"`
	BlockedByAirgap bool       `json:"blockedByAirgap"`
	LastContact     *time.Time `json:"lastContact"`
	// Proxy is the HTTP(S)_PROXY this destination goes through (host:port, no
	// credentials); nil when it goes direct.
	Proxy *string `json:"proxy"`
	// URL is set for destinations reached through Do, so the proxy can be resolved.
	URL string `json:"-"`
}

var ErrAirgap = errors.New("outbound: blocked by airgap mode")

type Registry struct {
	mu      sync.Mutex
	airgap  bool
	last    map[string]time.Time
	sources []func() []Destination
	Client  *http.Client
	proxy   func(*url.URL) (*url.URL, error)
}

// New builds the registry; every request it sends honours HTTP_PROXY,
// HTTPS_PROXY and NO_PROXY (read once at start), so it can leave through a VPN.
func New() *Registry { return NewWithProxy(httpproxy.FromEnvironment()) }

func NewWithProxy(cfg *httpproxy.Config) *Registry {
	r := &Registry{last: map[string]time.Time{}, proxy: cfg.ProxyFunc()}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = func(req *http.Request) (*url.URL, error) { return r.proxy(req.URL) }
	tr.MaxIdleConnsPerHost = 2
	tr.IdleConnTimeout = 60 * time.Second
	r.Client = &http.Client{Transport: tr, Timeout: 20 * time.Second}
	return r
}

// ProxyFor returns the proxy host:port used for rawURL, or "" when direct.
func (r *Registry) ProxyFor(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return ""
	}
	p, err := r.proxy(u)
	if err != nil || p == nil {
		return ""
	}
	return p.Host // url.URL.Host never carries the user:password part
}

func (r *Registry) SetAirgap(on bool) { r.mu.Lock(); r.airgap = on; r.mu.Unlock() }

func (r *Registry) Airgap() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.airgap }

// AddSource registers a function that reports the destinations a module uses.
func (r *Registry) AddSource(f func() []Destination) {
	r.mu.Lock()
	r.sources = append(r.sources, f)
	r.mu.Unlock()
}

// Allowed reports whether a destination may be contacted now.
func (r *Registry) Allowed(optional bool) bool { return !(optional && r.Airgap()) }

// Do sends req on behalf of destination id. Optional destinations fail with
// ErrAirgap while airgap mode is on.
func (r *Registry) Do(ctx context.Context, id string, optional bool, req *http.Request) (*http.Response, error) {
	return r.DoWith(ctx, r.Client, id, optional, req)
}

// DoWith is Do through a client from NewClient, for a destination that needs
// its own TLS settings (a self-signed certificate pinned by fingerprint).
func (r *Registry) DoWith(ctx context.Context, c *http.Client, id string, optional bool, req *http.Request) (*http.Response, error) {
	if !r.Allowed(optional) {
		return nil, ErrAirgap
	}
	resp, err := c.Do(req.WithContext(ctx))
	r.Touch(id)
	return resp, err
}

// NewClient is a client with the registry's proxy rules and its own TLS
// configuration. Send its requests with DoWith so airgap and the last
// contact still apply.
func (r *Registry) NewClient(tc *tls.Config, timeout time.Duration) *http.Client {
	tr := r.Client.Transport.(*http.Transport).Clone()
	tr.TLSClientConfig = tc
	return &http.Client{Transport: tr, Timeout: timeout}
}

func (r *Registry) Touch(id string) { r.mu.Lock(); r.last[id] = time.Now(); r.mu.Unlock() }

func (r *Registry) List() []Destination {
	r.mu.Lock()
	srcs := append([]func() []Destination{}, r.sources...)
	airgap := r.airgap
	r.mu.Unlock()
	var out []Destination
	for _, f := range srcs {
		out = append(out, f()...)
	}
	r.mu.Lock()
	for i := range out {
		if t, ok := r.last[out[i].ID]; ok {
			tt := t
			out[i].LastContact = &tt
		}
		out[i].BlockedByAirgap = out[i].Optional && airgap && out[i].Enabled
		if out[i].URL != "" {
			if p := r.ProxyFor(out[i].URL); p != "" {
				out[i].Proxy = &p
			}
		}
	}
	r.mu.Unlock()
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Module != out[j].Module {
			return out[i].Module < out[j].Module
		}
		return out[i].Destination < out[j].Destination
	})
	if out == nil {
		out = []Destination{}
	}
	return out
}

// Host returns the host[:port] of a URL, or the input when it is not a URL.
func Host(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	return u.Host
}
