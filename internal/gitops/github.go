package gitops

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/farravid/farranest/internal/upd"
)

// github speaks the REST API of github.com (https://api.github.com) and of
// GitHub Enterprise Server (https://<host>/api/v3). The token is a personal
// access token, classic or fine-grained; GitHub Apps are not supported.
//
// Endpoints used, from https://docs.github.com/en/rest:
//   - contents/get-repository-content:  GET    /repos/{o}/{r}/contents/{path}?ref=
//   - contents/create-or-update-file:   PUT    /repos/{o}/{r}/contents/{path}
//   - git/get-a-reference:              GET    /repos/{o}/{r}/git/ref/heads/{b}
//   - git/create-a-reference:           POST   /repos/{o}/{r}/git/refs
//   - git/update-a-reference:           PATCH  /repos/{o}/{r}/git/refs/heads/{b}
//   - git/delete-a-reference:           DELETE /repos/{o}/{r}/git/refs/heads/{b}
//   - git/get-a-commit:                 GET    /repos/{o}/{r}/git/commits/{sha}
//   - git/create-a-tree:                POST   /repos/{o}/{r}/git/trees
//   - git/create-a-commit:              POST   /repos/{o}/{r}/git/commits
//   - pulls/create, get, merge:         POST|GET /repos/{o}/{r}/pulls[/{n}], PUT /pulls/{n}/merge
//   - commits/get-a-commit (diff):      GET    /repos/{o}/{r}/commits/{sha}
//     with Accept: application/vnd.github.diff
type github struct {
	base, token string
	hc          *http.Client
}

// NewGitHub is the Forge for GitHub; baseURL is the API root.
func NewGitHub(baseURL, token string, hc *http.Client) Forge {
	return &github{base: strings.TrimRight(baseURL, "/"), token: token, hc: hc}
}

func (g *github) api(ctx context.Context, method, p, accept string, body, out any) error {
	if g.base == "" {
		return errors.New("the GitHub API address is missing in Settings → Update policy")
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.base+p, rd)
	if err != nil {
		return err
	}
	if accept == "" {
		accept = "application/vnd.github+json"
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if g.token != "" {
		req.Header.Set("Authorization", "Bearer "+g.token)
	}
	return send(g.hc, req, out)
}

func (g *github) Read(ctx context.Context, repo, ref, file string) ([]byte, string, error) {
	r, err := splitRepo(repo)
	if err != nil {
		return nil, "", err
	}
	var ct struct {
		Content string `json:"content"`
		SHA     string `json:"sha"`
	}
	err = g.api(ctx, "GET", "/repos/"+r+"/contents/"+escapePath(file)+"?ref="+url.QueryEscape(ref), "", nil, &ct)
	if ae, ok := status(err, http.StatusNotFound); ok {
		return nil, "", fmt.Errorf("%w: %s (%w)", ErrNotFound, file, ae)
	}
	if err != nil {
		return nil, "", err
	}
	b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(ct.Content, "\n", ""))
	if err != nil {
		return nil, "", fmt.Errorf("content of %s is unreadable: %w", file, err)
	}
	return b, ct.SHA, nil
}

type commitRef struct {
	SHA     string `json:"sha"`
	HTMLURL string `json:"html_url"`
}

// Commit: one file goes through the contents API, whose sha check is atomic.
// Several files are checked against the branch head, then written as one
// commit with the git data API; moving the ref without force fails if the
// branch advanced in between, so nothing is lost either way.
func (g *github) Commit(ctx context.Context, repo, branch, msg string, author Identity, files []upd.RepoFile) (Commit, error) {
	r, err := splitRepo(repo)
	if err != nil {
		return Commit{}, err
	}
	switch len(files) {
	case 0:
		return Commit{}, errors.New("there are no files to change")
	case 1:
		return g.commitOne(ctx, r, branch, msg, author, files[0])
	}
	return g.commitMany(ctx, repo, branch, msg, author, files)
}

// conflict maps GitHub's refusals of a stale write to ErrConflict. The
// contents API answers 409 when the sha is not the file's current one (and
// 422 when it is malformed or the ref can't move forward);
// https://docs.github.com/en/rest/repos/contents#create-or-update-file-contents
// and https://docs.github.com/en/rest/git/refs#update-a-reference.
func conflict(err error) error {
	if ae, ok := status(err, http.StatusConflict, http.StatusUnprocessableEntity); ok {
		return fmt.Errorf("%w: %w", ErrConflict, ae)
	}
	return err
}

func (g *github) commitOne(ctx context.Context, r, branch, msg string, author Identity, f upd.RepoFile) (Commit, error) {
	id := map[string]string{"name": author.Name, "email": author.Email}
	var out struct {
		Commit commitRef `json:"commit"`
	}
	err := g.api(ctx, "PUT", "/repos/"+r+"/contents/"+escapePath(f.Path), "", map[string]any{
		"message": msg, "branch": branch, "sha": f.SHA, "author": id, "committer": id,
		"content": base64.StdEncoding.EncodeToString(f.Content),
	}, &out)
	if err != nil {
		return Commit{}, conflict(err)
	}
	return Commit{SHA: out.Commit.SHA, URL: out.Commit.HTMLURL}, nil
}

func (g *github) head(ctx context.Context, r, branch string) (string, error) {
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := g.api(ctx, "GET", "/repos/"+r+"/git/ref/heads/"+escapePath(branch), "", nil, &ref); err != nil {
		return "", err
	}
	if ref.Object.SHA == "" {
		return "", fmt.Errorf("GitHub did not return the last commit of %s", branch)
	}
	return ref.Object.SHA, nil
}

