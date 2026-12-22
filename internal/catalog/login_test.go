package catalog

import "testing"

func TestLogin(t *testing.T) {
	for target, want := range map[string]string{
		"authelia:9091":                                              "Authelia",
		"127.0.0.1:9091 /api/authz/forward-auth":                     "Authelia",
		"http://192.0.2.5:9091/api/verify?rd=https://auth.home.arpa": "Authelia",
		"http://ak:9000/outpost.goauthentik.io/auth/traefik":         "Authentik",
		"http://tinyauth:3000/api/auth/traefik":                      "Tinyauth",
		"192.0.2.5:4180 /oauth2/auth":                                "oauth2-proxy",
		"http://gate:8080/check":                                     "",
		"":                                                           "",
	} {
		if got := Login(target); got != want {
			t.Errorf("Login(%q) = %q, want %q", target, got, want)
		}
	}
}
