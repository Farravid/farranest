package proxy

import "testing"

// PathOnly: the upstream serves some paths, not the front page. One that only
// some visitors reach still serves it.
func TestPathOnly(t *testing.T) {
	for body, want := range map[string]bool{
		"reverse_proxy wiki:80":                            false,
		"handle /wiki/* {\n\t\treverse_proxy wiki:80\n\t}": true,
		"reverse_proxy /api/* api:80\n\tfile_server":       true,
		"handle /api/* {\n\t\treverse_proxy api:80\n\t}\n\thandle {\n\t\treverse_proxy web:80\n\t}":         false,
		"@lan remote_ip 192.0.2.0/24\n\thandle @lan {\n\t\treverse_proxy web:80\n\t}\n\trespond \"no\" 403": false,
	} {
		got := ParseCaddyfile("apps.example.com {\n\t" + body + "\n}\n")
		if len(got) != 1 || got[0].PathOnly != want {
			t.Errorf("%s\ngot %+v, want PathOnly %v", body, got, want)
		}
	}
	if got := ParseCaddyfile("apps.example.com/wiki {\n\treverse_proxy wiki:80\n}\n"); len(got) != 1 || !got[0].PathOnly {
		t.Errorf("an address with a path: %+v", got)
	}
	if got := pickRoutes([]hostRoute{{Route: Route{Host: "apps.example.com", Upstream: "wiki:80"}, front: no}}); !got[0].PathOnly {
		t.Errorf("a Traefik rule with a path: %+v", got)
	}
}
