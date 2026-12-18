package uptime

import (
	"context"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func httpCfg(url string) Config {
	c := Config{Name: "t", Type: "http", Target: url}
	c.ApplyDefaults()
	return c
}

func probe(t *testing.T, cfg Config) Observation {
	t.Helper()
	return NewChecker(nil).Probe(context.Background(), cfg)
}

func TestHTTPKeyword(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("<html><title>Jellyfin</title></html>"))
	}))
	defer srv.Close()
	cfg := httpCfg(srv.URL)
	cfg.Keyword = "jellyfin"
	if o := probe(t, cfg); o.Outcome != OutcomeOK {
		t.Fatalf("present keyword: %+v", o)
	}
	cfg.Keyword = "Sonarr"
	if o := probe(t, cfg); o.Outcome != OutcomeFail || !strings.Contains(o.Message, "Sonarr") {
		t.Fatalf("missing keyword: %+v", o)
	}
	cfg.Keyword, cfg.KeywordMode = "Jellyfin", "absent"
	if o := probe(t, cfg); o.Outcome != OutcomeFail {
		t.Fatalf("absent mode: %+v", o)
	}
}

func TestHTTPLoginPortalIsNotSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<html><head><title>Login - Authelia</title></head><body><form><input type="password"></form></body></html>`))
	}))
	defer srv.Close()
	o := probe(t, httpCfg(srv.URL))
	if o.Outcome != OutcomeFail || !strings.Contains(o.Message, "Authelia") {
		t.Fatalf("proxy login page must fail: %+v", o)
	}
	cfg := httpCfg(srv.URL)
	cfg.AllowLoginPage = true
	if o := probe(t, cfg); o.Outcome != OutcomeOK {
		t.Fatalf("allowed login page: %+v", o)
	}
}

// A route with AuthEnabled in Cosmos sends to Cosmos's login on the same
// host: that is the login wall, not the app. With allowLoginPage it passes
// but says it can't see the app.
func TestHTTPCosmosLoginIsTheLoginWall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/cosmos-ui/") {
			http.Redirect(w, r, "/cosmos-ui/loginurl?redirect=%2F", http.StatusFound)
			return
		}
		w.Write([]byte(`<html><head><title>Cosmos</title></head><body><div id="root"></div></body></html>`))
	}))
	defer srv.Close()
	if o := probe(t, httpCfg(srv.URL)); o.Outcome != OutcomeFail || !strings.Contains(o.Message, "Cosmos") {
		t.Fatalf("Cosmos login must fail: %+v", o)
	}
	cfg := httpCfg(srv.URL)
	cfg.AllowLoginPage = true
	if o := probe(t, cfg); o.Outcome != OutcomeOK || !strings.Contains(o.Message, "no se ve si la app responde") {
		t.Fatalf("allowed login page must say it doesn't see the app: %+v", o)
	}
}

func TestHTTPForeignRedirectFails(t *testing.T) {
	sso := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("sign in")) }))
	defer sso.Close()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(sso.URL, "127.0.0.1", "localhost", 1)+"/login", http.StatusFound)
	}))
	defer app.Close()
	if o := probe(t, httpCfg(app.URL)); o.Outcome != OutcomeFail || !strings.Contains(o.Message, "Redirige") {
		t.Fatalf("redirect to another host: %+v", o)
	}
}

func TestHTTPStatusAndDegraded(t *testing.T) {
	code := 503
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code) }))
	defer srv.Close()
	if o := probe(t, httpCfg(srv.URL)); o.Outcome != OutcomeDegraded {
		t.Fatalf("503 should be degraded by default: %+v", o)
	}
	code = 500
	if o := probe(t, httpCfg(srv.URL)); o.Outcome != OutcomeFail {
		t.Fatalf("500: %+v", o)
	}
	code = 200
	if o := probe(t, httpCfg(srv.URL)); o.Outcome != OutcomeOK || o.LatencyMs == nil {
		t.Fatalf("200: %+v", o)
	}
}

func TestHTTPJSONPath(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":{"checks":[{"status":"pass"},{"status":"fail"}]}}`))
	}))
	defer srv.Close()
	cfg := httpCfg(srv.URL)
	cfg.JSONPath, cfg.JSONExpected = "$.data.checks[0].status", "pass"
	if o := probe(t, cfg); o.Outcome != OutcomeOK {
		t.Fatalf("json ok: %+v", o)
	}
	cfg.JSONPath = "data.checks[1].status"
	if o := probe(t, cfg); o.Outcome != OutcomeFail {
		t.Fatalf("json mismatch: %+v", o)
	}
}

