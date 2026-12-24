package uptime

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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

func TestHTTPForeignRedirectFails(t *testing.T) {
	sso := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("sign in")) }))
	defer sso.Close()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(sso.URL, "127.0.0.1", "localhost", 1)+"/login", http.StatusFound)
	}))
	defer app.Close()
	if o := probe(t, httpCfg(app.URL)); o.Outcome != OutcomeFail || !strings.Contains(o.Message, "Redirects") {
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

// The certificate's own dates: the house review compares its age with its life.
func TestHTTPCertificateDates(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	cfg := httpCfg(srv.URL)
	cfg.IgnoreTLS = true
	o, cert := probe(t, cfg), srv.Certificate()
	if o.CertIssuedAt == nil || o.CertExpiresAt == nil || !o.CertIssuedAt.Equal(cert.NotBefore) || !o.CertExpiresAt.Equal(cert.NotAfter) {
		t.Fatalf("%v %v", o.CertIssuedAt, o.CertExpiresAt)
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

func TestHTTPChecksThatStayUp(t *testing.T) {
	cfgFor := func(u string) Config {
		cfg := httpCfg(u)
		cfg.ExpectedStatus = "200-499"
		return cfg
	}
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
			w.Write([]byte(`<html><title>Sign in - Forgejo</title><form action="/user/login" method="post"><a href="/user/oauth2/github">GitHub</a></form></html>`))
		},
	}
	for name, h := range ok {
		srv := httptest.NewServer(h)
		if o := probe(t, cfgFor(srv.URL)); o.Outcome != OutcomeOK {
			t.Errorf("%s must stay up: %+v", name, o)
		}
		srv.Close()
	}
}
