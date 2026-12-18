package releasenotes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestGitHubVPrefixTokenAndCache(t *testing.T) {
	var hits atomic.Int32
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		auth = r.Header.Get("Authorization")
		if r.URL.Path != "/repos/immich-app/immich/releases/tags/v2.3.1" {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"html_url": "https://github.com/immich-app/immich/releases/tag/v2.3.1", "name": "v2.3.1", "body": "## Breaking\nMigración de la base"})
	}))
	defer srv.Close()
	now := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	f := New(Options{HTTP: srv.Client(), GitHubAPI: srv.URL, GitHubToken: func() string { return "ghp_x" }, Now: func() time.Time { return now }})

	n, err := f.Notes(context.Background(), "https://github.com/immich-app/immich", "2.3.1")
	if err != nil || n == nil {
		t.Fatalf("notes: %v %v", n, err)
	}
	if n.Source != "github" || n.Title != "v2.3.1" || !strings.Contains(n.Body, "Breaking") || !strings.HasPrefix(n.URL, "https://github.com/") {
		t.Fatalf("got %+v", n)
	}
	if auth != "Bearer ghp_x" {
		t.Fatalf("auth header %q", auth)
	}
	if hits.Load() != 2 { // 2.3.1 → 404, v2.3.1 → 200
		t.Fatalf("hits %d", hits.Load())
	}
	if _, err := f.Notes(context.Background(), "https://github.com/immich-app/immich", "2.3.1"); err != nil || hits.Load() != 2 {
		t.Fatalf("cache missed: hits %d", hits.Load())
	}
	now = now.Add(7 * time.Hour)
	f.Notes(context.Background(), "https://github.com/immich-app/immich", "2.3.1")
	if hits.Load() != 4 {
		t.Fatalf("cache should expire after 6 h: hits %d", hits.Load())
	}
}

func TestSelfHosted404UnknownHostAndCap(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/api/v1/repos/alex/app/releases/tags/v1.0":
			json.NewEncoder(w).Encode(map[string]string{"html_url": "x", "tag_name": "v1.0", "body": strings.Repeat("a", 100<<10)})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	f := New(Options{HTTP: srv.Client(), SelfHosted: func() (string, string) { return srv.URL, "fj" }})

	n, err := f.Notes(context.Background(), srv.URL+"/alex/app.git", "v1.0")
	if err != nil || n == nil || n.Source != "gitea" || n.Title != "v1.0" {
		t.Fatalf("gitea: %+v %v", n, err)
	}
	if auth != "token fj" || len(n.Body) != maxBody {
		t.Fatalf("auth %q body %d", auth, len(n.Body))
	}
	if n, err := f.Notes(context.Background(), srv.URL+"/alex/app", "9.9"); n != nil || err != nil {
		t.Fatalf("404 should be nil,nil: %v %v", n, err)
	}
	if n, err := f.Notes(context.Background(), "https://gitlab.com/a/b", "1.0"); n != nil || err != nil {
		t.Fatalf("unknown host should be nil,nil: %v %v", n, err)
	}
	if n, err := f.Notes(context.Background(), "", "1.0"); n != nil || err != nil {
		t.Fatalf("no source should be nil,nil")
	}
}

func TestServerErrorIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	f := New(Options{HTTP: srv.Client(), GitHubAPI: srv.URL})
	if _, err := f.Notes(context.Background(), "github.com/a/b", "1.0"); err == nil {
		t.Fatal("403 must be an error")
	}
}
