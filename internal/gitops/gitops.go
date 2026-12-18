// Package gitops updates compose files in Forgejo instead of the host
// (ARCHITECTURE.md, «Fase 5: Actualizaciones»): a commit, a pull request, or a
// pull request Farranest merges itself. Push to the branch deploys, so git never
// drifts from what runs. Only the `image:` line changes.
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
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/upd"
)

// RepoMap ties a folder on the host to a folder of a repo:
// HostPath /srv/stacks → Repo alex/homelab, RepoPath stacks.
type RepoMap struct {
	Repo     string `json:"repo"`
	Branch   string `json:"branch"`
	HostPath string `json:"hostPath"`
	RepoPath string `json:"repoPath"`
}

type Options struct {
	HTTP    *http.Client
	BaseURL func() string // https://git.home.arpa (the API is BaseURL/api/v1)
	Token   func() string
	Repos   func() []RepoMap
	Author  struct{ Name, Email string }
	Now     func() time.Time
}

type Client struct{ o Options }

func New(o Options) *Client {
	if o.HTTP == nil {
		o.HTTP = &http.Client{Timeout: 30 * time.Second}
	}
	if o.Author.Name == "" {
		o.Author.Name, o.Author.Email = "Farranest", "farranest@localhost"
	}
	return &Client{o: o}
}

var _ upd.GitOps = (*Client)(nil)

// ErrNotMergeable: the pull request exists but Forgejo refused to merge it
// (conflict, failing checks, protected branch). It stays open for a person;
// the returned Change still describes it.
var ErrNotMergeable = errors.New("Forgejo no deja fusionar el PR: queda abierto para que lo revise una persona")

// APIError is a non-2xx answer from Forgejo.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("Forgejo respondió %d: %s", e.Status, e.Message)
}

// HTTPStatus lets upd.Transient tell a 5xx/429 from a refusal.
func (e *APIError) HTTPStatus() int { return e.Status }

func (c *Client) now() time.Time {
	if c.o.Now != nil {
		return c.o.Now()
	}
	return time.Now()
}

