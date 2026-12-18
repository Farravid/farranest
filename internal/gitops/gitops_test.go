package gitops

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/farravid/farranest/internal/upd"
)

// store is the in-memory git host both fakes serve: the part the tests poke
// at directly (files per branch, whether merges succeed).
type store struct {
	mu        sync.Mutex
	files     map[string]map[string]string // branch → path → content
	commits   map[string]string            // sha → diff
	pulls     map[int]*giteaPull
	prHead    map[int]string
	seq       int
	mergeable bool
	snaps     map[string]map[string]string // commit id → files (branch heads handed out)
}

func newStore() *store {
	return &store{files: map[string]map[string]string{"main": {}}, commits: map[string]string{}, pulls: map[int]*giteaPull{}, prHead: map[int]string{}, mergeable: true}
}

// fakeGitea is the slice of the Gitea API Farranest uses.
type fakeGitea struct {
	*store
	calls []string
	token string
}

func newFake() *fakeGitea { return &fakeGitea{store: newStore()} }

// Any repo: the fake keeps one store.
var repoPrefix = regexp.MustCompile(`^/api/v1/repos/[^/]+/[^/]+`)

func blobSHA(s string) string {
	return fmt.Sprintf("blob%x", sha1.Sum([]byte(s)))[:16]
}

func lineDiff(path, old, new string) string {
	a, b := strings.Split(old, "\n"), strings.Split(new, "\n")
	var d strings.Builder
	fmt.Fprintf(&d, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -1 +1 @@\n", path, path, path, path)
	for i := range a {
		if i < len(b) && a[i] != b[i] {
			fmt.Fprintf(&d, "-%s\n+%s\n", a[i], b[i])
		}
	}
	return d.String()
}

func (f *fakeGitea) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	if r.Header.Get("Authorization") != "token "+f.token {
		w.WriteHeader(401)
		return
	}
	p := repoPrefix.ReplaceAllString(r.URL.Path, "")
	js := func(code int, v any) { w.WriteHeader(code); json.NewEncoder(w).Encode(v) }
	var body map[string]any
	json.NewDecoder(r.Body).Decode(&body)
	switch {
	case strings.HasPrefix(p, "/branches/") && r.Method == "GET":
		br := strings.TrimPrefix(p, "/branches/")
		if _, ok := f.files[br]; !ok {
			js(404, map[string]string{"message": "no branch"})
			return
		}
		f.seq++
		id := fmt.Sprintf("head%02d", f.seq)
		if f.snaps == nil {
			f.snaps = map[string]map[string]string{}
		}
		cp := map[string]string{}
		for k, v := range f.files[br] {
			cp[k] = v
		}
		f.snaps[id] = cp
		js(200, map[string]any{"name": br, "commit": map[string]string{"id": id}})
	case p == "/contents" && r.Method == "POST":
		br := body["branch"].(string)
		var diffs strings.Builder
		for _, raw := range body["files"].([]any) {
			op := raw.(map[string]any)
			if file := op["path"].(string); op["sha"] != blobSHA(f.files[br][file]) {
				js(422, map[string]string{"message": "sha does not match " + file})
				return
			}
		}
		for _, raw := range body["files"].([]any) {
			op := raw.(map[string]any)
			file := op["path"].(string)
			old := f.files[br][file]
			c, _ := base64.StdEncoding.DecodeString(op["content"].(string))
			f.files[br][file] = string(c)
			diffs.WriteString(lineDiff(file, old, string(c)))
		}
		f.seq++
		sha := fmt.Sprintf("c0ffee%02d", f.seq)
		f.commits[sha] = diffs.String()
		js(201, map[string]any{"commit": map[string]string{"sha": sha, "html_url": "https://git.home.arpa/alex/homelab/commit/" + sha}})
	case strings.HasPrefix(p, "/contents/") && r.Method == "GET":
		file := strings.TrimPrefix(p, "/contents/")
		ref := r.URL.Query().Get("ref")
		src := f.files[ref]
		if snap, ok := f.snaps[ref]; ok {
			src = snap
		}
		c, ok := src[file]
		if !ok {
			js(404, map[string]string{"message": "not found"})
			return
		}
		js(200, map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(c)), "encoding": "base64", "sha": blobSHA(c)})
	case strings.HasPrefix(p, "/contents/") && r.Method == "PUT":
		file := strings.TrimPrefix(p, "/contents/")
		br := body["branch"].(string)
		old := f.files[br][file]
		if body["sha"] != blobSHA(old) {
			js(422, map[string]string{"message": "sha does not match"})
			return
		}
		raw, _ := base64.StdEncoding.DecodeString(body["content"].(string))
		f.files[br][file] = string(raw)
		f.seq++
		sha := fmt.Sprintf("c0ffee%02d", f.seq)
		f.commits[sha] = lineDiff(file, old, string(raw))
		js(201, map[string]any{"commit": map[string]string{"sha": sha, "html_url": "https://git.home.arpa/alex/homelab/commit/" + sha}})
	case p == "/branches" && r.Method == "POST":
		n, base := body["new_branch_name"].(string), body["old_branch_name"].(string)
		if _, ok := f.files[n]; ok {
			js(409, map[string]string{"message": "exists"})
			return
		}
		cp := map[string]string{}
		for k, v := range f.files[base] {
			cp[k] = v
		}
		f.files[n] = cp
		js(201, map[string]string{"name": n})
	case p == "/pulls" && r.Method == "POST":
		f.seq++
		pr := &giteaPull{Number: f.seq, HTMLURL: fmt.Sprintf("https://git.home.arpa/alex/homelab/pulls/%d", f.seq), State: "open"}
		f.pulls[pr.Number] = pr
		f.prHead[pr.Number] = body["head"].(string)
		js(201, pr)
	case strings.HasPrefix(p, "/pulls/") && strings.HasSuffix(p, "/merge"):
		var n int
		fmt.Sscanf(p, "/pulls/%d/merge", &n)
		if !f.mergeable {
			js(405, map[string]string{"message": "Please try again later"})
			return
		}
		pr := f.pulls[n]
		f.files["main"] = f.files[f.prHead[n]]
		pr.Merged, pr.State, pr.MergeCommitSHA = true, "closed", "merge01"
		if body["delete_branch_after_merge"] == true {
			delete(f.files, f.prHead[n])
		}
		w.WriteHeader(200)
	case strings.HasPrefix(p, "/pulls/") && r.Method == "GET":
		var n int
		fmt.Sscanf(p, "/pulls/%d", &n)
		js(200, f.pulls[n])
	case strings.HasPrefix(p, "/git/commits/") && strings.HasSuffix(p, ".diff"):
		sha := strings.TrimSuffix(strings.TrimPrefix(p, "/git/commits/"), ".diff")
		w.WriteHeader(200)
		w.Write([]byte(f.commits[sha]))
	default:
		js(404, map[string]string{"message": "no route " + p})
	}
}

