package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/upd"
)

type fake struct {
	srv                         *httptest.Server
	tokenHits, tagHits, manHits atomic.Int32
	blobHits, headHits          atomic.Int32
	rateLimit                   atomic.Bool
	remainingZero               atomic.Bool
	gotBasic                    atomic.Bool
	digest                      atomic.Value // index digest served for tag "2.0.0"
}

const created = "2026-11-20T10:00:00Z"

func newFake(t *testing.T) *fake {
	f := &fake{}
	f.digest.Store("sha256:index1")
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		f.tokenHits.Add(1)
		if _, _, ok := r.BasicAuth(); ok {
			f.gotBasic.Store(true)
		}
		if r.URL.Query().Get("scope") != "repository:immich-app/immich-server:pull" || r.URL.Query().Get("service") != "fake" {
			http.Error(w, "bad scope", 400)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"token": "tok123", "expires_in": 300})
	})
	auth := func(w http.ResponseWriter, r *http.Request) bool {
		if f.rateLimit.Load() {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
			return false
		}
		if r.Header.Get("Authorization") != "Bearer tok123" {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="fake",scope="repository:immich-app/immich-server:pull"`, f.srv.URL))
			w.WriteHeader(http.StatusUnauthorized)
			return false
		}
		if f.remainingZero.Load() {
			w.Header().Set("Ratelimit-Remaining", "0;w=21600")
		}
		return true
	}
	mux.HandleFunc("/v2/immich-app/immich-server/tags/list", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		f.tagHits.Add(1)
		if r.Header.Get("If-None-Match") == `"t1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if r.URL.Query().Get("last") == "" {
			w.Header().Set("ETag", `"t1"`)
			w.Header().Set("Link", `</v2/immich-app/immich-server/tags/list?last=v2.2.3&n=1000>; rel="next"`)
			json.NewEncoder(w).Encode(map[string]any{"tags": []string{"v2.2.2", "v2.2.3"}})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"tags": []string{"v2.3.0"}})
	})
	mux.HandleFunc("/v2/immich-app/immich-server/manifests/", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		ref := strings.TrimPrefix(r.URL.Path, "/v2/immich-app/immich-server/manifests/")
		if r.Method == http.MethodHead {
			f.headHits.Add(1)
			w.Header().Set("Docker-Content-Digest", f.digest.Load().(string))
			return
		}
		f.manHits.Add(1)
		switch ref {
		case "v2.3.0":
			w.Header().Set("Docker-Content-Digest", f.digest.Load().(string))
			w.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json")
			fmt.Fprint(w, `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[
				{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:arm","platform":{"os":"linux","architecture":"arm64"}},
				{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:amd","platform":{"os":"linux","architecture":"amd64"}}]}`)
		case "sha256:amd":
			w.Header().Set("Docker-Content-Digest", "sha256:amd")
			fmt.Fprint(w, `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"sha256:cfgamd"}}`)
		case "sha256:arm":
			fmt.Fprint(w, `{"schemaVersion":2,"config":{"digest":"sha256:cfgarm"}}`)
		default:
			http.NotFound(w, r)
		}
	})
	mux.HandleFunc("/v2/immich-app/immich-server/blobs/", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		f.blobHits.Add(1)
		arch := "amd64"
		if strings.HasSuffix(r.URL.Path, "cfgarm") {
			arch = "arm64"
		}
		fmt.Fprintf(w, `{"created":%q,"architecture":%q,"config":{"Env":["PATH=/bin","PG_MAJOR=17"],"Labels":{"org.opencontainers.image.source":"https://github.com/immich-app/immich","arch":%q}}}`, created, arch, arch)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newClient(f *fake, ck *clock, arch string) *Client {
	return New(Options{HTTP: f.srv.Client(), Now: ck.now,
		Endpoint: func(string) string { return f.srv.URL },
		Platform: func() (string, string) { return "linux", arch }})
}

var immich = upd.ImageRef{Registry: "ghcr.io", Repository: "immich-app/immich-server", Tag: "v2.3.0"}

func TestTokenPaginationAndETag(t *testing.T) {
	f := newFake(t)
	ck := &clock{time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	c := newClient(f, ck, "amd64")
	tags, err := c.Tags(context.Background(), immich)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(tags, ",") != "v2.2.2,v2.2.3,v2.3.0" {
		t.Fatalf("tags: %v", tags)
	}
	if f.tokenHits.Load() != 1 || f.tagHits.Load() != 2 {
		t.Fatalf("token %d tag pages %d", f.tokenHits.Load(), f.tagHits.Load())
	}
	// Cached: no network.
	c.Tags(context.Background(), immich)
	if f.tagHits.Load() != 2 {
		t.Fatal("cache miss within TTL")
	}
	// Expired: one revalidation answered 304, same tags.
	ck.t = ck.t.Add(31 * time.Minute)
	tags2, err := c.Tags(context.Background(), immich)
	if err != nil || len(tags2) != 3 || f.tagHits.Load() != 3 {
		t.Fatalf("revalidation: %v %v hits=%d", tags2, err, f.tagHits.Load())
	}
	// The 5-minute token expired during those 31 minutes: one new token.
	if f.tokenHits.Load() != 2 {
		t.Fatalf("token hits %d", f.tokenHits.Load())
	}
}

func TestResolveIndexPlatformConfig(t *testing.T) {
	f := newFake(t)
	ck := &clock{time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	for _, arch := range []string{"amd64", "arm64"} {
		c := newClient(f, ck, arch)
		m, err := c.Resolve(context.Background(), immich)
		if err != nil {
			t.Fatal(err)
		}
		if m.Digest != "sha256:index1" || m.Created.Format(time.RFC3339) != created || m.Labels["arch"] != arch || m.Env["PG_MAJOR"] != "17" ||
			m.Labels["org.opencontainers.image.source"] != "https://github.com/immich-app/immich" {
			t.Fatalf("%s: %+v", arch, m)
		}
	}
	// Revalidation: after the TTL a HEAD with the same digest keeps the cache.
	c := newClient(f, ck, "amd64")
	c.Resolve(context.Background(), immich)
	gets := f.manHits.Load()
	ck.t = ck.t.Add(31 * time.Minute)
	if _, err := c.Resolve(context.Background(), immich); err != nil {
		t.Fatal(err)
	}
	if f.manHits.Load() != gets || f.headHits.Load() != 1 {
		t.Fatalf("expected one HEAD and no GET: gets %d→%d heads %d", gets, f.manHits.Load(), f.headHits.Load())
	}
	// A new digest under the same tag is fetched again.
	f.digest.Store("sha256:index2")
	ck.t = ck.t.Add(31 * time.Minute)
	m, err := c.Resolve(context.Background(), immich)
	if err != nil || m.Digest != "sha256:index2" {
		t.Fatalf("new digest: %+v %v", m, err)
	}
	// By digest: cached forever.
	before := f.manHits.Load()
	if _, err := c.Resolve(context.Background(), upd.ImageRef{Registry: "ghcr.io", Repository: "immich-app/immich-server", Digest: "sha256:index2"}); err != nil {
		t.Fatal(err)
	}
	if f.manHits.Load() != before {
		t.Fatal("digest lookup should be cached")
	}
}

func TestRateLimitBacksOffWithoutNetwork(t *testing.T) {
	f := newFake(t)
	ck := &clock{time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	c := newClient(f, ck, "amd64")
	f.rateLimit.Store(true)
	_, err := c.Tags(context.Background(), immich)
	rl, ok := upd.IsRateLimited(err)
	if !ok || !rl.RetryAfter.Equal(ck.t.Add(120*time.Second)) || rl.Registry != "ghcr.io" {
		t.Fatalf("want rate limit, got %v", err)
	}
	f.rateLimit.Store(false)
	hits := f.tagHits.Load() + f.tokenHits.Load()
	_, err = c.Resolve(context.Background(), immich)
	if _, ok := upd.IsRateLimited(err); !ok || f.tagHits.Load()+f.tokenHits.Load()+f.manHits.Load() != hits {
		t.Fatalf("should fail fast without network: %v", err)
	}
	ck.t = ck.t.Add(121 * time.Second)
	if _, err := c.Tags(context.Background(), immich); err != nil {
		t.Fatalf("after backoff: %v", err)
	}
}

func TestDockerHubRemainingZero(t *testing.T) {
	f := newFake(t)
	ck := &clock{time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	c := newClient(f, ck, "amd64")
	f.remainingZero.Store(true)
	if _, err := c.Tags(context.Background(), immich); err != nil {
		t.Fatalf("the request that spends the last one still works: %v", err)
	}
	_, err := c.Resolve(context.Background(), immich)
	rl, ok := upd.IsRateLimited(err)
	if !ok || !rl.RetryAfter.Equal(ck.t.Add(21600*time.Second)) {
		t.Fatalf("want backoff for the window: %v", err)
	}
}

func TestBasicCredsSentToTokenEndpoint(t *testing.T) {
	f := newFake(t)
	ck := &clock{time.Now()}
	c := New(Options{HTTP: f.srv.Client(), Now: ck.now, Endpoint: func(string) string { return f.srv.URL },
		Creds: func(host string) (string, string, bool) { return "u", "p", host == "ghcr.io" }})
	if _, err := c.Tags(context.Background(), immich); err != nil {
		t.Fatal(err)
	}
	if !f.gotBasic.Load() {
		t.Fatal("credentials not sent to the token endpoint")
	}
}

func TestDefaultEndpoints(t *testing.T) {
	c := New(Options{})
	if c.o.Endpoint("docker.io") != "https://registry-1.docker.io" || c.o.Endpoint("ghcr.io") != "https://ghcr.io" {
		t.Fatal("endpoints")
	}
}

// 401/403/404 come back typed: Farranest tells an image built at home (no registry
// has it) from a registry that is failing.
func TestStatusErrNoAccessIsTyped(t *testing.T) {
	for _, code := range []int{401, 403, 404} {
		err := statusErr("docker.io", "tags", &http.Response{StatusCode: code})
		var na *upd.NoAccessError
		if !errors.As(err, &na) || na.Registry != "docker.io" || na.Status != code {
			t.Errorf("%d: %v", code, err)
		}
	}
	if err := statusErr("docker.io", "tags", &http.Response{StatusCode: 500}); errors.As(err, new(*upd.NoAccessError)) {
		t.Error("500 is a failing registry, not a missing image")
	}
}
