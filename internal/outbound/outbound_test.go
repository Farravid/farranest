package outbound

import (
	"testing"

	"golang.org/x/net/http/httpproxy"
)

func TestProxyHonoursNoProxy(t *testing.T) {
	r := NewWithProxy(&httpproxy.Config{
		HTTPSProxy: "http://usuario:clave@vpn:8888",
		HTTPProxy:  "http://vpn:8888",
		NoProxy:    "localhost,.home.arpa,10.0.0.0/8",
	})
	if got := r.ProxyFor("https://ntfy.sh/topic"); got != "vpn:8888" {
		t.Fatalf("ntfy.sh via proxy without credentials: %q", got)
	}
	for _, direct := range []string{"https://ntfy.home.arpa", "http://10.0.0.5:2586", "http://localhost:8080"} {
		if got := r.ProxyFor(direct); got != "" {
			t.Fatalf("%s should go direct, got %q", direct, got)
		}
	}
	r.AddSource(func() []Destination {
		return []Destination{{ID: "ntfy", Destination: "ntfy.sh", URL: "https://ntfy.sh"}, {ID: "uptime:x", Destination: "x"}}
	})
	for _, d := range r.List() {
		switch d.ID {
		case "ntfy":
			if d.Proxy == nil || *d.Proxy != "vpn:8888" {
				t.Fatalf("listed proxy: %v", d.Proxy)
			}
		case "uptime:x":
			if d.Proxy != nil {
				t.Fatal("monitor checks go direct")
			}
		}
	}
}
