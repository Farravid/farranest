package proxycheck

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/uptime"
)

// fakeProxy answers 403 for any "METHOD path-prefix" in deny, 404 for POSTs and
// the ghost resources, and 200 for the rest.
func fakeProxy(t *testing.T, deny ...string) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, d := range deny {
			if r.Method+" "+r.URL.Path == d || strings.HasPrefix(r.Method+" "+r.URL.Path, d) {
				http.Error(w, "<h1>403 Forbidden</h1>Request forbidden by administrative rules.", 403)
				return
			}
		}
		switch {
		case r.URL.Path == "/containers/json":
			w.Write([]byte(`[{"Id":"abc123"}]`))
		case strings.Contains(r.URL.Path, ghost) || r.URL.Path == "/containers/create":
			http.Error(w, `{"message":"No such container"}`, 404)
		default:
			w.Write([]byte(`[]`))
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func eps(read, ops string) Endpoints {
	f := func(s string) func() string {
		if s == "" {
			return nil
		}
		return func() string { return "tcp://" + strings.TrimPrefix(s, "http://") }
	}
	return Endpoints{Read: f(read), Ops: f(ops)}
}

func TestAllAllowed(t *testing.T) {
	p := fakeProxy(t)
	o := Observe(context.Background(), eps(p.URL, p.URL))
	if o.Outcome != uptime.OutcomeOK {
		t.Fatalf("outcome %v: %s", o.Outcome, o.Message)
	}
}

func TestLogsDenied(t *testing.T) {
	p := fakeProxy(t, "GET /containers/abc123/logs")
	o := Observe(context.Background(), eps(p.URL, ""))
	if o.Outcome != uptime.OutcomeFail || !strings.Contains(o.Message, "GET /containers/{id}/logs") || !strings.Contains(o.Message, "read proxy") {
		t.Fatalf("%v: %s", o.Outcome, o.Message)
	}
}

func TestOpsRestartDenied(t *testing.T) {
	p := fakeProxy(t, "POST /containers/"+ghost+"/restart")
	o := Observe(context.Background(), eps("", p.URL))
	if o.Outcome != uptime.OutcomeFail || !strings.Contains(o.Message, "POST /containers/"+ghost+"/restart") {
		t.Fatalf("%v: %s", o.Outcome, o.Message)
	}
}

func TestOpsRestart404IsAllowed(t *testing.T) {
	p := fakeProxy(t) // answers 404 for the ghost container
	o := Observe(context.Background(), eps("", p.URL))
	if o.Outcome != uptime.OutcomeOK {
		t.Fatalf("%v: %s", o.Outcome, o.Message)
	}
}

func TestNetworkErrorIsNotDenial(t *testing.T) {
	p := fakeProxy(t)
	addr := p.URL
	p.Close()
	o := Observe(context.Background(), eps(addr, addr))
	if o.Outcome != uptime.OutcomeInconclusive {
		t.Fatalf("%v: %s", o.Outcome, o.Message)
	}
}

func TestNothingConfigured(t *testing.T) {
	if Configured(Endpoints{Read: func() string { return "unix:///var/run/docker.sock" }}) {
		t.Fatal("a unix socket has no proxy to probe")
	}
}

func pruneEps(u string) Endpoints {
	return Endpoints{Prune: func() string { return "tcp://" + strings.TrimPrefix(u, "http://") }}
}

// S13: the prune proxy that only prunes passes; one that also lets an image be
// tagged (tecnativa's IMAGES=1, the compose before 1.0) fails as too open.
func TestPruneProxyMustOnlyPrune(t *testing.T) {
	ok := fakeProxy(t, "POST /images/"+ghost)
	if o := Observe(context.Background(), pruneEps(ok.URL)); o.Outcome != uptime.OutcomeOK {
		t.Fatalf("restricted: %v %s", o.Outcome, o.Message)
	}
	open := fakeProxy(t)
	o := Observe(context.Background(), pruneEps(open.URL))
	if o.Outcome != uptime.OutcomeFail || o.Kind != "proxy_open" || !strings.Contains(o.Message, "POST /images/{name}/tag") {
		t.Fatalf("too open: %v %s %s", o.Outcome, o.Kind, o.Message)
	}
	denied := fakeProxy(t, "POST /images/")
	if o := Observe(context.Background(), pruneEps(denied.URL)); o.Outcome != uptime.OutcomeFail || o.Kind != "proxy_denied" || !strings.Contains(o.Message, "POST /images/prune") {
		t.Fatalf("prune denied: %v %s %s", o.Outcome, o.Kind, o.Message)
	}
}

// The probe must not start a prune: with the containerd store even one that
// matches no image drops the leases of the pulls in progress. Docker rejects a
// filter that is not JSON before it prunes.
func TestPruneProbeNeverPrunes(t *testing.T) {
	probed := false
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/images/prune" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		probed = true
		if f := r.URL.Query().Get("filters"); f == "" || json.Valid([]byte(f)) {
			t.Errorf("the probe would prune: filters=%q", f)
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer p.Close()
	if o := Observe(context.Background(), pruneEps(p.URL)); o.Outcome != uptime.OutcomeOK || !probed {
		t.Fatalf("%v %s (probed %v)", o.Outcome, o.Message, probed)
	}
}
