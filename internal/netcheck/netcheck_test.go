package netcheck

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestStatusRanges(t *testing.T) {
	if !statusMatches("200-299,301", 301) || statusMatches("200-299", 302) || !statusMatches("bogus", 204) {
		t.Fatal("statusMatches")
	}
}

func TestDetectPortal(t *testing.T) {
	u := func(s string) []*url.URL { p, _ := url.Parse(s); return []*url.URL{p} }
	for _, c := range []struct{ url, body, want string }{
		{"https://app.example.com/", "<title>Authelia</title>", "Authelia"},
		{"https://sso.example.com/oauth2/start?rd=x", "", "oauth2-proxy"},
		{"https://app.example.com/", "<title>Home Assistant</title>", ""},
		{"https://app.example.com/login", "", ""},
	} {
		if got := detectPortal(u(c.url), []byte(c.body)); got != c.want {
			t.Errorf("%s %q: got %q, want %q", c.url, c.body, got, c.want)
		}
	}
}

func TestCertWarnBefore(t *testing.T) {
	now := time.Now()
	caddy := &x509.Certificate{NotBefore: now, NotAfter: now.Add(12 * time.Hour)}
	if w := certWarnBefore(caddy, 14); w != 2*time.Hour {
		t.Fatalf("a 12 h certificate warns 2 h before, not %v", w)
	}
	le := &x509.Certificate{NotBefore: now, NotAfter: now.Add(90 * 24 * time.Hour)}
	if w := certWarnBefore(le, 14); w != 14*24*time.Hour {
		t.Fatalf("a 90-day certificate keeps the 14 days: %v", w)
	}
}

// An endpoint written as http://host has port 80, not Docker's 2375.
func TestForbiddenAddrDefaultPorts(t *testing.T) {
	if !forbiddenAddr("127.0.0.1:80", []string{"http://127.0.0.1"}) || !forbiddenAddr("127.0.0.1:2375", []string{"tcp://127.0.0.1"}) {
		t.Fatal("default ports")
	}
	if forbiddenAddr("127.0.0.1:2375", []string{"http://127.0.0.1"}) {
		t.Fatal("http:// is port 80")
	}
}

func TestDialerRefusesDockerEndpoint(t *testing.T) {
	c := New()
	c.Forbidden = func() []string { return []string{"tcp://127.0.0.1:2375"} }
	for _, network := range []string{"udp", "tcp"} {
		d := c.dialer()
		if _, err := d.DialContext(context.Background(), network, "127.0.0.1:2375"); !errors.Is(err, errDockerAPI) {
			t.Errorf("%s dial to the proxy: %v", network, err)
		}
	}
}

func TestSameOrigin(t *testing.T) {
	u := func(s string) *url.URL { p, _ := url.Parse(s); return p }
	if !sameOrigin(u("https://a.example.com/x"), u("HTTPS://A.example.com:443/y")) || sameOrigin(u("https://a.example.com/"), u("http://a.example.com/")) {
		t.Fatal("sameOrigin")
	}
}

// Go's error quotes what a service that is not HTTP answered first (an SSH
// banner, a mail greeting): that never reaches the message.
func TestHTTPDoesNotEchoOtherProtocols(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.Write([]byte("hello-banner 1.2.3\r\n\r\n"))
			conn.Close()
		}
	}()
	r := New().Run(context.Background(), Spec{Type: "http", Target: "http://" + ln.Addr().String(), Timeout: 5, ExpectedStatus: "200-399"})
	if r.Outcome != Fail || strings.Contains(r.Message, "banner") {
		t.Fatalf("%+v", r)
	}
}
