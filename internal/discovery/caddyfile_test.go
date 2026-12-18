package discovery

import "testing"

const caddyfile = `
{
	email admin@home.arpa
	servers { trusted_proxies static private_ranges }
}

(authelia) {
	forward_auth authelia:9091 {
		uri /api/authz/forward-auth
		copy_headers Remote-User Remote-Groups
	}
}

import /etc/caddy/extra/*.caddy

jellyfin.home.arpa, cine.home.arpa {
	reverse_proxy jellyfin:8096
}

# Paperless, behind Authelia
papeles.home.arpa {
	import authelia
	reverse_proxy paperless:8000 {
		header_up X-Real-IP {remote_host}
	}
}

wiki.home.arpa {
	forward_auth authelia:9091 {
		uri /api/authz/forward-auth
	}
	reverse_proxy http://bookstack:80
}

http://router.home.arpa:80 {
	reverse_proxy 192.168.1.1
}

*.apps.home.arpa {
	tls internal
	@grafana host grafana.apps.home.arpa
	handle @grafana {
		import authelia
		reverse_proxy grafana:3000
	}
	@forgejo {
		host git.apps.home.arpa
	}
	handle @forgejo {
		reverse_proxy forgejo:3000
	}
	handle {
		respond "no" 404
	}
}
`

func TestParseCaddyfile(t *testing.T) {
	got := map[string]CaddySite{}
	for _, s := range ParseCaddyfile(caddyfile) {
		got[s.Host] = s
	}
	want := map[string]CaddySite{
		"jellyfin.home.arpa":     {Host: "jellyfin.home.arpa", Scheme: "https", Upstream: "jellyfin:8096"},
		"cine.home.arpa":         {Host: "cine.home.arpa", Scheme: "https", Upstream: "jellyfin:8096"},
		"papeles.home.arpa":      {Host: "papeles.home.arpa", Scheme: "https", Upstream: "paperless:8000", Protected: true},
		"wiki.home.arpa":         {Host: "wiki.home.arpa", Scheme: "https", Upstream: "http://bookstack:80", Protected: true},
		"router.home.arpa":       {Host: "router.home.arpa", Scheme: "http", Upstream: "192.168.1.1"},
		"grafana.apps.home.arpa": {Host: "grafana.apps.home.arpa", Scheme: "https", Upstream: "grafana:3000", Protected: true},
		"git.apps.home.arpa":     {Host: "git.apps.home.arpa", Scheme: "https", Upstream: "forgejo:3000"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d sites: %+v", len(got), got)
	}
	for h, w := range want {
		if got[h] != w {
			t.Errorf("%s: got %+v want %+v", h, got[h], w)
		}
	}
	if UpstreamURL("paperless:8000") != "http://paperless:8000" || UpstreamURL("unix//run/x.sock") != "" || UpstreamURL("{upstream}") != "" {
		t.Fatal("UpstreamURL")
	}
}