func (g *github) commitMany(ctx context.Context, repo, branch, msg string, author Identity, files []upd.RepoFile) (Commit, error) {
	r, err := splitRepo(repo)
	if err != nil {
		return Commit{}, err
	}
	head, err := g.head(ctx, r, branch)
	if err != nil {
		return Commit{}, err
	}
	// Compare at the head we will build on, so the check and the commit agree.
	for _, f := range files {
		_, sha, err := g.Read(ctx, repo, head, f.Path)
		if err != nil {
			return Commit{}, err
		}
		if sha != f.SHA {
			return Commit{}, fmt.Errorf("%w: %s", ErrConflict, f.Path)
		}
	}
	var parent struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if err := g.api(ctx, "GET", "/repos/"+r+"/git/commits/"+head, "", nil, &parent); err != nil {
		return Commit{}, err
	}
	entries := make([]map[string]string, 0, len(files))
	for _, f := range files {
		entries = append(entries, map[string]string{"path": f.Path, "mode": "100644", "type": "blob", "content": string(f.Content)})
	}
	var tree struct {
		SHA string `json:"sha"`
	}
	if err := g.api(ctx, "POST", "/repos/"+r+"/git/trees", "", map[string]any{"base_tree": parent.Tree.SHA, "tree": entries}, &tree); err != nil {
		return Commit{}, err
	}
	id := map[string]string{"name": author.Name, "email": author.Email}
	var cm commitRef
	if err := g.api(ctx, "POST", "/repos/"+r+"/git/commits", "", map[string]any{
		"message": msg, "tree": tree.SHA, "parents": []string{head}, "author": id, "committer": id,
	}, &cm); err != nil {
		return Commit{}, err
	}
	err = g.api(ctx, "PATCH", "/repos/"+r+"/git/refs/heads/"+escapePath(branch), "", map[string]any{"sha": cm.SHA, "force": false}, nil)
	if err != nil {
		return Commit{}, conflict(err)
	}
	return Commit{SHA: cm.SHA, URL: cm.HTMLURL}, nil
}

func (g *github) Branch(ctx context.Context, repo, base, name string) (string, error) {
	r, err := splitRepo(repo)
	if err != nil {
		return "", err
	}
	head, err := g.head(ctx, r, base)
	if err != nil {
		return "", err
	}
	err = g.api(ctx, "POST", "/repos/"+r+"/git/refs", "", map[string]string{"ref": "refs/heads/" + name, "sha": head}, nil)
	// «Reference already exists» comes as 422:
	// https://docs.github.com/en/rest/git/refs#create-a-reference
	if ae, ok := status(err, http.StatusUnprocessableEntity); ok && strings.Contains(strings.ToLower(ae.Message), "already exists") {
		return "", fmt.Errorf("%w: %s (%w)", ErrBranchExists, name, ae)
	}
	if err != nil {
		return "", err
	}
	return head, nil
}

type ghPull struct {
	Number         int    `json:"number"`
	HTMLURL        string `json:"html_url"`
	State          string `json:"state"`
	Merged         bool   `json:"merged"`
	MergeCommitSHA string `json:"merge_commit_sha"`
	Head           struct {
		Ref string `json:"ref"`
	} `json:"head"`
}

func (p ghPull) pr() PR {
	return PR{Number: p.Number, URL: p.HTMLURL, Merged: p.Merged, Closed: p.State == "closed", MergeSHA: p.MergeCommitSHA}
}

func (g *github) OpenPR(ctx context.Context, repo, head, base, title, body string) (PR, error) {
	r, err := splitRepo(repo)
	if err != nil {
		return PR{}, err
	}
	var p ghPull
	if err := g.api(ctx, "POST", "/repos/"+r+"/pulls", "", map[string]string{"head": head, "base": base, "title": title, "body": body}, &p); err != nil {
		return PR{}, err
	}
	return p.pr(), nil
}

func (g *github) pull(ctx context.Context, r string, number int) (ghPull, error) {
	var p ghPull
	err := g.api(ctx, "GET", fmt.Sprintf("/repos/%s/pulls/%d", r, number), "", nil, &p)
	return p, err
}

func (g *github) PR(ctx context.Context, repo string, number int) (PR, error) {
	r, err := splitRepo(repo)
	if err != nil {
		return PR{}, err
	}
	p, err := g.pull(ctx, r, number)
	return p.pr(), err
}

// Merge: 405 (not mergeable) and 409 (head moved) leave the PR open;
// https://docs.github.com/en/rest/pulls/pulls#merge-a-pull-request.
// GitHub does not delete the head branch on merge, so it is deleted here;
// a failure there is ignored because the merge already happened and the
// next Branch with that name would only get a suffix.
func (g *github) Merge(ctx context.Context, repo string, number int) error {
	r, err := splitRepo(repo)
	if err != nil {
		return err
	}
	p, err := g.pull(ctx, r, number)
	if err != nil {
		return err
	}
	err = g.api(ctx, "PUT", fmt.Sprintf("/repos/%s/pulls/%d/merge", r, number), "", map[string]string{"merge_method": "merge"}, nil)
	if ae, ok := status(err, http.StatusMethodNotAllowed, http.StatusConflict); ok {
		return fmt.Errorf("%w (%s)", ErrNotMergeable, ae.Message)
	}
	if err != nil {
		return err
	}
	if p.Head.Ref != "" {
		g.api(ctx, "DELETE", "/repos/"+r+"/git/refs/heads/"+escapePath(p.Head.Ref), "", nil, nil)
	}
	return nil
}

func (g *github) Diff(ctx context.Context, repo, sha string) (string, error) {
	r, err := splitRepo(repo)
	if err != nil {
		return "", err
	}
	var diff string
	err = g.api(ctx, "GET", "/repos/"+r+"/commits/"+url.PathEscape(sha), "application/vnd.github.diff", nil, &diff)
	return diff, err
}
