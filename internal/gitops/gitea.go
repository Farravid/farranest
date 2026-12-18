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

// gitea speaks the /api/v1 shared by Gitea and the forks that keep it.
type gitea struct {
	base, token string
	hc          *http.Client
}

// NewGitea is the Forge for a Gitea-compatible host at baseURL (https://git.home.arpa).
func NewGitea(baseURL, token string, hc *http.Client) Forge {
	return &gitea{base: strings.TrimRight(baseURL, "/"), token: token, hc: hc}
}

func (g *gitea) api(ctx context.Context, method, p string, body, out any) error {
	if g.base == "" {
		return errors.New("falta la dirección del servidor git en Ajustes → Actualizaciones")
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.base+"/api/v1"+p, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if g.token != "" {
		req.Header.Set("Authorization", "token "+g.token)
	}
	return send(g.hc, req, out)
}

// send runs req and decodes a JSON answer into out (or a string if out is
// *string); a non-2xx answer is an *APIError. Shared by every adapter.
func send(hc *http.Client, req *http.Request, out any) error {
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Message string `json:"message"`
		}
		json.Unmarshal(raw, &e)
		if e.Message == "" {
			e.Message = strings.TrimSpace(string(raw))
		}
		return &APIError{Status: resp.StatusCode, Message: e.Message}
	}
	if out == nil {
		return nil
	}
	if s, ok := out.(*string); ok {
		*s = string(raw)
		return nil
	}
	return json.Unmarshal(raw, out)
}

func splitRepo(repo string) (string, error) {
	parts := strings.Split(repo, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", fmt.Errorf("repo no válido %q (debe ser propietario/nombre)", repo)
	}
	return url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1]), nil
}