type hostKind struct {
	name string
	// mk serves files on main from a fresh fake and returns its store plus
	// the Forge that talks to it.
	mk func(t *testing.T, files map[string]string) (*store, Forge)
}

var hostKinds = []hostKind{
	{"gitea", func(t *testing.T, files map[string]string) (*store, Forge) {
		f := newFake()
		f.token = "tok"
		for p, c := range files {
			f.files["main"][p] = c
		}
		srv := httptest.NewServer(f)
		t.Cleanup(srv.Close)
		return f.store, NewGitea(srv.URL, "tok", srv.Client())
	}},
	{"github", func(t *testing.T, files map[string]string) (*store, Forge) {
		f := newFakeGitHub()
		for p, c := range files {
			f.files["main"][p] = c
		}
		srv := httptest.NewServer(f)
		t.Cleanup(srv.Close)
		return f.store, NewGitHub(srv.URL, "tok", srv.Client())
	}},
}

// eachForge runs fn once per host kind with a Client over a repo mapped as
// alex/homelab.
func eachForge(t *testing.T, fn func(t *testing.T, f *store, c *Client)) {
	files := map[string]string{
		"stacks/photos/compose.yml": stack,
		"stacks/media/compose.yaml": "services:\n  jellyfin:\n    image: jellyfin/jellyfin:10.11.2\n",
	}
	for _, k := range hostKinds {
		t.Run(k.name, func(t *testing.T) {
			st, forge := k.mk(t, files)
			c := New(Options{Forge: func() (Forge, error) { return forge, nil },
				Repos: func() []RepoMap {
					return []RepoMap{
						{Repo: "alex/other", Branch: "main", HostPath: "/srv", RepoPath: "x"},
						{Repo: "alex/homelab", Branch: "main", HostPath: "/srv/stacks", RepoPath: "stacks"},
					}
				}})
			fn(t, st, c)
		})
	}
}