func TestConnectionRefusedIsNetError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	o := probe(t, httpCfg(url))
	if o.Outcome != OutcomeFail || !o.NetError {
		t.Fatalf("refused: %+v", o)
	}
}

func TestStatusRanges(t *testing.T) {
	if !statusMatches("200-299,301", 301) || statusMatches("200-299", 302) || !statusMatches("bogus", 204) {
		t.Fatal("statusMatches")
	}
}

// The answers seen for routes published by Cosmos.
func TestHTTPCosmosRouteShapes(t *testing.T) {
	// Cosmos itself, on the parent domain: the OpenID step, then its login
	// (or, in a second variant, its bare /cosmos-ui/ page).
	cosmos := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/cosmos-ui/openid" && r.URL.Query().Get("client_id") == "__route_radarr":
			http.Redirect(w, r, "/cosmos-ui/", http.StatusFound)
		case r.URL.Path == "/cosmos-ui/openid":
			http.Redirect(w, r, "/cosmos-ui/loginurl?redirect=%2Fcosmos-ui%2Fopenid", http.StatusFound)
		default:
			w.Write([]byte(`<html><head><title>Cosmos</title></head><body><div id="root"></div></body></html>`))
		}
	}))
	defer cosmos.Close()
	parent := strings.Replace(cosmos.URL, "127.0.0.1", "localhost", 1) // another host than the route's
	route := func(client string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, parent+"/cosmos-ui/openid?response_type=code&client_id=__route_"+client+"&redirect_uri=x&scope=openid", http.StatusFound)
		}))
	}
	cosmosCfg := func(u string, allow bool) Config {
		cfg := httpCfg(u)
		cfg.AllowLoginPage, cfg.ExpectedStatus = allow, "200-499"
		return cfg
	}
	for _, client := range []string{"sonarr", "radarr"} {
		srv := route(client)
		if o := probe(t, cosmosCfg(srv.URL, true)); o.Outcome != OutcomeOK || !strings.Contains(o.Message, "inicio de sesión") {
			t.Errorf("%s, allowLoginPage: the login wall passes and says so: %+v", client, o)
		}
		if o := probe(t, cosmosCfg(srv.URL, false)); o.Outcome != OutcomeFail || !strings.Contains(o.Message, "Cosmos") {
			t.Errorf("%s, no allowLoginPage: Cosmos's login is a failure: %+v", client, o)
		}
		srv.Close()
	}

	// A route whose app Cosmos can't reach: 307 to its own /cosmos-ui/ on the
	// same host, then 200 (stt) or 400 (WatchYourLAN). Down, even with
	// allowLoginPage and 200-499.
	for _, code := range []int{200, 400} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/cosmos-ui/" {
				w.WriteHeader(code)
				w.Write([]byte(`<html><title>Cosmos</title></html>`))
				return
			}
			http.Redirect(w, r, "/cosmos-ui/", http.StatusTemporaryRedirect)
		}))
		for _, allow := range []bool{true, false} {
			if o := probe(t, cosmosCfg(srv.URL, allow)); o.Outcome != OutcomeFail || !strings.Contains(o.Message, "/cosmos-ui/") {
				t.Errorf("/cosmos-ui/ answering %d (allowLoginPage %v) must be down: %+v", code, allow, o)
			}
		}
		srv.Close()
	}

	// The checks without allowLoginPage that are up today stay up.
	ok := map[string]http.HandlerFunc{
		"homeassistant": func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`<html><title>Home Assistant</title></html>`))
		},
		"mcp-searxng": func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) },
		"git": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/user/login" {
				http.Redirect(w, r, "/user/login", http.StatusSeeOther)
				return
			}
			w.Write([]byte(`<html><title>Iniciar sesión - Forgejo</title><form action="/user/login" method="post"><a href="/user/oauth2/github">GitHub</a></form></html>`))
		},
	}
	for name, h := range ok {
		srv := httptest.NewServer(h)
		if o := probe(t, cosmosCfg(srv.URL, false)); o.Outcome != OutcomeOK {
			t.Errorf("%s must stay up: %+v", name, o)
		}
		srv.Close()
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
