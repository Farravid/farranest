package uptime

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// A JSON check that fails says what was expected, never the value it read:
// pointed at an inspect-like endpoint, the value is a list of passwords.
func TestHTTPJSONMismatchDoesNotEchoValue(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"Config":{"Env":["POSTGRES_PASSWORD=hunter2-example"]}}`))
	}))
	defer srv.Close()
	cfg := httpCfg(srv.URL)
	cfg.JSONPath, cfg.JSONExpected = "Config.Env", "x"
	o := probe(t, cfg)
	if o.Outcome != OutcomeFail || strings.Contains(o.Message, "hunter2") {
		t.Fatalf("%+v", o)
	}
}

// The read proxy answers GET /containers/{id}/json with every container's
// environment: HTTP, TCP and TLS monitors can't connect to any Docker API
// endpoint, by IP, by name or through a redirect.
func TestMonitorCannotReachDockerProxy(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"Config":{"Env":["POSTGRES_PASSWORD=hunter2-example"]}}`))
	}))
	defer proxy.Close()
	pu, _ := url.Parse(proxy.URL)
	redirect := httptest.NewServer(http.RedirectHandler(proxy.URL+"/containers/db/json", http.StatusFound))
	defer redirect.Close()
	ru, _ := url.Parse(redirect.URL)

	for _, ep := range []string{"tcp://" + pu.Host, "tcp://localhost:" + pu.Port()} {
		c := NewChecker(nil)
		c.Forbidden = func() []string { return []string{"unix:///var/run/docker.sock", "", ep} }
		for _, cfg := range []Config{
			httpCfg(proxy.URL + "/containers/db/json"),
			httpCfg("http://localhost:" + pu.Port() + "/containers/db/json"),
			httpCfg("http://localhost:" + ru.Port()),
			{Name: "t", Type: "tcp", Target: pu.Host},
			{Name: "t", Type: "tls", Target: pu.Host},
		} {
			cfg.ApplyDefaults()
			o := c.Probe(context.Background(), cfg)
			// localhost may be tried on ::1 first, where nothing listens:
			// the error then says «refused», and the check still fails.
			if o.Outcome != OutcomeFail || strings.Contains(o.Message, "hunter2") {
				t.Errorf("%s via %s: %+v", cfg.Target, ep, o)
			}
			if cfg.Target == pu.Host && !strings.Contains(o.Message, "Docker") {
				t.Errorf("%s via %s doesn't say why: %+v", cfg.Target, ep, o)
			}
		}
	}

	// Other ports on the same address still work.
	c := NewChecker(nil)
	c.Forbidden = func() []string { return []string{"tcp://127.0.0.1:1"} }
	if o := c.Probe(context.Background(), httpCfg(proxy.URL)); o.Outcome != OutcomeOK {
		t.Fatalf("an allowed target: %+v", o)
	}
}

// A DNS monitor with its own server goes through the same guard: pointed at a
// Docker proxy, it never connects.
func TestDNSMonitorCannotReachDockerProxy(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan struct{}, 1)
	go func() {
		if conn, err := ln.Accept(); err == nil {
			accepted <- struct{}{}
			conn.Close()
		}
	}()
	c := NewChecker(nil)
	c.Forbidden = func() []string { return []string{"tcp://" + ln.Addr().String()} }
	cfg := Config{Name: "d", Type: "dns", Target: "example.com", DNSServer: ln.Addr().String()}
	cfg.ApplyDefaults()
	cfg.Timeout = 2
	for _, network := range []string{"udp", "tcp"} {
		d := c.dialer()
		if _, err := d.DialContext(context.Background(), network, ln.Addr().String()); !errors.Is(err, errDockerAPI) {
			t.Errorf("%s dial to the proxy: %v", network, err)
		}
	}
	o := c.Probe(context.Background(), cfg)
	if o.Outcome == OutcomeOK || !strings.Contains(o.Message, "Docker") {
		t.Errorf("DNS through the proxy: %+v", o)
	}
	select {
	case <-accepted:
		t.Error("the DNS monitor connected to the proxy")
	default:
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