func TestLocate(t *testing.T) {
	eachForge(t, func(t *testing.T, _ *store, c *Client) {
		ctx := context.Background()
		loc, err := c.Locate(ctx, "/srv/stacks/photos", []string{"/srv/stacks/photos/compose.yml"}, "immich-server", "ghcr.io/immich-app/immich-server:v2.2.3")
		if err != nil || loc == nil || loc.Repo != "alex/homelab" || loc.Path != "stacks/photos/compose.yml" || loc.Line != 10 || loc.Branch != "main" {
			t.Fatalf("%+v %v", loc, err)
		}
		// No config_files label: the usual names in the working dir.
		loc, err = c.Locate(ctx, "/srv/stacks/media", nil, "jellyfin", "jellyfin/jellyfin:10.11.2")
		if err != nil || loc.Path != "stacks/media/compose.yaml" || loc.Line != 3 {
			t.Fatalf("%+v %v", loc, err)
		}
		// Not mapped: in-place.
		if loc, err := c.Locate(ctx, "/opt/apps", []string{"/opt/apps/compose.yml"}, "x", "nginx:1"); loc != nil || err != nil {
			t.Fatalf("unmapped: %+v %v", loc, err)
		}
		// In git but pinned by hand: a person.
		loc, err = c.Locate(ctx, "/srv/stacks/photos", []string{"/srv/stacks/photos/compose.yml"}, "redis", "redis:7")
		if loc == nil || loc.Line != 0 || !IsNeedsPerson(err) {
			t.Fatalf("pinned: %+v %v", loc, err)
		}
		loc, err = c.Locate(ctx, "/srv/stacks/photos", []string{"/srv/stacks/photos/compose.yml"}, "proxy", "caddy:2.10")
		if loc == nil || loc.Line != 0 || !IsNeedsPerson(err) {
			t.Fatalf("variable: %+v %v", loc, err)
		}
	})
}

// A stack split over files: the version that runs is in the second one.
func TestLocateStackOverFiles(t *testing.T) {
	eachForge(t, func(t *testing.T, f *store, c *Client) {
		f.files["main"]["stacks/app/docker-compose.yml"] = "services:\n  app:\n    image: acme/app:1.0\n"
		f.files["main"]["stacks/app/docker-compose.prod.yml"] = "services:\n  app:\n    image: acme/app:1.1\n"
		files := []string{"/srv/stacks/app/docker-compose.yml", "/srv/stacks/app/docker-compose.prod.yml"}
		loc, err := c.Locate(context.Background(), "/srv/stacks/app", files, "app", "acme/app:1.1")
		if err != nil || loc == nil || loc.Path != "stacks/app/docker-compose.prod.yml" || loc.Line != 3 {
			t.Fatalf("%+v %v", loc, err)
		}
		// Both set it: Compose uses the last file, so that is the one to change.
		f.files["main"]["stacks/app/docker-compose.yml"] = "services:\n  app:\n    image: acme/app:1.1\n"
		loc, err = c.Locate(context.Background(), "/srv/stacks/app", files, "app", "acme/app:1.1")
		if err != nil || loc == nil || loc.Path != "stacks/app/docker-compose.prod.yml" {
			t.Fatalf("both set it: %+v %v", loc, err)
		}
		// The override only adds environment: the base file sets the image.
		f.files["main"]["stacks/app/docker-compose.prod.yml"] = "services:\n  app:\n    environment:\n      - A=1\n"
		loc, err = c.Locate(context.Background(), "/srv/stacks/app", files, "app", "acme/app:1.1")
		if err != nil || loc == nil || loc.Path != "stacks/app/docker-compose.yml" || loc.Line != 3 {
			t.Fatalf("override without image: %+v %v", loc, err)
		}
		// The override's line uses a variable: it decides, so a person.
		f.files["main"]["stacks/app/docker-compose.prod.yml"] = "services:\n  app:\n    image: acme/app:${TAG}\n"
		loc, err = c.Locate(context.Background(), "/srv/stacks/app", files, "app", "acme/app:1.1")
		if !IsNeedsPerson(err) || loc == nil || loc.Path != "stacks/app/docker-compose.prod.yml" {
			t.Fatalf("override with a variable: %+v %v", loc, err)
		}
	})
}

