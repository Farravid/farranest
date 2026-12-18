package discovery

import "testing"

func TestRoutesOnePerHost(t *testing.T) {
	r := &Runner{}
	r.SetRoutes("caddyfile", []ProxyRoute{{Host: "b.lan", Upstream: "b:1"}, {Host: "a.lan", Upstream: "a:1"}, {Host: "a.lan", Upstream: "a:2"}})
	got := r.Routes()
	if len(got) != 2 || got[0].Host != "a.lan" || got[0].Upstream != "a:1" || got[1].Host != "b.lan" {
		t.Fatalf("%+v", got)
	}
}
