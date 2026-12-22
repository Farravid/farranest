package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// proxyHandlerClient sends every request to h in-process, whatever the host.
func proxyHandlerClient(h http.Handler) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Result(), nil
	})}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func readFixture(t *testing.T, kind Kind, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", string(kind), name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// traefikHandler serves the fixtures like Traefik's API: JSON arrays with
// page/per_page and X-Next-Page (1 on the last page). maxPer caps per_page.
func traefikHandler(t *testing.T, maxPer int) http.Handler {
	files := map[string]string{
		"/api/http/routers":     "routers.json",
		"/api/http/services":    "services.json",
		"/api/http/middlewares": "middlewares.json",
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		var all []any
		if err := jsonUnmarshal(readFixture(t, TraefikAPI, name), &all); err != nil {
			t.Error(err)
		}
		per, page := 100, 1
		if v, err := strconv.Atoi(r.URL.Query().Get("per_page")); err == nil {
			per = v
		}
		if v, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil {
			page = v
		}
		per = min(per, maxPer)
		start := min((page-1)*per, len(all))
		end := min(start+per, len(all))
		next := 1
		if page*per < len(all) {
			next = page + 1
		}
		w.Header().Set("X-Next-Page", strconv.Itoa(next))
		writeJSON(w, all[start:end])
	})
}

var traefikConf = Conf{Kind: TraefikAPI, Endpoint: "http://traefik.home.arpa:8080/"}

func init() {
	contractCases = append(contractCases, contractCase{
		kind: TraefikAPI, name: "docker, file and internal routers",
		conf: traefikConf,
		deps: func(t *testing.T) Deps { return Deps{HTTP: proxyHandlerClient(traefikHandler(t, 100))} },
		want: []Route{
			{Host: "cine.home.arpa", Scheme: "https", Upstream: "http://172.18.0.6:8096", Container: "jellyfin"},
			{Host: "grafana.apps.home.arpa", Scheme: "https", Upstream: "http://172.18.0.5:3000", Protected: true, Login: "Authelia", Container: "grafana"},
			{Host: "jellyfin.home.arpa", Scheme: "https", Upstream: "http://172.18.0.6:8096", Container: "jellyfin"},
			{Host: "orphan.home.arpa", Scheme: "http"},
			{Host: "wiki.home.arpa", Scheme: "http", Upstream: "http://192.0.2.20:8080"},
		},
	})
}

func TestTraefikAPIPagination(t *testing.T) {
	src, err := New(traefikConf, Deps{HTTP: proxyHandlerClient(traefikHandler(t, 2))})
	if err != nil {
		t.Fatal(err)
	}
	got, err := src.Routes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 {
		t.Fatalf("got %d routes over 2-item pages, want 5: %+v", len(got), got)
	}
}

func TestTraefikAPIDown(t *testing.T) {
	for name, h := range map[string]http.Handler{
		"500": http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "boom", 500) }),
		// routers fine, middlewares broken: still no partial list
		"partial": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/http/middlewares" {
				http.Error(w, "boom", 500)
				return
			}
			traefikHandler(t, 100).ServeHTTP(w, r)
		}),
	} {
		t.Run(name, func(t *testing.T) {
			src, _ := New(traefikConf, Deps{HTTP: proxyHandlerClient(h)})
			if got, err := src.Routes(context.Background()); err == nil || got != nil {
				t.Fatalf("got %v, %v; want nil routes and an error", got, err)
			}
		})
	}
	t.Run("unreachable", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		url := srv.URL
		srv.Close()
		src, _ := New(Conf{Kind: TraefikAPI, Endpoint: url}, Deps{HTTP: http.DefaultClient})
		if got, err := src.Routes(context.Background()); err == nil || got != nil {
			t.Fatalf("got %v, %v; want nil routes and an error", got, err)
		}
	})
}