func TestCommitStatusAndRevert(t *testing.T) {
	eachForge(t, func(t *testing.T, f *store, c *Client) {
		ctx := context.Background()
		loc := upd.Location{Repo: "alex/homelab", Branch: "main", Path: "stacks/photos/compose.yml", Service: "database", Line: 16}
		ch, err := c.ChangeImage(ctx, loc, ref(t, "postgres:16.4"), ref(t, "postgres:16.6"), "Actualiza postgres a 16.6", "commit")
		if err != nil || ch.Mode != "commit" || ch.CommitSHA == "" || !strings.Contains(ch.CommitURL, ch.CommitSHA) {
			t.Fatalf("%+v %v", ch, err)
		}
		if !strings.Contains(f.files["main"][loc.Path], "image: 'postgres:16.6'") {
			t.Fatal("not committed")
		}
		st, err := c.Status(ctx, ch)
		if err != nil || !st.Merged || st.CommitSHA != ch.CommitSHA {
			t.Fatalf("status %+v %v", st, err)
		}
		rv, err := c.Revert(ctx, ch, "Revert: postgres vuelve a 16.4")
		if err != nil || rv.CommitSHA == "" || rv.CommitSHA == ch.CommitSHA {
			t.Fatalf("revert %+v %v", rv, err)
		}
		if f.files["main"][loc.Path] != stack {
			t.Fatalf("revert did not restore the file byte for byte:\n%s", f.files["main"][loc.Path])
		}
		// The line was changed by someone after Farranest's commit: refuse.
		ch2, _ := c.ChangeImage(ctx, loc, ref(t, "postgres:16.4"), ref(t, "postgres:16.6"), "again", "commit")
		f.files["main"][loc.Path] = strings.Replace(f.files["main"][loc.Path], "postgres:16.6", "postgres:17.0", 1)
		if _, err := c.Revert(ctx, ch2, "Revert"); err == nil || !strings.Contains(err.Error(), "someone changed it") {
			t.Fatalf("expected refusal, got %v", err)
		}
	})
}

func TestPullRequestModes(t *testing.T) {
	eachForge(t, func(t *testing.T, f *store, c *Client) {
		ctx := context.Background()
		loc := upd.Location{Repo: "alex/homelab", Branch: "main", Path: "stacks/media/compose.yaml", Service: "jellyfin", Line: 3}
		from, to := ref(t, "jellyfin/jellyfin:10.11.2"), ref(t, "jellyfin/jellyfin:10.11.3")

		ch, err := c.ChangeImage(ctx, loc, from, to, "Actualiza jellyfin a 10.11.3\n\nNotas: …", "pr")
		if err != nil || ch.PRNumber == 0 || ch.PRURL == "" || ch.Branch != "main" {
			t.Fatalf("%+v %v", ch, err)
		}
		if strings.Contains(f.files["main"][loc.Path], "10.11.3") {
			t.Fatal("pr mode must not touch main")
		}
		if !strings.Contains(f.files["farranest/update-jellyfin-10.11.3"][loc.Path], "10.11.3") {
			t.Fatal("branch not committed")
		}
		st, _ := c.Status(ctx, ch)
		if st.Merged {
			t.Fatal("not merged yet")
		}

		// Same branch name again: a suffixed branch, not an error.
		f.files["main"][loc.Path] = "services:\n  jellyfin:\n    image: jellyfin/jellyfin:10.11.2\n"
		ch2, err := c.ChangeImage(ctx, loc, from, to, "Actualiza jellyfin", "pr_automerge")
		if err != nil {
			t.Fatal(err)
		}
		st, _ = c.Status(ctx, ch2)
		if !st.Merged || st.CommitSHA != "merge01" || !strings.Contains(f.files["main"][loc.Path], "10.11.3") {
			t.Fatalf("automerge: %+v", st)
		}

		f.mergeable = false
		f.files["main"][loc.Path] = "services:\n  jellyfin:\n    image: jellyfin/jellyfin:10.11.2\n"
		ch3, err := c.ChangeImage(ctx, loc, from, ref(t, "jellyfin/jellyfin:10.11.4"), "Actualiza jellyfin", "pr_automerge")
		if !errors.Is(err, ErrNotMergeable) || ch3.PRNumber == 0 {
			t.Fatalf("not mergeable: %+v %v", ch3, err)
		}
	})
}

func TestMissingBaseURLAndBadMode(t *testing.T) {
	c := New(Options{Forge: func() (Forge, error) { return NewGitea("", "", nil), nil }})
	if _, err := c.ChangeImage(context.Background(), upd.Location{Repo: "a/b"}, upd.ImageRef{}, upd.ImageRef{}, "", "commit"); err == nil || !strings.Contains(err.Error(), "git server") {
		t.Fatal(err)
	}
	eachForge(t, func(t *testing.T, _ *store, c2 *Client) {
		loc := upd.Location{Repo: "alex/homelab", Branch: "main", Path: "stacks/media/compose.yaml", Service: "jellyfin"}
		if _, err := c2.ChangeImage(context.Background(), loc, ref(t, "jellyfin/jellyfin:10.11.2"), ref(t, "jellyfin/jellyfin:10.11.3"), "x", "push"); err == nil {
			t.Fatal("unknown mode must fail")
		}
	})
}