func (c *Client) api(ctx context.Context, method, p string, body, out any) error {
	base := ""
	if c.o.BaseURL != nil {
		base = strings.TrimRight(c.o.BaseURL(), "/")
	}
	if base == "" {
		return errors.New("falta la dirección de Forgejo en Ajustes → Actualizaciones")
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+"/api/v1"+p, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.o.Token != nil {
		if t := c.o.Token(); t != "" {
			req.Header.Set("Authorization", "token "+t)
		}
	}
	resp, err := c.o.HTTP.Do(req)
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

type contents struct {
	Content  string `json:"content"`
	Encoding string `json:"encoding"`
	SHA      string `json:"sha"`
}

func (c *Client) read(ctx context.Context, repo, branch, file string) ([]byte, string, error) {
	r, err := splitRepo(repo)
	if err != nil {
		return nil, "", err
	}
	var ct contents
	if err := c.api(ctx, "GET", "/repos/"+r+"/contents/"+escapePath(file)+"?ref="+url.QueryEscape(branch), nil, &ct); err != nil {
		return nil, "", err
	}
	b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(ct.Content, "\n", ""))
	if err != nil {
		return nil, "", fmt.Errorf("contenido de %s ilegible: %w", file, err)
	}
	return b, ct.SHA, nil
}

type identity struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// write commits content to file on branch and returns the commit.
func (c *Client) write(ctx context.Context, repo, branch, file, sha string, content []byte, msg string) (string, string, error) {
	r, err := splitRepo(repo)
	if err != nil {
		return "", "", err
	}
	id := identity{c.o.Author.Name, c.o.Author.Email}
	body := map[string]any{
		"content": base64.StdEncoding.EncodeToString(content), "sha": sha, "message": msg, "branch": branch,
		"author": id, "committer": id,
	}
	var out struct {
		Commit struct {
			SHA     string `json:"sha"`
			HTMLURL string `json:"html_url"`
		} `json:"commit"`
	}
	if err := c.api(ctx, "PUT", "/repos/"+r+"/contents/"+escapePath(file), body, &out); err != nil {
		return "", "", err
	}
	return out.Commit.SHA, out.Commit.HTMLURL, nil
}

var unsafeRef = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func (c *Client) branchFor(service, tag string) string {
	s := strings.Trim(unsafeRef.ReplaceAllString(service+"-"+tag, "-"), "-.")
	return "farranest/update-" + s
}

// newBranch creates a branch from base; if the name is taken it adds a time suffix.
func (c *Client) newBranch(ctx context.Context, repo, base, name string) (string, error) {
	r, err := splitRepo(repo)
	if err != nil {
		return "", err
	}
	for _, n := range []string{name, fmt.Sprintf("%s-%d", name, c.now().Unix())} {
		err = c.api(ctx, "POST", "/repos/"+r+"/branches", map[string]string{"new_branch_name": n, "old_branch_name": base}, nil)
		var ae *APIError
		if err == nil {
			return n, nil
		}
		if !errors.As(err, &ae) || ae.Status != http.StatusConflict {
			return "", err
		}
	}
	return "", err
}

type pull struct {
	Number         int    `json:"number"`
	HTMLURL        string `json:"html_url"`
	State          string `json:"state"`
	Merged         bool   `json:"merged"`
	MergeCommitSHA string `json:"merge_commit_sha"`
}

// commitOrPR writes content as mode says and returns the Change.
func (c *Client) commitOrPR(ctx context.Context, repo, base, file, sha string, content []byte, msg, mode, branchName string) (upd.Change, error) {
	ch := upd.Change{Mode: mode, Repo: repo, Branch: base}
	switch mode {
	case "", "commit":
		ch.Mode = "commit"
		s, u, err := c.write(ctx, repo, base, file, sha, content, msg)
		ch.CommitSHA, ch.CommitURL = s, u
		return ch, err
	case "pr", "pr_automerge":
	default:
		return ch, fmt.Errorf("modo desconocido %q (commit, pr o pr_automerge)", mode)
	}
	head, err := c.newBranch(ctx, repo, base, branchName)
	if err != nil {
		return ch, err
	}
	s, u, err := c.write(ctx, repo, head, file, sha, content, msg)
	if err != nil {
		return ch, err
	}
	// The branch commit isn't on base yet: for «pr» the change counts as made
	// only when merged (Status then gives the merge commit).
	if mode == "pr_automerge" {
		ch.CommitSHA, ch.CommitURL = s, u
	}
	r, _ := splitRepo(repo)
	title, bodyText, _ := strings.Cut(msg, "\n")
	var pr pull
	if err := c.api(ctx, "POST", "/repos/"+r+"/pulls", map[string]string{"head": head, "base": base, "title": title,
		"body": strings.TrimSpace(bodyText + "\n\nAbierto por Farranest.")}, &pr); err != nil {
		return ch, err
	}
	ch.PRNumber, ch.PRURL = pr.Number, pr.HTMLURL
	if mode == "pr_automerge" {
		err := c.api(ctx, "POST", fmt.Sprintf("/repos/%s/pulls/%d/merge", r, pr.Number),
			map[string]any{"Do": "merge", "delete_branch_after_merge": true}, nil)
		var ae *APIError
		if errors.As(err, &ae) && (ae.Status == http.StatusMethodNotAllowed || ae.Status == http.StatusConflict) {
			return ch, fmt.Errorf("%w (%s)", ErrNotMergeable, ae.Message)
		}
		if err != nil {
			return ch, err
		}
	}
	return ch, nil
}

func (c *Client) ChangeImage(ctx context.Context, loc upd.Location, from, to upd.ImageRef, message, mode string) (upd.Change, error) {
	content, sha, err := c.read(ctx, loc.Repo, loc.Branch, loc.Path)
	if err != nil {
		return upd.Change{Mode: mode, Repo: loc.Repo, Branch: loc.Branch}, err
	}
	edited, _, err := EditImageLine(content, loc.Service, from, to)
	if err != nil {
		return upd.Change{Mode: mode, Repo: loc.Repo, Branch: loc.Branch}, err
	}
	return c.commitOrPR(ctx, loc.Repo, loc.Branch, loc.Path, sha, edited, message, mode, c.branchFor(loc.Service, to.Tag))
}

func (c *Client) Status(ctx context.Context, ch upd.Change) (upd.ChangeStatus, error) {
	if ch.PRNumber == 0 {
		return upd.ChangeStatus{Merged: ch.CommitSHA != "", CommitSHA: ch.CommitSHA}, nil
	}
	r, err := splitRepo(ch.Repo)
	if err != nil {
		return upd.ChangeStatus{}, err
	}
	var pr pull
	if err := c.api(ctx, "GET", fmt.Sprintf("/repos/%s/pulls/%d", r, ch.PRNumber), nil, &pr); err != nil {
		return upd.ChangeStatus{}, err
	}
	st := upd.ChangeStatus{Merged: pr.Merged, Closed: pr.State == "closed" && !pr.Merged}
	if pr.Merged {
		st.CommitSHA = pr.MergeCommitSHA
	}
	return st, nil
}

// diffChange reads the single line a commit changed: file, old and new text.
func (c *Client) diffChange(ctx context.Context, repo, sha string) (file, removed, added string, err error) {
	r, err := splitRepo(repo)
	if err != nil {
		return "", "", "", err
	}
	var diff string
	if err := c.api(ctx, "GET", "/repos/"+r+"/git/commits/"+url.PathEscape(sha)+".diff", nil, &diff); err != nil {
		return "", "", "", err
	}
	var rem, add []string
	files := 0
	for _, l := range strings.Split(diff, "\n") {
		l = strings.TrimSuffix(l, "\r")
		switch {
		case strings.HasPrefix(l, "+++ "):
			files++
			file = strings.TrimPrefix(strings.TrimPrefix(l, "+++ "), "b/")
		case strings.HasPrefix(l, "--- "):
		case strings.HasPrefix(l, "-"):
			rem = append(rem, l[1:])
		case strings.HasPrefix(l, "+"):
			add = append(add, l[1:])
		}
	}
	if files != 1 || len(rem) != 1 || len(add) != 1 {
		return "", "", "", fmt.Errorf("el commit %s no es un cambio de una sola línea en un solo fichero: Farranest no lo revierte solo", short(sha))
	}
	return file, rem[0], add[0], nil
}

func short(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

// Revert writes a new commit (or PR) that puts back the line ch changed.
// If that line was edited since, it refuses instead of clobbering it.
func (c *Client) Revert(ctx context.Context, ch upd.Change, message string) (upd.Change, error) {
	if ch.CommitSHA == "" {
		return upd.Change{Mode: ch.Mode, Repo: ch.Repo, Branch: ch.Branch}, errors.New("no hay commit que revertir")
	}
	file, removed, added, err := c.diffChange(ctx, ch.Repo, ch.CommitSHA)
	if err != nil {
		return upd.Change{Mode: ch.Mode, Repo: ch.Repo, Branch: ch.Branch}, err
	}
	content, sha, err := c.read(ctx, ch.Repo, ch.Branch, file)
	if err != nil {
		return upd.Change{Mode: ch.Mode, Repo: ch.Repo, Branch: ch.Branch}, err
	}
	ls := splitLines(content)
	hit := -1
	for i, l := range ls {
		if l.text == added {
			if hit >= 0 {
				return upd.Change{Mode: ch.Mode, Repo: ch.Repo, Branch: ch.Branch}, fmt.Errorf("la línea %q aparece varias veces en %s: revierte a mano", strings.TrimSpace(added), file)
			}
			hit = i
		}
	}
	if hit < 0 {
		return upd.Change{Mode: ch.Mode, Repo: ch.Repo, Branch: ch.Branch},
			fmt.Errorf("%s ya no dice %q: alguien la cambió después; Farranest no la pisa", file, strings.TrimSpace(added))
	}
	ls[hit].text = removed
	mode := ch.Mode
	if mode == "" {
		mode = "commit"
	}
	name := "farranest/revert-" + short(ch.CommitSHA)
	return c.commitOrPR(ctx, ch.Repo, ch.Branch, file, sha, joinLines(ls), message, mode, name)
}

var composeNames = []string{"compose.yml", "compose.yaml", "docker-compose.yml", "docker-compose.yaml"}

// repoFor maps a host path to the repo with the longest matching HostPath.
func (c *Client) repoFor(hostFile string) (*RepoMap, string) {
	if c.o.Repos == nil {
		return nil, ""
	}
	hostFile = path.Clean(hostFile)
	var best *RepoMap
	rel := ""
	for _, m := range c.o.Repos() {
		hp := path.Clean(m.HostPath)
		if hp == "." || hp == "" {
			continue
		}
		var r string
		switch {
		case hostFile == hp:
			r = ""
		case strings.HasPrefix(hostFile, strings.TrimSuffix(hp, "/")+"/"):
			r = strings.TrimPrefix(hostFile, strings.TrimSuffix(hp, "/")+"/")
		default:
			continue
		}
		if best == nil || len(hp) > len(path.Clean(best.HostPath)) {
			m := m
			best, rel = &m, r
		}
	}
	return best, rel
}

// Locate finds the compose file and image line of a container. nil, nil:
// its folder isn't mapped to any repo (in-place updates then). A Location
// with Line 0 and a NeedsPersonError: the file is in git but the line can't
// be changed by Farranest.
func (c *Client) Locate(ctx context.Context, workingDir string, configFiles []string, service, image string) (*upd.Location, error) {
	running, err := upd.ParseImageRef(image)
	if err != nil {
		return nil, err
	}
	// Compose takes a service's image from the last file of the stack that
	// sets it: look from the last one back. Default names are alternatives.
	files := make([]string, 0, len(configFiles))
	for i := len(configFiles) - 1; i >= 0; i-- {
		files = append(files, configFiles[i])
	}
	if len(files) == 0 && workingDir != "" {
		for _, n := range composeNames {
			files = append(files, path.Join(workingDir, n))
		}
	}
	var lastErr, refusedErr error
	var found, refused *upd.Location
	for _, f := range files {
		if !path.IsAbs(f) && workingDir != "" {
			f = path.Join(workingDir, f)
		}
		m, rel := c.repoFor(f)
		if m == nil {
			continue
		}
		branch := m.Branch
		if branch == "" {
			branch = "main"
		}
		repoFile := strings.TrimPrefix(path.Join(m.RepoPath, rel), "/")
		content, _, err := c.read(ctx, m.Repo, branch, repoFile)
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
			continue
		}
		if err != nil {
			lastErr = err
			continue
		}
		loc := &upd.Location{Repo: m.Repo, Branch: branch, Path: repoFile, Service: service}
		il, err := findImage(splitLines(content), service)
		if err != nil {
			if IsNoImageLine(err) {
				// This file doesn't set the image; an earlier one may.
				if refused == nil {
					refused, refusedErr = loc, err
				}
				continue
			}
			if IsNeedsPerson(err) {
				return loc, err // this file's image line is the one that counts
			}
			found, lastErr = loc, err
			continue // the service may be in another of the compose files
		}
		if _, err := checkWritten(il.value, running); err != nil {
			if !IsNeedsPerson(err) {
				err = &NeedsPersonError{Reason: err.Error()}
			}
			return loc, err
		}
		loc.Line = il.idx + 1
		return loc, nil
	}
	if refused != nil {
		return refused, refusedErr
	}
	if found != nil {
		return found, &NeedsPersonError{Reason: lastErr.Error()}
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, nil
}
