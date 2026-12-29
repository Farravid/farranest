package netcheck

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestStatusRanges(t *testing.T) {
	if !Accepts("200-299,301", 301) || Accepts("200-299", 302) || !Accepts("bogus", 204) {
		t.Fatal("Accepts")
	}
}

func TestDetectPortal(t *testing.T) {
	u := func(s string) []*url.URL { p, _ := url.Parse(s); return []*url.URL{p} }
	for _, c := range []struct{ url, body, want string }{
		{"https://app.example.com/", "<title>Authelia</title>", "Authelia"},
		{"https://sso.example.com/oauth2/start?rd=x", "", "oauth2-proxy"},
		{"https://app.example.com/", "<title>Home Assistant</title>", ""},
		{"https://app.example.com/login", "", ""},
		{"https://app.example.com/", `<title>Home</title><a href="https://auth.example.com">Authelia</a><svg><title>Authentik</title></svg>`, ""},
		{"https://app.example.com/", `<form id="kc-form-login">`, "Keycloak"},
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

func TestJSONExpectedNumbers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"build":1234567,"version":1.0}`)
	}))
	defer srv.Close()
	for _, c := range []struct {
		path, want string
		out        Outcome
	}{
		{"build", "1234567", OK},
		{"build", "1234568", Fail},
		{"version", "1", OK},
	} {
		r := New().HTTP(context.Background(), Spec{Target: srv.URL, ExpectedStatus: "200", JSONPath: c.path, JSONExpected: c.want, Timeout: 5})
		if r.Outcome != c.out {
			t.Errorf("%s=%s: %v %s", c.path, c.want, r.Outcome, r.Message)
		}
	}
}

func TestExpiredCertIgnored(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-120 * 24 * time.Hour), NotAfter: now.Add(-30 * 24 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.StartTLS()
	defer srv.Close()
	r := New().HTTP(context.Background(), Spec{Target: srv.URL, ExpectedStatus: "200", IgnoreTLS: true, TLSWarnDays: 14, Timeout: 5})
	if r.Outcome != Degraded || r.Message != "Answers fine, but the certificate has expired" {
		t.Fatalf("%v %s", r.Outcome, r.Message)
	}
}
