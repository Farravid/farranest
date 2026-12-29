package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

const npmSecret = "correct-horse-battery-staple"

// fakeNPM is NPM's API: POST /api/tokens hands out tokens[logins], and
// GET /api/nginx/proxy-hosts only accepts the token in force.
type fakeNPM struct {
	t       *testing.T
	logins  atomic.Int32
	current atomic.Value // token proxy-hosts accepts
}

func (f *fakeNPM) token(n int32) string { return "npm-fixture-token-" + string(rune('0'+n)) }

func (f *fakeNPM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/tokens":
		var in struct{ Identity, Secret string }
		json.NewDecoder(r.Body).Decode(&in)
		if r.Method != http.MethodPost || in.Identity != "admin@example.com" || in.Secret != npmSecret {
			// A hostile server could echo the credentials back.
			http.Error(w, `{"error":{"message":"Invalid password for `+in.Secret+`"}}`, http.StatusUnauthorized)
			return
		}
		n := f.logins.Add(1)
		f.current.Store(f.token(n))
		writeJSON(w, map[string]string{"token": f.token(n), "expires": "2030-01-01T00:00:00.000Z"})
	case "/api/nginx/proxy-hosts":
		if r.Header.Get("Authorization") != "Bearer "+f.current.Load().(string) {
			http.Error(w, `{"error":{"message":"Token has expired"}}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(readFixture(f.t, NPM, "proxy-hosts.json"))
	default:
		http.NotFound(w, r)
	}
}

func newFakeNPM(t *testing.T) *fakeNPM {
	f := &fakeNPM{t: t}
	f.current.Store("")
	return f
}

var npmConf = Conf{Kind: NPM, Endpoint: "http://npm.home.arpa:81", User: "admin@example.com", Secret: npmSecret}

func init() {
	contractCases = append(contractCases, contractCase{
		kind: NPM, name: "proxy hosts",
		conf: npmConf,
		deps: func(t *testing.T) Deps { return Deps{HTTP: proxyHandlerClient(newFakeNPM(t))} },
		want: []Route{
			{Host: "app.example.com", Scheme: "https", Upstream: "https://192.0.2.11:8443", Protected: true, Login: "Authelia"},
			{Host: "kb.home.arpa", Scheme: "http", Upstream: "http://192.0.2.10:80"},
			{Host: "papeles.home.arpa", Scheme: "https", Upstream: "http://paperless:8000", Protected: true},
			{Host: "photos.example.com", Scheme: "https", Upstream: "http://192.0.2.13:80", Protected: true, Login: "Authelia"},
			{Host: "wiki.home.arpa", Scheme: "http", Upstream: "http://192.0.2.10:80"},
		},
	})
}

func TestNPM2FAIsAnError(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"requires_2fa": true, "challenge_token": "c"})
	})
	src, _ := New(npmConf, Deps{HTTP: proxyHandlerClient(h)})
	if got, err := src.Routes(context.Background()); err == nil || got != nil {
		t.Fatalf("got %v, %v; want nil routes and an error", got, err)
	}
}

// The secret and the token must reach neither the logs nor any error, even
// when the server echoes the credentials back.
func TestNPMSecretNeverLogged(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })

	var errs []error
	f := newFakeNPM(t)
	src, _ := New(npmConf, Deps{HTTP: proxyHandlerClient(f)})
	_, err := src.Routes(context.Background())
	errs = append(errs, err)

	bad := npmConf
	bad.Secret = npmSecret + "-wrong"
	badSrc, _ := New(bad, Deps{HTTP: proxyHandlerClient(f)})
	_, err = badSrc.Routes(context.Background())
	if err == nil {
		t.Fatal("wrong secret must fail")
	}
	errs = append(errs, err)

	secrets := []string{npmSecret, bad.Secret, f.token(1), f.token(2)}
	for _, s := range secrets {
		if strings.Contains(logs.String(), s) {
			t.Errorf("logs contain %q: %s", s, logs.String())
		}
		for _, e := range errs {
			if e != nil && strings.Contains(e.Error(), s) {
				t.Errorf("error contains %q: %v", s, e)
			}
		}
	}
}
