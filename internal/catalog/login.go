package catalog

import "strings"

// logins are the sign-in services a reverse proxy usually asks before letting
// someone through. A needle is part of the service's host or container name,
// or the path of its check, because the address is often just 127.0.0.1:9091.
var logins = []struct {
	name    string
	needles []string
}{
	{"Authelia", []string{"authelia", "/api/authz/", "/api/verify"}},
	{"Authentik", []string{"authentik"}}, // also /outpost.goauthentik.io/
	{"Tinyauth", []string{"tinyauth", "/api/auth/caddy", "/api/auth/traefik", "/api/auth/nginx"}},
	{"oauth2-proxy", []string{"oauth2-proxy", "oauth2_proxy", "/oauth2/auth"}},
	{"Pomerium", []string{"pomerium"}},
	{"Keycloak", []string{"keycloak"}},
	{"Cloudflare Access", []string{"cloudflareaccess.com"}},
}

// Login names the sign-in service a proxy's forward auth points at, from the
// address and path it calls, or "" when it isn't a known one.
func Login(target string) string {
	hay := strings.ToLower(target)
	for _, l := range logins {
		for _, n := range l.needles {
			if strings.Contains(hay, n) {
				return l.name
			}
		}
	}
	return ""
}
