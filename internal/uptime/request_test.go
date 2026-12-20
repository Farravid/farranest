package uptime

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// fakeSeal stands in for the settings' Box: reversible, and visibly not plain.
func fakeSeal(plain string) (string, error) { return "v1:" + reverseString(plain), nil }

func fieldSeal(_, plain string) (string, error) { return fakeSeal(plain) }

func fieldReveal(_, sealed string) string { return fakeReveal(sealed) }

func fakeReveal(sealed string) string {
	if !strings.HasPrefix(sealed, "v1:") {
		return ""
	}
	return reverseString(strings.TrimPrefix(sealed, "v1:"))
}

func reverseString(s string) string {
	r := []rune(s)
	for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
		r[i], r[j] = r[j], r[i]
	}
	return string(r)
}

type seen struct {
	method, body, auth, apiKey, lang, ctype, host string
}

func echoServer(t *testing.T, got *seen) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		*got = seen{r.Method, string(b), r.Header.Get("Authorization"), r.Header.Get("X-Api-Key"), r.Header.Get("Accept-Language"), r.Header.Get("Content-Type"), r.Host}
		w.Write([]byte(`{"status":"ok"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestHTTPSendsMethodHeadersBodyAndAuth(t *testing.T) {
	var got seen
	srv := echoServer(t, &got)
	c := NewChecker(nil)
	c.Reveal = fieldReveal
	key, _ := fakeSeal("k-123")
	pass, _ := fakeSeal("hunter2")
	tok, _ := fakeSeal("tok-9")

	cfg := Config{Type: "http", Target: srv.URL + "/hook", Method: "POST", Body: `{"ping":1}`, Timeout: 5,
		Headers: []HTTPHeader{{Name: "X-Api-Key", Value: key, Secret: true}, {Name: "Accept-Language", Value: "es"}, {Name: "Host", Value: "api.example.com"}},
		Auth:    "basic", AuthUser: "ops", AuthSecret: pass}
	cfg.ApplyDefaults()
	o := c.HTTP(context.Background(), cfg)
	if o.Outcome != OutcomeOK {
		t.Fatalf("got %s %q", o.Outcome, o.Message)
	}
	req, _ := http.NewRequest("GET", "/", nil)
	req.SetBasicAuth("ops", "hunter2")
	want := seen{"POST", `{"ping":1}`, req.Header.Get("Authorization"), "k-123", "es", "application/json", "api.example.com"}
	if got != want {
		t.Fatalf("server saw %+v\nwant %+v", got, want)
	}

	cfg.Method, cfg.Body, cfg.Headers, cfg.Auth, cfg.AuthUser, cfg.AuthSecret = "DELETE", "", nil, "bearer", "", tok
	o = c.HTTP(context.Background(), cfg)
	if o.Outcome != OutcomeOK || got.method != "DELETE" || got.auth != "Bearer tok-9" || got.body != "" {
		t.Fatalf("bearer: %s %+v", o.Outcome, got)
	}
}

func TestHTTPSecretThatCantBeOpenedIsUnknown(t *testing.T) {
	var got seen
	srv := echoServer(t, &got)
	c := NewChecker(nil)
	c.Reveal = func(string, string) string { return "" } // FARRANEST_SECRET_KEY changed
	cfg := Config{Type: "http", Target: srv.URL, Timeout: 5, Auth: "bearer", AuthSecret: "v1:xxx"}
	cfg.ApplyDefaults()
	o := c.HTTP(context.Background(), cfg)
	if o.Outcome != OutcomeInconclusive || !strings.Contains(o.Message, "can't be decrypted") {
		t.Fatalf("got %s %q", o.Outcome, o.Message)
	}
	if got.method != "" {
		t.Fatal("the request went out without its credentials")
	}
}

// A redirect to another site must not carry the secret headers along.
func TestHTTPRedirectDropsSecretHeadersOffSite(t *testing.T) {
	var got seen
	other := echoServer(t, &got)
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/same" {
			http.Redirect(w, r, "/landed", http.StatusFound)
			return
		}
		if r.URL.Path == "/landed" {
			got.apiKey = r.Header.Get("X-Api-Key")
			return
		}
		http.Redirect(w, r, strings.Replace(other.URL, "127.0.0.1", "localhost", 1)+"/x", http.StatusFound)
	}))
	t.Cleanup(first.Close)
	c := NewChecker(nil)
	c.Reveal = fieldReveal
	key, _ := fakeSeal("k-123")
	cfg := Config{Type: "http", Target: first.URL + "/away", Timeout: 5, AllowLoginPage: true,
		Headers: []HTTPHeader{{Name: "X-Api-Key", Value: key, Secret: true}, {Name: "Accept-Language", Value: "es"}}}
	cfg.ApplyDefaults()
	c.HTTP(context.Background(), cfg)
	if got.method == "" || got.apiKey != "" || got.lang != "es" {
		t.Fatalf("other site saw %+v", got)
	}
	got = seen{}
	cfg.Target = first.URL + "/same"
	c.HTTP(context.Background(), cfg)
	if got.apiKey != "k-123" {
		t.Fatalf("same site lost the header: %+v", got)
	}
}

func TestRequestValidation(t *testing.T) {
	base := Config{Name: "api", Type: "http", Target: "https://api.example.com/"}
	for name, mod := range map[string]func(*Config){
		"invalid_method":       func(c *Config) { c.Method = "CONNECT" },
		"invalid_header":       func(c *Config) { c.Headers = []HTTPHeader{{Name: "Bad Name", Value: "x"}} },
		"body_too_large":       func(c *Config) { c.Method, c.Body = "POST", strings.Repeat("a", maxBody+1) },
		"invalid_auth":         func(c *Config) { c.Auth = "basic" },
		"auth_secret_required": func(c *Config) { c.Auth = "bearer" },
	} {
		c := base
		mod(&c)
		c.ApplyDefaults()
		if err := c.Validate(); err == nil || err.Error() != name {
			t.Errorf("%s: got %v", name, err)
		}
	}
	c := base
	c.Method = "post"
	c.ApplyDefaults()
	if err := c.Validate(); err != nil || c.Method != "POST" {
		t.Fatalf("lower-case method: %v %q", err, c.Method)
	}
	// Changing the type drops the request, secrets included.
	c = base
	c.Auth, c.AuthUser, c.AuthSecret, c.Headers = "basic", "u", "v1:x", []HTTPHeader{{Name: "X-Api-Key", Value: "v1:y", Secret: true}}
	c.Type, c.Target = "tcp", "api.example.com:443"
	c.ApplyDefaults()
	if c.HasSecrets() || c.Auth != "" {
		t.Fatalf("tcp kept the request: %+v", c)
	}
}

func TestSealSecretsKeepsBlankAndRefusesNewOrigin(t *testing.T) {
	prev := Config{Type: "http", Target: "https://api.example.com/a", Auth: "basic", AuthUser: "u", AuthSecret: "v1:ssap",
		Headers: []HTTPHeader{{Name: "X-Api-Key", Value: "v1:yek", Secret: true}}}

	// An edit sends the redacted view back: secrets blank, kept.
	next := prev.redacted()
	next.Target = "https://api.example.com/b"
	if err := sealSecrets(&next, &prev, fieldSeal); err != nil || next.AuthSecret != "v1:ssap" || next.Headers[0].Value != "v1:yek" {
		t.Fatalf("keep: %v %+v", err, next)
	}
	// A new value is sealed.
	next = prev.redacted()
	next.AuthSecret, next.Headers[0].Value = "new", "new-key"
	if err := sealSecrets(&next, &prev, fieldSeal); err != nil || next.AuthSecret != "v1:wen" || next.Headers[0].Value != "v1:yek-wen" {
		t.Fatalf("replace: %v %+v", err, next)
	}
	// Another server needs the secrets typed again.
	next = prev.redacted()
	next.Target = "http://api.example.com/a"
	if err := sealSecrets(&next, &prev, fieldSeal); !errors.Is(err, errSecretNeeded) {
		t.Fatalf("new origin: %v", err)
	}
	next = prev.redacted()
	next.Target, next.AuthSecret, next.Headers[0].Value = "https://other.example.com/", "p2", "k2"
	if err := sealSecrets(&next, &prev, fieldSeal); err != nil {
		t.Fatalf("new origin with new secrets: %v", err)
	}
	// Switching to bearer does not reuse the basic password as a token.
	next = prev.redacted()
	next.Auth = "bearer"
	sealSecrets(&next, &prev, fieldSeal)
	next.ApplyDefaults()
	next.Name = "api"
	if err := next.Validate(); err == nil || err.Error() != "auth_secret_required" {
		t.Fatalf("basic → bearer: %v %+v", err, next)
	}
}

// Through the engine: the database holds sealed values only, the view never
// returns them, and saving the view back keeps them.
func TestEngineStoresSecretsSealed(t *testing.T) {
	te := newTestEngine(t)
	te.Seal = fieldSeal
	ctx := context.Background()
	v, err := te.Create(ctx, Config{Name: "api", Type: "http", Target: "https://api.example.com/", Auth: "bearer", AuthSecret: "tok-9",
		Headers: []HTTPHeader{{Name: "X-Api-Key", Value: "k-123", Secret: true}, {Name: "Accept", Value: "application/json"}}})
	if err != nil {
		t.Fatal(err)
	}
	stored := func() string {
		var s string
		if err := te.DB.QueryRow(`SELECT config FROM monitors WHERE id=?`, v.ID).Scan(&s); err != nil && err != sql.ErrNoRows {
			t.Fatal(err)
		}
		return s
	}
	if s := stored(); strings.Contains(s, "tok-9") || strings.Contains(s, "k-123") || !strings.Contains(s, "v1:9-kot") {
		t.Fatalf("stored config: %s", s)
	}
	b, _ := json.Marshal(v)
	if strings.Contains(string(b), "tok-9") || strings.Contains(string(b), "v1:") || !v.HasAuthSecret {
		t.Fatalf("view: %s", b)
	}
	view, _ := te.View(v.ID)
	view.Config.Name = "api renamed"
	if _, err := te.Update(ctx, view.Config); err != nil {
		t.Fatal(err)
	}
	cfg, _, _ := te.Snapshot(v.ID)
	if fakeReveal(cfg.AuthSecret) != "tok-9" || fakeReveal(cfg.Headers[0].Value) != "k-123" || cfg.Name != "api renamed" {
		t.Fatalf("after saving the view: %+v", cfg)
	}

	// A partial update decoded on top of a snapshot leaves the running monitor alone.
	snap, _, _ := te.Snapshot(v.ID)
	json.Unmarshal([]byte(`{"headers":[{"name":"X-Other","value":"","secret":false}]}`), &snap)
	if cfg, _, _ := te.Snapshot(v.ID); cfg.Headers[0].Name != "X-Api-Key" {
		t.Fatalf("snapshot aliases the running config: %+v", cfg.Headers)
	}

	te.Seal = nil
	if _, err := te.Create(ctx, Config{Name: "x", Type: "http", Target: "https://x.example.com/", Auth: "bearer", AuthSecret: "t"}); err == nil {
		t.Fatal("stored a secret without sealing it")
	}
}

// GET and HEAD send no body, even if one was saved.
func TestHTTPNoBodyWithGetOrHead(t *testing.T) {
	var got seen
	srv := echoServer(t, &got)
	c := NewChecker(nil)
	for _, m := range []string{"", "HEAD"} {
		cfg := Config{Type: "http", Target: srv.URL, Timeout: 5, Method: m, Body: `{"ping":1}`}
		cfg.ApplyDefaults()
		if cfg.Body != "" {
			t.Fatalf("%q: body kept: %q", m, cfg.Body)
		}
		cfg.Body = `{"ping":1}`
		got = seen{}
		c.HTTP(context.Background(), cfg)
		if got.method == "" || got.body != "" || got.ctype != "" {
			t.Fatalf("%q: server saw %+v", m, got)
		}
	}
}

// A redirect to http or to another port of the same host drops every secret.
func TestHTTPRedirectToOtherSchemeOrPortDropsSecrets(t *testing.T) {
	var got seen
	plain := echoServer(t, &got)
	redirect := func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, plain.URL+"/x", http.StatusFound) }
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(redirect))
	t.Cleanup(tlsSrv.Close)
	httpSrv := httptest.NewServer(http.HandlerFunc(redirect))
	t.Cleanup(httpSrv.Close)

	c := NewChecker(nil)
	c.Reveal = fieldReveal
	key, _ := fakeSeal("k-123")
	tok, _ := fakeSeal("tok-9")
	for _, start := range []string{tlsSrv.URL, httpSrv.URL} {
		cfg := Config{Type: "http", Target: start, Timeout: 5, IgnoreTLS: true, AllowLoginPage: true, Auth: "bearer", AuthSecret: tok,
			Headers: []HTTPHeader{{Name: "X-Api-Key", Value: key, Secret: true}, {Name: "Accept-Language", Value: "es"}}}
		cfg.ApplyDefaults()
		got = seen{}
		c.HTTP(context.Background(), cfg)
		if got.method == "" || got.auth != "" || got.apiKey != "" || got.lang != "es" {
			t.Fatalf("from %s the redirect carried %+v", start, got)
		}
	}
	u := func(s string) *url.URL { p, _ := url.Parse(s); return p }
	if !sameOrigin(u("https://a.example.com/x"), u("HTTPS://A.example.com:443/y")) || sameOrigin(u("https://a.example.com/"), u("http://a.example.com/")) {
		t.Fatal("sameOrigin")
	}
}

func TestSealSecretsHostHeaderIsOrigin(t *testing.T) {
	prev := Config{Type: "http", Target: "https://proxy.example.com/", Auth: "bearer", AuthSecret: "v1:kot",
		Headers: []HTTPHeader{{Name: "Host", Value: "app.example.com"}}}
	for name, hs := range map[string][]HTTPHeader{
		"changed": {{Name: "Host", Value: "admin.example.com"}},
		"removed": nil,
	} {
		next := prev.redacted()
		next.Headers = hs
		if err := sealSecrets(&next, &prev, fieldSeal); !errors.Is(err, errSecretNeeded) {
			t.Errorf("%s: %v", name, err)
		}
	}
	added := prev.redacted()
	prev.Headers = nil
	if err := sealSecrets(&added, &prev, fieldSeal); !errors.Is(err, errSecretNeeded) {
		t.Errorf("added: %v", err)
	}
	// The same Host, written differently, is the same service.
	prev.Headers = []HTTPHeader{{Name: "Host", Value: "app.example.com"}}
	same := prev.redacted()
	same.Headers = []HTTPHeader{{Name: "host", Value: " App.example.com"}}
	if err := sealSecrets(&same, &prev, fieldSeal); err != nil {
		t.Errorf("same: %v", err)
	}

	// A PATCH decoded on top of a basic monitor brings the sealed password.
	basic := Config{Name: "api", Type: "http", Target: "https://api.example.com/", Auth: "basic", AuthUser: "u", AuthSecret: "v1:ssap"}
	next := basic
	next.Auth = "bearer"
	sealSecrets(&next, &basic, fieldSeal)
	next.ApplyDefaults()
	if err := next.Validate(); err == nil || err.Error() != "auth_secret_required" {
		t.Fatalf("basic → bearer: %v %+v", err, next)
	}
}

func TestSnapshotDoesNotShareSlices(t *testing.T) {
	te := newTestEngine(t)
	v, err := te.Create(context.Background(), Config{Name: "web", Type: "http", Target: "https://web.example.com/", Tags: []string{"lan"}, DegradedCodes: []int{429}})
	if err != nil {
		t.Fatal(err)
	}
	snap, _, _ := te.Snapshot(v.ID)
	json.Unmarshal([]byte(`{"tags":["wan"],"degradedCodes":[500]}`), &snap)
	if cfg, _, _ := te.Snapshot(v.ID); !slices.Equal(cfg.Tags, []string{"lan"}) || !slices.Equal(cfg.DegradedCodes, []int{429}) {
		t.Fatalf("snapshot aliases the running config: %v %v", cfg.Tags, cfg.DegradedCodes)
	}
}
