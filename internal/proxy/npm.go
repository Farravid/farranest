package proxy

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"github.com/farravid/farranest/internal/catalog"
)

// npm reads the proxy hosts of Nginx Proxy Manager, logging in with a user
// and secret and logging in again once when the token is rejected.
//
// Schema, from NPM's OpenAPI files:
//   - https://github.com/NginxProxyManager/nginx-proxy-manager/blob/develop/backend/schema/paths/tokens/post.json
//     POST /api/tokens {identity, secret} -> {token, expires}, or
//     {requires_2fa, challenge_token} when the user has 2FA
//   - .../backend/schema/components/proxy-host-object.json
//     GET /api/nginx/proxy-hosts -> [{domain_names, forward_scheme,
//     forward_host, forward_port, access_list_id, certificate_id,
//     advanced_config, enabled, locations: [{path, advanced_config}]}]
type npm struct {
	base, user, secret string
	http               *http.Client

	mu    sync.Mutex
	token string
}

type npmHost struct {
	DomainNames    []string `json:"domain_names"`
	ForwardScheme  string   `json:"forward_scheme"`
	ForwardHost    string   `json:"forward_host"`
	ForwardPort    int      `json:"forward_port"`
	AccessListID   int      `json:"access_list_id"`
	CertificateID  any      `json:"certificate_id"` // integer, or "new" in requests
	AdvancedConfig string   `json:"advanced_config"`
	Enabled        bool     `json:"enabled"`
	Locations      []struct {
		Path           string `json:"path"`
		AdvancedConfig string `json:"advanced_config"`
	} `json:"locations"`
}

// signIn reports whether visitors of the host's front page go through a
// sign-in service, and which. The nginx written by hand for it is in the
// custom location "/" and in Advanced, where a location "/" goes first.
func (h npmHost) signIn() (login string, asks bool) {
	conf := nginxComment.ReplaceAllString(h.AdvancedConfig, "$1")
	server, front := nginxAuthRequest(conf)
	for _, l := range h.Locations {
		if l.Path == "/" {
			own := nginxComment.ReplaceAllString(l.AdvancedConfig, "$1")
			conf += "\n" + own
			front, _ = nginxAuthRequest(own)
		}
	}
	if cmp.Or(front, server, "off") == "off" {
		return "", false
	}
	// The directive only names a location, so what that location passes to and
	// includes counts too.
	return catalog.Login(conf), true
}

var (
	nginxComment = regexp.MustCompile(`(?m)(^|[\s;{}])#.*$`)
	nginxToken   = regexp.MustCompile(`"[^"]*"|'[^']*'|[;{}]|[^\s;{}"']+`)
)

// nginxAuthRequest returns the auth_request in force in conf outside any block
// and in its location "/": where it asks, "off", or "" when there is none.
func nginxAuthRequest(conf string) (outside, front string) {
	var blocks [][]string
	var line []string
	for _, t := range nginxToken.FindAllString(conf, -1) {
		switch t {
		case "{":
			blocks = append(blocks, line)
		case "}":
			if len(blocks) > 0 {
				blocks = blocks[:len(blocks)-1]
			}
		case ";":
			v := ""
			if len(line) > 1 && line[0] == "auth_request" {
				v = line[1]
			} else if len(line) > 1 && line[0] == "include" && nginxAuthSnippet.MatchString(line[1]) {
				v = line[1]
			}
			switch {
			case v == "":
			case len(blocks) == 0:
				outside = v
			case len(blocks) == 1 && len(blocks[0]) > 1 && blocks[0][0] == "location" && blocks[0][len(blocks[0])-1] == "/":
				front = v
			}
		default:
			line = append(line, t)
			continue
		}
		line = nil
	}
	return outside, front
}

// nginxAuthSnippet is the file that Authelia's guide keeps auth_request in.
// The other one, authelia-location.conf, only declares where it asks.
//
// https://www.authelia.com/integration/proxies/nginx-proxy-manager/
var nginxAuthSnippet = regexp.MustCompile(`auth[-_]?request[^/]*$`)

var errNPMUnauthorized = errors.New("npm: token rejected")

func (n *npm) Routes(ctx context.Context) ([]Route, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	hosts, err := n.hosts(ctx)
	if errors.Is(err, errNPMUnauthorized) {
		slog.Debug("npm: token rejected, logging in again", "endpoint", n.base)
		n.token = ""
		hosts, err = n.hosts(ctx)
	}
	if err != nil {
		return nil, err
	}
	var out []Route
	seen := map[string]bool{}
	for _, h := range hosts {
		if !h.Enabled {
			continue
		}
		login, asks := h.signIn()
		rt := Route{
			Scheme:    "http",
			Upstream:  fmt.Sprintf("%s://%s:%d", h.ForwardScheme, h.ForwardHost, h.ForwardPort),
			Protected: h.AccessListID != 0 || asks,
			Login:     login,
		}
		if id, ok := h.CertificateID.(float64); ok && id != 0 {
			rt.Scheme = "https"
		}
		for _, d := range h.DomainNames {
			if seen[d] || strings.Contains(d, "*") {
				continue
			}
			seen[d] = true
			rt.Host = d
			out = append(out, rt)
		}
	}
	return out, nil
}

func (n *npm) hosts(ctx context.Context) ([]npmHost, error) {
	if n.token == "" {
		if err := n.login(ctx); err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, n.base+"/api/nginx/proxy-hosts", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+n.token)
	resp, err := n.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("npm proxy-hosts: %w", err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return nil, errNPMUnauthorized
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("npm proxy-hosts: %s", resp.Status)
	}
	var hosts []npmHost
	if err := json.NewDecoder(resp.Body).Decode(&hosts); err != nil {
		return nil, fmt.Errorf("npm proxy-hosts: %w", err)
	}
	return hosts, nil
}

// login errors carry the HTTP status only: servers may echo the request body.
func (n *npm) login(ctx context.Context) error {
	body, _ := json.Marshal(map[string]string{"identity": n.user, "secret": n.secret})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.base+"/api/tokens", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.http.Do(req)
	if err != nil {
		return fmt.Errorf("npm login: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("npm login: %s", resp.Status)
	}
	var tok struct {
		Token       string `json:"token"`
		Requires2FA bool   `json:"requires_2fa"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tok); err != nil {
		return fmt.Errorf("npm login: %w", err)
	}
	if tok.Requires2FA || tok.Token == "" {
		return errors.New("npm login: the user needs two-factor authentication, which Farranest does not support; use a user without it")
	}
	n.token = tok.Token
	return nil
}
