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
	"sort"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/upd"
)

// fakeGitHub is the slice of the GitHub REST API that the adapter uses, in
// memory. Branch heads are content addresses, so a branch whose files change
// behind the adapter's back really moves.
type fakeGitHub struct {
	*store
	trees   map[string]map[string]string // tree sha → files
	gitComs map[string]ghCommit          // commit sha → commit
	// onTree runs when a tree is created: the window between the adapter's
	// checks and its ref update.
	onTree func()
	seen   []string // Accept headers of diff requests
}

type ghCommit struct {
	files  map[string]string
	parent string
}

func newFakeGitHub() *fakeGitHub {
	return &fakeGitHub{store: newStore(), trees: map[string]map[string]string{}, gitComs: map[string]ghCommit{}}
}

var ghRepoPrefix = regexp.MustCompile(`^/repos/[^/]+/[^/]+`)

func copyFiles(m map[string]string) map[string]string {
	cp := map[string]string{}
	for k, v := range m {
		cp[k] = v
	}
	return cp
}

// head is the commit sha of branch: a hash of what it holds.
func (f *fakeGitHub) head(branch string) string {
	keys := make([]string, 0, len(f.files[branch]))
	for k := range f.files[branch] {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha1.New()
	for _, k := range keys {
		fmt.Fprintf(h, "%s\x00%s\x00", k, f.files[branch][k])
	}
	id := fmt.Sprintf("%x", h.Sum(nil))[:12]
	if f.snaps == nil {
		f.snaps = map[string]map[string]string{}
	}
	f.snaps[id] = copyFiles(f.files[branch])
	return id
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get("X-GitHub-Api-Version") == "" {
		w.WriteHeader(401)
		return
	}
	p := ghRepoPrefix.ReplaceAllString(r.URL.Path, "")
	js := func(code int, v any) { w.WriteHeader(code); json.NewEncoder(w).Encode(v) }
	var body map[string]any
	json.NewDecoder(r.Body).Decode(&body)
	newSHA := func() string { f.seq++; return fmt.Sprintf("c0ffee%02d", f.seq) }
	user := "https://github.example.com/alex/homelab"
	switch {
	case strings.HasPrefix(p, "/git/ref/heads/") && r.Method == "GET":
		br := strings.TrimPrefix(p, "/git/ref/heads/")
		if _, ok := f.files[br]; !ok {
			js(404, map[string]string{"message": "Not Found"})
			return
		}
		js(200, map[string]any{"object": map[string]string{"sha": f.head(br)}})
	case p == "/git/refs" && r.Method == "POST":
		name, sha := strings.TrimPrefix(body["ref"].(string), "refs/heads/"), body["sha"].(string)
		if _, ok := f.files[name]; ok {
			js(422, map[string]string{"message": "Reference already exists"})
			return
		}
		f.files[name] = copyFiles(f.snaps[sha])
		js(201, map[string]any{"ref": body["ref"]})
	case strings.HasPrefix(p, "/git/refs/heads/") && r.Method == "PATCH":
		br := strings.TrimPrefix(p, "/git/refs/heads/")
		c := f.gitComs[body["sha"].(string)]
		if body["force"] == true || c.parent != f.head(br) {
			js(422, map[string]string{"message": "Update is not a fast forward"})
			return
		}
		var d strings.Builder
		for path, content := range c.files {
			if old := f.files[br][path]; old != content {
				d.WriteString(lineDiff(path, old, content))
			}
		}
		f.commits[body["sha"].(string)] = d.String()
		f.files[br] = copyFiles(c.files)
		js(200, map[string]any{"ref": "refs/heads/" + br})
	case strings.HasPrefix(p, "/git/refs/heads/") && r.Method == "DELETE":
		delete(f.files, strings.TrimPrefix(p, "/git/refs/heads/"))
		w.WriteHeader(204)
	case strings.HasPrefix(p, "/git/commits/") && r.Method == "GET":
		sha := strings.TrimPrefix(p, "/git/commits/")
		if _, ok := f.snaps[sha]; !ok {
			js(404, map[string]string{"message": "Not Found"})
			return
		}
		js(200, map[string]any{"sha": sha, "tree": map[string]string{"sha": sha}})
	case p == "/git/trees" && r.Method == "POST":
		if f.onTree != nil {
			f.onTree()
		}
		files := copyFiles(f.snaps[body["base_tree"].(string)])
		for _, raw := range body["tree"].([]any) {
			e := raw.(map[string]any)
			files[e["path"].(string)] = e["content"].(string)
		}
		sha := newSHA()
		f.trees[sha] = files
		js(201, map[string]string{"sha": sha})
	case p == "/git/commits" && r.Method == "POST":
		sha := newSHA()
		f.gitComs[sha] = ghCommit{files: f.trees[body["tree"].(string)], parent: body["parents"].([]any)[0].(string)}
		js(201, commitRef{SHA: sha, HTMLURL: user + "/commit/" + sha})
	case strings.HasPrefix(p, "/contents/") && r.Method == "GET":
		file, ref := strings.TrimPrefix(p, "/contents/"), r.URL.Query().Get("ref")
		src, ok := f.files[ref]
		if !ok {
			src = f.snaps[ref]
		}
		c, ok := src[file]
		if !ok {
			js(404, map[string]string{"message": "Not Found"})
			return
		}
		// GitHub wraps the base64 at 60 columns.
		enc := base64.StdEncoding.EncodeToString([]byte(c))
		enc = regexp.MustCompile(`(.{60})`).ReplaceAllString(enc, "$1\n")
		js(200, map[string]string{"content": enc, "encoding": "base64", "sha": blobSHA(c)})
	case strings.HasPrefix(p, "/contents/") && r.Method == "PUT":
		file, br := strings.TrimPrefix(p, "/contents/"), body["branch"].(string)
		old := f.files[br][file]
		if body["sha"] != blobSHA(old) {
			js(409, map[string]string{"message": file + " does not match " + blobSHA(old)})
			return
		}
		raw, _ := base64.StdEncoding.DecodeString(body["content"].(string))
		f.files[br][file] = string(raw)
		sha := newSHA()
		f.commits[sha] = lineDiff(file, old, string(raw))
		js(200, map[string]any{"commit": commitRef{SHA: sha, HTMLURL: user + "/commit/" + sha}})
	case p == "/pulls" && r.Method == "POST":
		f.seq++
		pr := &giteaPull{Number: f.seq, HTMLURL: fmt.Sprintf("%s/pull/%d", user, f.seq), State: "open"}
		f.pulls[pr.Number] = pr
		f.prHead[pr.Number] = body["head"].(string)
		js(201, f.pullJSON(pr.Number))
	case strings.HasPrefix(p, "/pulls/") && strings.HasSuffix(p, "/merge") && r.Method == "PUT":
		var n int
		fmt.Sscanf(p, "/pulls/%d/merge", &n)
		if !f.mergeable {
			js(405, map[string]string{"message": "Pull Request is not mergeable"})
			return
		}
		pr := f.pulls[n]
		f.files["main"] = copyFiles(f.files[f.prHead[n]])
		pr.Merged, pr.State, pr.MergeCommitSHA = true, "closed", "merge01"
		js(200, map[string]any{"sha": "merge01", "merged": true})
	case strings.HasPrefix(p, "/pulls/") && r.Method == "GET":
		var n int
		fmt.Sscanf(p, "/pulls/%d", &n)
		js(200, f.pullJSON(n))
	case strings.HasPrefix(p, "/commits/") && r.Method == "GET":
		f.seen = append(f.seen, r.Header.Get("Accept"))
		w.WriteHeader(200)
		w.Write([]byte(f.commits[strings.TrimPrefix(p, "/commits/")]))
	default:
		js(404, map[string]string{"message": "no route " + r.Method + " " + p})
	}
}

func (f *fakeGitHub) pullJSON(n int) map[string]any {
	pr := f.pulls[n]
	return map[string]any{"number": pr.Number, "html_url": pr.HTMLURL, "state": pr.State, "merged": pr.Merged,
		"merge_commit_sha": pr.MergeCommitSHA, "head": map[string]string{"ref": f.prHead[n]}}
}

// The branch moves between the adapter's check and its ref update: GitHub
// refuses the non-fast-forward, and the adapter reports a conflict without
// having written anything to the branch.
func TestGitHubMultiFileConflict(t *testing.T) {
	f := newFakeGitHub()
	f.files["main"][webPath], f.files["main"][envPath] = webV1, envV1
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	g := NewGitHub(srv.URL, "tok", srv.Client())
	ctx := context.Background()

	_, webSHA, _ := g.Read(ctx, contractRepo, "main", webPath)
	_, envSHA, _ := g.Read(ctx, contractRepo, "main", envPath)
	f.onTree = func() { f.files["main"]["README.md"] = "someone pushed\n" }
	_, err := g.Commit(ctx, contractRepo, "main", "both", contractAuthor, []upd.RepoFile{
		{Path: webPath, Content: []byte(webV2), SHA: webSHA},
		{Path: envPath, Content: []byte("PORT=9090\n"), SHA: envSHA},
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("got %v", err)
	}
	if f.files["main"][webPath] != webV1 || f.files["main"][envPath] != envV1 || f.files["main"]["README.md"] == "" {
		t.Fatalf("main was written: %v", f.files["main"])
	}
}

func TestGitHubDiffAsksForDiffMediaType(t *testing.T) {
	f := newFakeGitHub()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	if _, err := NewGitHub(srv.URL, "tok", srv.Client()).Diff(context.Background(), contractRepo, "abc"); err != nil {
		t.Fatal(err)
	}
	if len(f.seen) != 1 || f.seen[0] != "application/vnd.github.diff" {
		t.Fatalf("Accept: %v", f.seen)
	}
}
