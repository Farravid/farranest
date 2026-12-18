package upd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"
)

type statusErr int

func (e statusErr) Error() string   { return fmt.Sprintf("http %d", int(e)) }
func (e statusErr) HTTPStatus() int { return int(e) }

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "x" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return false }

var _ net.Error = timeoutErr{}

func TestTransient(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"rate limited", &RateLimitedError{Registry: "ghcr.io", RetryAfter: time.Now()}, true},
		{"wrapped rate limited", fmt.Errorf("pull: %w", &RateLimitedError{}), true},
		{"deadline", fmt.Errorf("x: %w", context.DeadlineExceeded), true},
		{"net timeout", fmt.Errorf("x: %w", timeoutErr{}), true},
		{"dns", &net.DNSError{Err: "no such host", Name: "ghcr.io"}, true},
		{"http 429", statusErr(429), true},
		{"http 502", statusErr(502), true},
		{"http 403", statusErr(403), false},
		{"http 404", statusErr(404), false},
		{"http 403 with timeout text", fmt.Errorf("%w: timeout", statusErr(403)), false},
		{"no access", &NoAccessError{Registry: "ghcr.io", What: "x", Status: 403}, false},
		{"canceled", context.Canceled, false},
		{"text retry-after", errors.New("error from registry: retry-after: 594µs, allowed: 44000/minute"), true},
		{"text toomanyrequests", errors.New("toomanyrequests: You have reached your pull rate limit"), true},
		{"text tls timeout", errors.New("net/http: TLS handshake timeout"), true},
		{"text 503", errors.New("received unexpected HTTP status: 503 Service Unavailable"), true},
		{"text agent offline", errors.New("not_connected"), true},
		{"text pull access denied", errors.New("pull access denied for acme/app, repository does not exist"), false},
		{"text manifest unknown", errors.New("manifest unknown: manifest unknown"), false},
		{"text not found", errors.New("Error response from daemon: acme/app:9 not found"), false},
		{"text 401", errors.New("unauthorized: authentication required"), false},
		{"text 403", errors.New("El servidor git respondió 403: forbidden"), false},
		{"text other", errors.New("no space left on device"), false},
	}
	for _, c := range cases {
		if got := Transient(c.err); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestParseImageRef(t *testing.T) {
	d := "sha256:" + "a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90"
	cases := []struct{ in, reg, repo, tag, dig, str string }{
		{"postgres", "docker.io", "library/postgres", "latest", "", "postgres:latest"},
		{"postgres:16.4", "docker.io", "library/postgres", "16.4", "", "postgres:16.4"},
		{"jellyfin/jellyfin:10.11.2", "docker.io", "jellyfin/jellyfin", "10.11.2", "", "jellyfin/jellyfin:10.11.2"},
		{"ghcr.io/immich-app/immich-server:v2.2.3", "ghcr.io", "immich-app/immich-server", "v2.2.3", "", "ghcr.io/immich-app/immich-server:v2.2.3"},
		{"localhost:5000/app:1", "localhost:5000", "app", "1", "", "localhost:5000/app:1"},
		{"redis:7@" + d, "docker.io", "library/redis", "7", d, "redis:7@" + d},
		{"index.docker.io/library/nginx:1.27", "docker.io", "library/nginx", "1.27", "", "nginx:1.27"},
	}
	for _, c := range cases {
		r, err := ParseImageRef(c.in)
		if err != nil {
			t.Fatalf("%s: %v", c.in, err)
		}
		if r.Registry != c.reg || r.Repository != c.repo || r.Tag != c.tag || r.Digest != c.dig || r.String() != c.str {
			t.Errorf("%s → %+v (%s)", c.in, r, r.String())
		}
	}
	for _, bad := range []string{"", "Upper/Case:1", "a b", "redis@sha256:short"} {
		if _, err := ParseImageRef(bad); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
}
