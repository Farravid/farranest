package httpapi

import (
	"net/http/httptest"
	"testing"

	"github.com/farravid/farranest/internal/config"
)

// X-Forwarded-For counts only from a trusted proxy, read from the right,
// skipping trusted hops; anything else gets the socket's address.
func TestClientIPXFF(t *testing.T) {
	s := &Server{Cfg: &config.Config{TrustedProxies: []string{"172.30.0.10", "198.51.100.0/24"}}}
	cases := []struct{ remote, xff, want string }{
		{"192.0.2.5:1234", "203.0.113.9", "192.0.2.5"},                  // untrusted peer: header ignored
		{"172.30.0.10:1234", "203.0.113.9", "203.0.113.9"},              // the proxy
		{"172.30.0.11:1234", "203.0.113.9", "172.30.0.11"},              // a neighbour of the proxy
		{"172.30.0.10:1234", "203.0.113.1, 203.0.113.9", "203.0.113.9"}, // the client can't prepend
		{"172.30.0.10:1234", "203.0.113.9, 198.51.100.7", "203.0.113.9"},
		{"172.30.0.10:1234", "", "172.30.0.10"},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		if got := s.clientIP(r); got != c.want {
			t.Errorf("%s %q: %s, want %s", c.remote, c.xff, got, c.want)
		}
	}
}
