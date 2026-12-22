package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/netcheck"
)

func httpCheck(target string) agentproto.CheckArgs {
	return agentproto.CheckArgs{Spec: netcheck.Spec{Type: "http", Target: target, Timeout: 5, ExpectedStatus: "200-299"}}
}

func checksAgent(t *testing.T) *Agent {
	a, _ := testAgent(t)
	a.Cfg.Checks.Enabled = true
	return a
}

func result(t *testing.T, m agentproto.Message) netcheck.Result {
	t.Helper()
	if m.Error != "" {
		t.Fatalf("refused: %s", m.Error)
	}
	var r netcheck.Result
	if err := json.Unmarshal(m.Data, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestChecksNeedPermission(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	a, _ := testAgent(t) // agent.yml without a checks section
	if m := call(a, "checks.run", httpCheck(srv.URL)); !strings.Contains(m.Error, "checks.enabled") || hits.Load() != 0 {
		t.Fatalf("%+v, %d requests", m, hits.Load())
	}
	a.Cfg.Checks.Enabled = true
	if r := result(t, call(a, "checks.run", httpCheck(srv.URL))); r.Outcome != netcheck.OK || hits.Load() != 1 {
		t.Fatalf("%+v, %d requests", r, hits.Load())
	}
}

func TestChecksConfig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "agent.yml")
	for body, want := range map[string]bool{"name: atlas\n": false, "checks:\n  enabled: true\n": true} {
		os.WriteFile(p, []byte(body), 0o600)
		c, err := LoadConfig(p)
		if err != nil || c.Checks.Enabled != want {
			t.Errorf("%q: %v %v", body, c.Checks.Enabled, err)
		}
	}
}

func TestChecksFeature(t *testing.T) {
	a := checksAgent(t)
	a.Sys = NewSystem()
	if f := a.inventory().Features; !slices.Contains(f, agentproto.FeatureChecks) || slices.Contains(f, agentproto.FeatureChecksOff) {
		t.Errorf("allowed: %v", f)
	}
	a.Cfg.Checks.Enabled = false
	if f := a.inventory().Features; slices.Contains(f, agentproto.FeatureChecks) || !slices.Contains(f, agentproto.FeatureChecksOff) {
		t.Errorf("not allowed: %v", f)
	}
}

func TestChecksRefuseWhatIsNotACheck(t *testing.T) {
	a := checksAgent(t)
	ok := httpCheck("http://127.0.0.1:1/")
	for name, mod := range map[string]func(*agentproto.CheckArgs){
		"type":    func(c *agentproto.CheckArgs) { c.Type = "docker" },
		"scheme":  func(c *agentproto.CheckArgs) { c.Target = "file:///etc/passwd" },
		"timeout": func(c *agentproto.CheckArgs) { c.Timeout = 3600 },
		"none":    func(c *agentproto.CheckArgs) { c.Timeout = 0 },
		"target":  func(c *agentproto.CheckArgs) { c.Target = "http://x/" + strings.Repeat("a", maxCheckTarget) },
		"headers": func(c *agentproto.CheckArgs) { c.Headers = make([]netcheck.Header, netcheck.MaxHeaders+1) },
		"body":    func(c *agentproto.CheckArgs) { c.Body = strings.Repeat("a", netcheck.MaxBody+1) },
		"size":    func(c *agentproto.CheckArgs) { c.Keyword = strings.Repeat("a", maxCheckArgs) },
	} {
		c := ok
		mod(&c)
		m := call(a, "checks.run", c)
		if m.Error == "" {
			t.Errorf("%s: accepted: %s", name, m.Data)
		} else if l10n.Translate(l10n.ES, m.Error) == m.Error {
			t.Errorf("%s: %q has no translation", name, m.Error)
		}
	}
}

// The response stays on the machine: the hub gets the verdict only.
func TestChecksReturnNoResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Inside", "hunter2")
		w.Write([]byte(`{"password":"hunter2"}`))
	}))
	defer srv.Close()
	a := checksAgent(t)
	c := httpCheck(srv.URL)
	c.JSONPath, c.JSONExpected = "password", "x"
	for _, args := range []agentproto.CheckArgs{httpCheck(srv.URL), c} {
		if m := call(a, "checks.run", args); m.Error != "" || strings.Contains(string(m.Data), "hunter2") {
			t.Errorf("%+v", m)
		}
	}
	// What the hub sent comes back in the message, but not at any length.
	c = httpCheck(srv.URL)
	c.Keyword = strings.Repeat("a", 5000)
	if r := result(t, call(a, "checks.run", c)); r.Outcome != netcheck.Fail || len(r.Message) > maxCheckText+10 {
		t.Errorf("%s, %d bytes", r.Outcome, len(r.Message))
	}
}

