package gitops

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/farravid/farranest/internal/upd"
)

// Phase 6: fix proposals change several files (compose and .env) in one
// commit, always on a branch with a pull request a person merges.

var _ upd.FixGit = (*Client)(nil)

// ReadFile implements upd.FixGit.
func (c *Client) ReadFile(ctx context.Context, repo, branch, file string) (*upd.RepoFile, error) {
	b, sha, err := c.read(ctx, repo, branch, file)
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &upd.RepoFile{Path: file, Content: b, SHA: sha}, nil
}

// head is the commit a branch points to.
func (c *Client) head(ctx context.Context, repo, branch string) (string, error) {
	r, err := splitRepo(repo)
	if err != nil {
		return "", err
	}
	var out struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if err := c.api(ctx, "GET", "/repos/"+r+"/branches/"+url.PathEscape(branch), nil, &out); err != nil {
		return "", err
	}
	if out.Commit.ID == "" {
		return "", fmt.Errorf("Forgejo no dio el último commit de %s", branch)
	}
	return out.Commit.ID, nil
}

// writeFiles makes one commit that updates every file (Forgejo's
// «change files» endpoint).
func (c *Client) writeFiles(ctx context.Context, repo, branch string, files []upd.RepoFile, msg string) (string, string, error) {
	r, err := splitRepo(repo)
	if err != nil {
		return "", "", err
	}
	ops := make([]map[string]string, 0, len(files))
	for _, f := range files {
		ops = append(ops, map[string]string{"operation": "update", "path": f.Path, "sha": f.SHA, "content": base64.StdEncoding.EncodeToString(f.Content)})
	}
	id := identity{c.o.Author.Name, c.o.Author.Email}
	var out struct {
		Commit struct {
			SHA     string `json:"sha"`
			HTMLURL string `json:"html_url"`
		} `json:"commit"`
	}
	body := map[string]any{"branch": branch, "message": msg, "author": id, "committer": id, "files": ops}
	if err := c.api(ctx, "POST", "/repos/"+r+"/contents", body, &out); err != nil {
		return "", "", err
	}
	return out.Commit.SHA, out.Commit.HTMLURL, nil
}

// ProposeFiles implements upd.FixGit: a branch, one commit, a pull request.
// It never merges.
func (c *Client) ProposeFiles(ctx context.Context, repo, base, branchHint string, files []upd.RepoFile, title, body string) (upd.Change, error) {
	ch := upd.Change{Mode: "pr", Repo: repo, Branch: base}
	if len(files) == 0 {
		return ch, errors.New("no hay ficheros que cambiar")
	}
	baseSHA, err := c.head(ctx, repo, base)
	if err != nil {
		return ch, err
	}
	ch.BaseSHA = baseSHA
	name := "farranest/" + strings.Trim(unsafeRef.ReplaceAllString(branchHint, "-"), "-.")
	headBranch, err := c.newBranch(ctx, repo, base, name)
	if err != nil {
		return ch, err
	}
	if _, _, err := c.writeFiles(ctx, repo, headBranch, files, title); err != nil {
		return ch, err
	}
	r, _ := splitRepo(repo)
	var pr pull
	if err := c.api(ctx, "POST", "/repos/"+r+"/pulls", map[string]string{"head": headBranch, "base": base, "title": title,
		"body": strings.TrimSpace(body + "\n\nAbierto por Farranest. Farranest no lo fusiona: revísalo y fusiónalo tú.")}, &pr); err != nil {
		return ch, err
	}
	ch.PRNumber, ch.PRURL = pr.Number, pr.HTMLURL
	return ch, nil
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// RestoreFiles implements upd.FixGit: one commit on ch.Branch that puts the
// files back as they were at ch.BaseSHA, only if nobody changed them since.
func (c *Client) RestoreFiles(ctx context.Context, ch upd.Change, expect map[string]string, message string) (upd.Change, error) {
	out := upd.Change{Mode: "commit", Repo: ch.Repo, Branch: ch.Branch}
	if ch.BaseSHA == "" || len(expect) == 0 {
		return out, errors.New("no se sabe a qué versión de los ficheros volver")
	}
	paths := make([]string, 0, len(expect))
	for p := range expect {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var files []upd.RepoFile
	for _, p := range paths {
		cur, sha, err := c.read(ctx, ch.Repo, ch.Branch, p)
		if err != nil {
			return out, err
		}
		if sum(cur) != expect[p] {
			return out, fmt.Errorf("%s ha cambiado después del arreglo: Farranest no lo pisa", p)
		}
		before, _, err := c.read(ctx, ch.Repo, ch.BaseSHA, p)
		if err != nil {
			return out, fmt.Errorf("no se pudo leer %s como estaba antes: %w", p, err)
		}
		files = append(files, upd.RepoFile{Path: p, Content: before, SHA: sha})
	}
	s, u, err := c.writeFiles(ctx, ch.Repo, ch.Branch, files, message)
	out.CommitSHA, out.CommitURL = s, u
	return out, err
}
