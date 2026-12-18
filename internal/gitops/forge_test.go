package gitops

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/upd"
)

// forgeFixture is a Forge over an in-memory host whose main branch holds
// files, plus the one thing the API itself can't do: make the next merge fail.
type forgeFixture struct {
	forge       Forge
	refuseMerge func()
}

// forges is every adapter the contract runs against; E5 adds github.
var forges = []struct {
	name string
	mk   func(t *testing.T, files map[string]string) forgeFixture
}{
	{"gitea", func(t *testing.T, files map[string]string) forgeFixture {
		f := newFake()
		f.token = "contract-token"
		for p, c := range files {
			f.files["main"][p] = c
		}
		srv := httptest.NewServer(f)
		t.Cleanup(srv.Close)
		return forgeFixture{
			forge:       NewGitea(srv.URL, "contract-token", srv.Client()),
			refuseMerge: func() { f.mu.Lock(); f.mergeable = false; f.mu.Unlock() },
		}
	}},
}

func TestForgeContract(t *testing.T) {
	for _, fg := range forges {
		t.Run(fg.name, func(t *testing.T) { forgeContract(t, fg.mk) })
	}
}

const (
	contractRepo = "homelab/stacks"
	webPath      = "stacks/web/compose.yml"
	envPath      = "stacks/web/.env"
	webV1        = "services:\n  web:\n    image: nginx:1.27\n"
	webV2        = "services:\n  web:\n    image: nginx:1.28\n"
	envV1        = "PORT=8080\n"
)

var contractAuthor = Identity{"Farranest", "farranest@localhost"}