func TestChecksSecretsArriveAndAreNotLogged(t *testing.T) {
	var key, auth string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		key, auth = r.Header.Get("X-Api-Key"), r.Header.Get("Authorization")
	}))
	defer srv.Close()
	a := checksAgent(t)
	var log bytes.Buffer
	a.Log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c := httpCheck(srv.URL + "/inside")
	c.Headers = []netcheck.Header{{Name: "X-Api-Key", Value: "k-123", Secret: true}}
	c.Auth, c.AuthSecret = "bearer", "tok-9"
	m := call(a, "checks.run", c)
	if r := result(t, m); r.Outcome != netcheck.OK || key != "k-123" || auth != "Bearer tok-9" {
		t.Fatalf("%+v: %q %q", r, key, auth)
	}
	for _, s := range []string{"k-123", "tok-9", "/inside"} {
		if strings.Contains(log.String(), s) || strings.Contains(string(m.Data), s) {
			t.Errorf("%q left a trace: %s %s", s, log.String(), m.Data)
		}
	}
}

// Neither this machine's Docker API nor the hub's.
func TestChecksCannotReachDocker(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	own, ops, hub := checksAgent(t), checksAgent(t), checksAgent(t)
	own.Cfg.Docker.Endpoint = "tcp://" + u.Host
	ops.Cfg.Docker.Actions = "tcp://" + u.Host
	fromHub := httpCheck(srv.URL)
	fromHub.Forbidden = []string{"tcp://" + u.Host}
	for name, m := range map[string]agentproto.Message{
		"endpoint": call(own, "checks.run", httpCheck(srv.URL)),
		"actions":  call(ops, "checks.run", httpCheck(srv.URL)),
		"hub":      call(hub, "checks.run", fromHub),
	} {
		if r := result(t, m); r.Outcome != netcheck.Fail || !strings.Contains(r.Message, "Docker") {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("%d requests arrived", hits.Load())
	}
}

func TestChecksLimitConcurrency(t *testing.T) {
	var now, most atomic.Int32
	open := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		n := now.Add(1)
		defer now.Add(-1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		<-open
	}))
	defer srv.Close()
	a := checksAgent(t)
	const total = maxChecks + maxChecksQueue + 20
	var busy, done atomic.Int32
	var wg sync.WaitGroup
	for range total {
		wg.Go(func() {
			if m := call(a, "checks.run", httpCheck(srv.URL)); strings.HasPrefix(m.Error, "busy") {
				busy.Add(1)
			} else {
				done.Add(1)
			}
		})
	}
	deadline := time.Now().Add(4 * time.Second)
	for (now.Load() < maxChecks || busy.Load() == 0) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	close(open)
	wg.Wait()
	if most.Load() != maxChecks || busy.Load() < 20 || done.Load() < maxChecks {
		t.Errorf("%d at once, %d done, %d refused of %d", most.Load(), done.Load(), busy.Load(), total)
	}
	// Every slot came back.
	if m := call(a, "checks.run", httpCheck(srv.URL)); m.Error != "" {
		t.Error(m.Error)
	}
}

func TestChecksStopWithTheSession(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	a := checksAgent(t)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	c := httpCheck("http://" + ln.Addr().String())
	c.Timeout = 60
	m := agentproto.Msg("cmd", c)
	m.ID, m.Name = "1", "checks.run"
	start := time.Now()
	a.Handle(ctx, m, func(agentproto.Message) {})
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("went on for %v", d)
	}
}

func TestChecksLimitHeaders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Large", strings.Repeat("a", maxCheckHeaders+10<<10))
	}))
	defer srv.Close()
	if r := result(t, call(checksAgent(t), "checks.run", httpCheck(srv.URL))); r.Outcome != netcheck.Fail {
		t.Errorf("%+v", r)
	}
}