func escapePath(p string) string {
	segs := strings.Split(strings.Trim(p, "/"), "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

func status(err error, codes ...int) (*APIError, bool) {
	var ae *APIError
	if !errors.As(err, &ae) {
		return nil, false
	}
	for _, c := range codes {
		if ae.Status == c {
			return ae, true
		}
	}
	return ae, false
}

func (g *gitea) Read(ctx context.Context, repo, ref, file string) ([]byte, string, error) {
	r, err := splitRepo(repo)
	if err != nil {
		return nil, "", err
	}
	var ct struct {
		Content string `json:"content"`
		SHA     string `json:"sha"`
	}
	err = g.api(ctx, "GET", "/repos/"+r+"/contents/"+escapePath(file)+"?ref="+url.QueryEscape(ref), nil, &ct)
	if ae, ok := status(err, http.StatusNotFound); ok {
		return nil, "", fmt.Errorf("%w: %s (%w)", ErrNotFound, file, ae)
	}
	if err != nil {
		return nil, "", err
	}
	b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(ct.Content, "\n", ""))
	if err != nil {
		return nil, "", fmt.Errorf("contenido de %s ilegible: %w", file, err)
	}
	return b, ct.SHA, nil
}

type giteaIdentity struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// Commit uses PUT /contents/{path} for one file and the «change files»
// endpoint (POST /contents) for several.
func (g *gitea) Commit(ctx context.Context, repo, branch, msg string, author Identity, files []upd.RepoFile) (Commit, error) {
	r, err := splitRepo(repo)
	if err != nil {
		return Commit{}, err
	}
	if len(files) == 0 {
		return Commit{}, errors.New("no hay ficheros que cambiar")
	}
	id := giteaIdentity{author.Name, author.Email}
	body := map[string]any{"branch": branch, "message": msg, "author": id, "committer": id}
	method, p := "POST", "/repos/"+r+"/contents"
	if len(files) == 1 {
		method, p = "PUT", p+"/"+escapePath(files[0].Path)
		body["content"], body["sha"] = base64.StdEncoding.EncodeToString(files[0].Content), files[0].SHA
	} else {
		ops := make([]map[string]string, 0, len(files))
		for _, f := range files {
			ops = append(ops, map[string]string{"operation": "update", "path": f.Path, "sha": f.SHA, "content": base64.StdEncoding.EncodeToString(f.Content)})
		}
		body["files"] = ops
	}
	var out struct {
		Commit struct {
			SHA     string `json:"sha"`
			HTMLURL string `json:"html_url"`
		} `json:"commit"`
	}
	err = g.api(ctx, method, p, body, &out)
	// Gitea answers a stale sha with 422 «sha does not match».
	if ae, ok := status(err, http.StatusConflict, http.StatusUnprocessableEntity); ok &&
		(ae.Status == http.StatusConflict || strings.Contains(strings.ToLower(ae.Message), "sha")) {
		return Commit{}, fmt.Errorf("%w: %w", ErrConflict, ae)
	}
	if err != nil {
		return Commit{}, err
	}
	return Commit{SHA: out.Commit.SHA, URL: out.Commit.HTMLURL}, nil
}

func (g *gitea) Branch(ctx context.Context, repo, base, name string) (string, error) {
	r, err := splitRepo(repo)
	if err != nil {
		return "", err
	}
	var head struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if err := g.api(ctx, "GET", "/repos/"+r+"/branches/"+url.PathEscape(base), nil, &head); err != nil {
		return "", err
	}
	if head.Commit.ID == "" {
		return "", fmt.Errorf("el servidor git no dio el último commit de %s", base)
	}
	err = g.api(ctx, "POST", "/repos/"+r+"/branches", map[string]string{"new_branch_name": name, "old_branch_name": base}, nil)
	if ae, ok := status(err, http.StatusConflict); ok {
		return "", fmt.Errorf("%w: %s (%w)", ErrBranchExists, name, ae)
	}
	if err != nil {
		return "", err
	}
	return head.Commit.ID, nil
}

type giteaPull struct {
	Number         int    `json:"number"`
	HTMLURL        string `json:"html_url"`
	State          string `json:"state"`
	Merged         bool   `json:"merged"`
	MergeCommitSHA string `json:"merge_commit_sha"`
}

func (p giteaPull) pr() PR {
	return PR{Number: p.Number, URL: p.HTMLURL, Merged: p.Merged, Closed: p.State == "closed", MergeSHA: p.MergeCommitSHA}
}

func (g *gitea) OpenPR(ctx context.Context, repo, head, base, title, body string) (PR, error) {
	r, err := splitRepo(repo)
	if err != nil {
		return PR{}, err
	}
	var p giteaPull
	if err := g.api(ctx, "POST", "/repos/"+r+"/pulls", map[string]string{"head": head, "base": base, "title": title, "body": body}, &p); err != nil {
		return PR{}, err
	}
	return p.pr(), nil
}

func (g *gitea) Merge(ctx context.Context, repo string, number int) error {
	r, err := splitRepo(repo)
	if err != nil {
		return err
	}
	err = g.api(ctx, "POST", fmt.Sprintf("/repos/%s/pulls/%d/merge", r, number),
		map[string]any{"Do": "merge", "delete_branch_after_merge": true}, nil)
	if ae, ok := status(err, http.StatusMethodNotAllowed, http.StatusConflict); ok {
		return fmt.Errorf("%w (%s)", ErrNotMergeable, ae.Message)
	}
	return err
}

func (g *gitea) PR(ctx context.Context, repo string, number int) (PR, error) {
	r, err := splitRepo(repo)
	if err != nil {
		return PR{}, err
	}
	var p giteaPull
	if err := g.api(ctx, "GET", fmt.Sprintf("/repos/%s/pulls/%d", r, number), nil, &p); err != nil {
		return PR{}, err
	}
	return p.pr(), nil
}

func (g *gitea) Diff(ctx context.Context, repo, sha string) (string, error) {
	r, err := splitRepo(repo)
	if err != nil {
		return "", err
	}
	var diff string
	err = g.api(ctx, "GET", "/repos/"+r+"/git/commits/"+url.PathEscape(sha)+".diff", nil, &diff)
	return diff, err
}
