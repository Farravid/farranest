package netcheck

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// onAllAddresses is a server that listens on every address of this machine.
func onAllAddresses(t *testing.T, h http.HandlerFunc) (srv *httptest.Server, port string) {
	t.Helper()
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	srv = httptest.NewUnstartedServer(h)
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	_, port, _ = net.SplitHostPort(ln.Addr().String())
	return srv, port
}

// Every way to write this machine's address reaches a proxy that listens on
// it, whatever address its endpoint names: directly, over TCP or sent there
// by a 307, which repeats the POST.
func TestDockerProxyRefusedOnEveryLocalAddress(t *testing.T) {
	var hits, posts atomic.Int32
	_, port := onAllAddresses(t, func(_ http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method == http.MethodPost {
			posts.Add(1)
		}
	})
	hosts := []string{"127.0.0.1", "127.0.0.2", "0.0.0.0", "0", "", "[::]", "[::1]", "[::ffff:0.0.0.0]", "[::ffff:127.0.0.1]", "[::ffff:127.0.0.1%lo]", "[::1%lo]"}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		if ip := a.(*net.IPNet).IP; ip.To4() != nil && !ip.IsLoopback() {
			hosts = append(hosts, ip.String())
			break
		}
	}
	for _, host := range hosts {
		t.Run(host, func(t *testing.T) {
			inURL := strings.ReplaceAll(host, "%", "%25") + ":" + port
			redirect := httptest.NewServer(http.RedirectHandler("http://"+inURL+"/containers/db/restart", http.StatusTemporaryRedirect))
			defer redirect.Close()
			checks := map[string]Spec{
				"http":     {Type: "http", Target: "http://" + inURL + "/", Timeout: 5, ExpectedStatus: "200-299", AllowLoginPage: true},
				"tcp":      {Type: "tcp", Target: host + ":" + port, Timeout: 5},
				"redirect": {Type: "http", Method: "POST", Body: "{}", Target: redirect.URL, Timeout: 5, ExpectedStatus: "200-299", AllowLoginPage: true},
			}
			for name, s := range checks {
				if host == "" && name != "tcp" {
					continue // a URL without a host is refused before dialing
				}
				if r := New().Run(context.Background(), s); r.Outcome != OK {
					// "0" needs the C resolver, and some systems have no IPv6.
					if host == "0" || strings.HasPrefix(host, "[::") {
						t.Logf("%s: not reachable from here: %s", name, r.Message)
						continue
					}
					t.Fatalf("%s does not reach the proxy even without the guard: %+v", name, r)
				}
				for _, ep := range []string{"tcp://127.0.0.1:" + port, "tcp://[::1]:" + port, "tcp://localhost:" + port, "tcp://[::1%25lo]:" + port} {
					c := New()
					c.Forbidden = func() []string { return []string{ep} }
					hits.Store(0)
					posts.Store(0)
					if r := c.Run(context.Background(), s); r.Outcome != Fail || !strings.Contains(r.Message, "Docker") || hits.Load() != 0 {
						t.Errorf("%s, endpoint %s: %+v, %d requests (%d POST)", name, ep, r, hits.Load(), posts.Load())
					}
				}
			}
		})
	}
}

func TestForbiddenAddr(t *testing.T) {
	own := "127.0.0.1"
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if ip := a.(*net.IPNet).IP; ip.To4() != nil && !ip.IsLoopback() {
			own = ip.String()
		}
	}
	for _, c := range []struct {
		address, endpoint string
		want              bool
	}{
		{"0.0.0.0:2375", "tcp://192.0.2.7:2375", true},
		{"[::%lo]:2375", "tcp://192.0.2.7:2375", true},
		{"[::ffff:192.0.2.7]:2375", "tcp://192.0.2.7:2375", true},
		{"[fe80::7%eth0]:2375", "tcp://[fe80::7%25eth1]:2375", true},
		{"127.0.0.1:2375", "tcp://" + own + ":2375", true}, // the endpoint names an interface of this machine
		{own + ":2375", "tcp://127.0.0.1:2375", true},
		{"not an address", "tcp://192.0.2.7:2375", true},
		{"192.0.2.8:2375", "tcp://192.0.2.7:2375", false},
		{"192.0.2.8:2375", "tcp://127.0.0.1:2375", false},
		{"127.0.0.1:2375", "tcp://192.0.2.7:2375", false},
		{"0.0.0.0:80", "tcp://127.0.0.1:2375", false},
	} {
		if got := forbiddenAddr(c.address, []string{c.endpoint}); got != c.want {
			t.Errorf("%s with %s: %v", c.address, c.endpoint, got)
		}
	}
	if !thisMachine(netip.MustParseAddr(own)) {
		t.Errorf("%s is an address of this machine", own)
	}
}