func forgeContract(t *testing.T, mk func(t *testing.T, files map[string]string) forgeFixture) {
	ctx := context.Background()
	start := map[string]string{webPath: webV1, envPath: envV1}
	read := func(t *testing.T, f Forge, ref, p string) (string, string) {
		t.Helper()
		b, sha, err := f.Read(ctx, contractRepo, ref, p)
		if err != nil || sha == "" {
			t.Fatalf("read %s@%s: %q %q %v", p, ref, b, sha, err)
		}
		return string(b), sha
	}

	t.Run("read", func(t *testing.T) {
		f := mk(t, start).forge
		if got, _ := read(t, f, "main", webPath); got != webV1 {
			t.Fatalf("got %q", got)
		}
		if _, _, err := f.Read(ctx, contractRepo, "main", "stacks/missing.yml"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing file: %v", err)
		}
	})

	t.Run("commit one file and diff it", func(t *testing.T) {
		f := mk(t, start).forge
		_, sha := read(t, f, "main", webPath)
		cm, err := f.Commit(ctx, contractRepo, "main", "web 1.28", contractAuthor, []upd.RepoFile{{Path: webPath, Content: []byte(webV2), SHA: sha}})
		if err != nil || cm.SHA == "" || cm.URL == "" {
			t.Fatalf("%+v %v", cm, err)
		}
		got, sha2 := read(t, f, "main", webPath)
		if got != webV2 || sha2 == sha {
			t.Fatalf("after commit: %q %q", got, sha2)
		}
		d, err := f.Diff(ctx, contractRepo, cm.SHA)
		if err != nil || !strings.Contains(d, "-    image: nginx:1.27") || !strings.Contains(d, "+    image: nginx:1.28") {
			t.Fatalf("diff %q %v", d, err)
		}
	})

	t.Run("stale sha is a conflict", func(t *testing.T) {
		f := mk(t, start).forge
		_, sha := read(t, f, "main", webPath)
		if _, err := f.Commit(ctx, contractRepo, "main", "first", contractAuthor, []upd.RepoFile{{Path: webPath, Content: []byte(webV2), SHA: sha}}); err != nil {
			t.Fatal(err)
		}
		_, err := f.Commit(ctx, contractRepo, "main", "stale", contractAuthor, []upd.RepoFile{{Path: webPath, Content: []byte("x"), SHA: sha}})
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("one file: %v", err)
		}
		_, envSHA := read(t, f, "main", envPath)
		_, err = f.Commit(ctx, contractRepo, "main", "stale", contractAuthor, []upd.RepoFile{
			{Path: envPath, Content: []byte("PORT=9090\n"), SHA: envSHA},
			{Path: webPath, Content: []byte("x"), SHA: sha},
		})
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("several files: %v", err)
		}
		if got, _ := read(t, f, "main", envPath); got != envV1 {
			t.Fatalf("a refused commit wrote %s: %q", envPath, got)
		}
	})

	t.Run("commit several files in one commit", func(t *testing.T) {
		f := mk(t, start).forge
		_, webSHA := read(t, f, "main", webPath)
		_, envSHA := read(t, f, "main", envPath)
		cm, err := f.Commit(ctx, contractRepo, "main", "web and env", contractAuthor, []upd.RepoFile{
			{Path: webPath, Content: []byte(webV2), SHA: webSHA},
			{Path: envPath, Content: []byte("PORT=9090\n"), SHA: envSHA},
		})
		if err != nil || cm.SHA == "" {
			t.Fatalf("%+v %v", cm, err)
		}
		if got, _ := read(t, f, "main", webPath); got != webV2 {
			t.Fatalf("web: %q", got)
		}
		if got, _ := read(t, f, "main", envPath); got != "PORT=9090\n" {
			t.Fatalf("env: %q", got)
		}
		if d, _ := f.Diff(ctx, contractRepo, cm.SHA); !strings.Contains(d, webPath) || !strings.Contains(d, envPath) {
			t.Fatalf("one commit should touch both files: %q", d)
		}
	})

	t.Run("branch", func(t *testing.T) {
		f := mk(t, start).forge
		base, err := f.Branch(ctx, contractRepo, "main", "farranest/update-web")
		if err != nil || base == "" {
			t.Fatalf("%q %v", base, err)
		}
		if got, _ := read(t, f, "farranest/update-web", webPath); got != webV1 {
			t.Fatalf("branch content: %q", got)
		}
		if _, err := f.Branch(ctx, contractRepo, "main", "farranest/update-web"); !errors.Is(err, ErrBranchExists) {
			t.Fatalf("taken name: %v", err)
		}
		// base's sha still reads the files as they were once main moves on.
		_, sha := read(t, f, "main", webPath)
		if _, err := f.Commit(ctx, contractRepo, "main", "web 1.28", contractAuthor, []upd.RepoFile{{Path: webPath, Content: []byte(webV2), SHA: sha}}); err != nil {
			t.Fatal(err)
		}
		if got, _ := read(t, f, base, webPath); got != webV1 {
			t.Fatalf("at base sha: %q", got)
		}
	})

	t.Run("pull request open, status and merge", func(t *testing.T) {
		f := mk(t, start).forge
		if _, err := f.Branch(ctx, contractRepo, "main", "farranest/update-web"); err != nil {
			t.Fatal(err)
		}
		_, sha := read(t, f, "farranest/update-web", webPath)
		if _, err := f.Commit(ctx, contractRepo, "farranest/update-web", "web 1.28", contractAuthor, []upd.RepoFile{{Path: webPath, Content: []byte(webV2), SHA: sha}}); err != nil {
			t.Fatal(err)
		}
		pr, err := f.OpenPR(ctx, contractRepo, "farranest/update-web", "main", "web 1.28", "body")
		if err != nil || pr.Number == 0 || pr.URL == "" || pr.Merged || pr.Closed {
			t.Fatalf("open: %+v %v", pr, err)
		}
		got, err := f.PR(ctx, contractRepo, pr.Number)
		if err != nil || got.Number != pr.Number || got.Merged || got.Closed {
			t.Fatalf("status before merge: %+v %v", got, err)
		}
		if err := f.Merge(ctx, contractRepo, pr.Number); err != nil {
			t.Fatal(err)
		}
		got, err = f.PR(ctx, contractRepo, pr.Number)
		if err != nil || !got.Merged || got.MergeSHA == "" {
			t.Fatalf("status after merge: %+v %v", got, err)
		}
		if c, _ := read(t, f, "main", webPath); c != webV2 {
			t.Fatalf("main after merge: %q", c)
		}
		// Merge deletes the head branch, so its name is free again.
		if _, err := f.Branch(ctx, contractRepo, "main", "farranest/update-web"); err != nil {
			t.Fatalf("head branch not deleted: %v", err)
		}
	})

	t.Run("refused merge", func(t *testing.T) {
		fx := mk(t, start)
		f := fx.forge
		if _, err := f.Branch(ctx, contractRepo, "main", "farranest/update-web"); err != nil {
			t.Fatal(err)
		}
		_, sha := read(t, f, "farranest/update-web", webPath)
		if _, err := f.Commit(ctx, contractRepo, "farranest/update-web", "web 1.28", contractAuthor, []upd.RepoFile{{Path: webPath, Content: []byte(webV2), SHA: sha}}); err != nil {
			t.Fatal(err)
		}
		pr, err := f.OpenPR(ctx, contractRepo, "farranest/update-web", "main", "web 1.28", "body")
		if err != nil {
			t.Fatal(err)
		}
		fx.refuseMerge()
		if err := f.Merge(ctx, contractRepo, pr.Number); !errors.Is(err, ErrNotMergeable) {
			t.Fatalf("got %v", err)
		}
		if got, _ := f.PR(ctx, contractRepo, pr.Number); got.Merged {
			t.Fatal("a refused merge must leave the PR open")
		}
	})
}