func TestResolveEndpointsKeepsWhatDoesNotResolve(t *testing.T) {
	const lost = "tcp://docker-proxy.invalid:2375"
	out, unresolved := ResolveEndpoints(context.Background(), []string{"unix:///var/run/docker.sock", "", lost, "tcp://192.0.2.7:2375"})
	if !slices.Equal(out, []string{lost, "tcp://192.0.2.7:2375"}) || !slices.Equal(unresolved, []string{lost}) {
		t.Errorf("%v, unresolved %v", out, unresolved)
	}
}

// rawServer answers every connection with the same bytes.
func rawServer(t *testing.T, answer string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				conn.Read(make([]byte, 4096)) // or closing resets the answer
				conn.Write([]byte(answer))
			}()
		}
	}()
	return "http://" + ln.Addr().String()
}

// Go's errors quote the part of the answer they could not read: none of it
// reaches the message. It still counts as a network failure, so Farranest
// looks at its own network first.
func TestBadAnswersAreNotQuoted(t *testing.T) {
	for name, answer := range map[string]string{
		"banner":            "hunter2-banner 1.2.3\r\n\r\n",
		"status code":       "HTTP/1.1 hunter2 OK\r\n\r\n",
		"version":           "HTTP/hunter2 200 OK\r\n\r\n",
		"header line":       "HTTP/1.1 200 OK\r\nhunter2 without a colon\r\n\r\n",
		"first header line": "HTTP/1.1 200 OK\r\n hunter2: x\r\n\r\n",
		"content length":    "HTTP/1.1 200 OK\r\nContent-Length: hunter2\r\n\r\n",
		"content lengths":   "HTTP/1.1 200 OK\r\nContent-Length: 1\r\nContent-Length: hunter2\r\n\r\n",
		"transfer encoding": "HTTP/1.1 200 OK\r\nTransfer-Encoding: hunter2\r\n\r\n",
		"location":          "HTTP/1.1 302 Found\r\nLocation: http://hunter2 %zz/\r\nContent-Length: 0\r\n\r\n",
		"location scheme":   "HTTP/1.1 302 Found\r\nLocation: hunter2://x/\r\nContent-Length: 0\r\n\r\n",
		"location closed":   "HTTP/1.1 302 Found\r\nLocation: /hunter2\r\nContent-Length: 0\r\n\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			r := New().Run(context.Background(), Spec{Type: "http", Target: rawServer(t, answer), Timeout: 5, ExpectedStatus: "200-399"})
			if r.Outcome != Fail || !r.NetError || strings.Contains(r.Message, "hunter2") {
				t.Errorf("%+v", r)
			}
			if name != "location closed" && r.Message != "The answer is not valid HTTP" {
				t.Errorf("message %q", r.Message)
			}
		})
	}
	// The address the person wrote stays in the message.
	target := rawServer(t, "")
	u, _ := url.Parse(target)
	if r := New().Run(context.Background(), Spec{Type: "http", Target: target, Timeout: 5}); !strings.Contains(r.Message, u.Host) {
		t.Errorf("%+v", r)
	}
}

// The hub's checks keep Go's limit; only the agent sets a lower one.
func TestLargeHeadersAreFineInTheHub(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Large", strings.Repeat("a", 300<<10))
	}))
	defer srv.Close()
	if r := New().Run(context.Background(), Spec{Type: "http", Target: srv.URL, Timeout: 5, ExpectedStatus: "200-299"}); r.Outcome != OK {
		t.Errorf("%+v", r)
	}
}
