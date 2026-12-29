// Package gitops updates compose files in a git host instead of the host
// (ARCHITECTURE.md, "Phase 5: Updates"): a commit, a pull request, or a
// pull request Farranest merges itself. Push to the branch deploys, so git never
// drifts from what runs. Only the `image:` line changes. The git host itself
// sits behind Forge.
package gitops

import (
	"context"
	"errors"
	"fmt"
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
	// Forge is resolved on every call, so a change in Settings applies at once.
	Forge  func() (Forge, error)
	Repos  func() []RepoMap
	Author Identity
	Now    func() time.Time
}

type Client struct{ o Options }

func New(o Options) *Client {
	if o.Author.Name == "" {
		o.Author = Identity{"Farranest", "farranest@localhost"}
	}
	return &Client{o: o}
}

var _ upd.GitOps = (*Client)(nil)

func (c *Client) forge() (Forge, error) {
	if c.o.Forge == nil {
		return nil, errors.New("the git server address is missing in Settings → Update policy")
	}
	return c.o.Forge()
}

func (c *Client) now() time.Time {
	if c.o.Now != nil {
		return c.o.Now()
	}
	return time.Now()
}

var unsafeRef = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func (c *Client) branchFor(service, tag string) string {
	s := strings.Trim(unsafeRef.ReplaceAllString(service+"-"+tag, "-"), "-.")
	return "farranest/update-" + s
}

// newBranch creates a branch from base; if the name is taken it adds a time
// suffix. It returns the branch and base's head.
func (c *Client) newBranch(ctx context.Context, f Forge, repo, base, name string) (string, string, error) {
	var err error
	for _, n := range []string{name, fmt.Sprintf("%s-%d", name, c.now().Unix())} {
		var sha string
		sha, err = f.Branch(ctx, repo, base, n)
		if err == nil {
			return n, sha, nil
		}
		if !errors.Is(err, ErrBranchExists) {
			return "", "", err
		}
	}
	return "", "", err
}

// commitOrPR writes content as mode says and returns the Change.
func (c *Client) commitOrPR(ctx context.Context, f Forge, repo, base, file, sha string, content []byte, msg, mode, branchName string) (upd.Change, error) {
	ch := upd.Change{Mode: mode, Repo: repo, Branch: base}
	files := []upd.RepoFile{{Path: file, Content: content, SHA: sha}}
	switch mode {
	case "", "commit":
		ch.Mode = "commit"
		cm, err := f.Commit(ctx, repo, base, msg, c.o.Author, files)
		ch.CommitSHA, ch.CommitURL = cm.SHA, cm.URL
		return ch, err
	case "pr", "pr_automerge":
	default:
		return ch, fmt.Errorf("unknown mode %q (commit, pr or pr_automerge)", mode)
	}
	head, _, err := c.newBranch(ctx, f, repo, base, branchName)
	if err != nil {
		return ch, err
	}
	cm, err := f.Commit(ctx, repo, head, msg, c.o.Author, files)
	if err != nil {
		return ch, err
	}
	// The branch commit isn't on base yet: for «pr» the change counts as made
	// only when merged (Status then gives the merge commit).
	if mode == "pr_automerge" {
		ch.CommitSHA, ch.CommitURL = cm.SHA, cm.URL
	}
	title, bodyText, _ := strings.Cut(msg, "\n")
	pr, err := f.OpenPR(ctx, repo, head, base, title, strings.TrimSpace(bodyText+"\n\nOpened by Farranest."))
	if err != nil {
		return ch, err
	}
	ch.PRNumber, ch.PRURL = pr.Number, pr.URL
	if mode == "pr_automerge" {
		if err := f.Merge(ctx, repo, pr.Number); err != nil {
			return ch, err
		}
	}
	return ch, nil
}

func (c *Client) ChangeImage(ctx context.Context, loc upd.Location, from, to upd.ImageRef, message, mode string) (upd.Change, error) {
	fail := upd.Change{Mode: mode, Repo: loc.Repo, Branch: loc.Branch}
	f, err := c.forge()
	if err != nil {
		return fail, err
	}
	content, sha, err := f.Read(ctx, loc.Repo, loc.Branch, loc.Path)
	if err != nil {
		return fail, err
	}
	edited, _, err := EditImageLine(content, loc.Service, from, to)
	if err != nil {
		return fail, err
	}
	return c.commitOrPR(ctx, f, loc.Repo, loc.Branch, loc.Path, sha, edited, message, mode, c.branchFor(loc.Service, to.Tag))
}

func (c *Client) Status(ctx context.Context, ch upd.Change) (upd.ChangeStatus, error) {
	if ch.PRNumber == 0 {
		return upd.ChangeStatus{Merged: ch.CommitSHA != "", CommitSHA: ch.CommitSHA}, nil
	}
	f, err := c.forge()
	if err != nil {
		return upd.ChangeStatus{}, err
	}
	pr, err := f.PR(ctx, ch.Repo, ch.PRNumber)
	if err != nil {
		return upd.ChangeStatus{}, err
	}
	st := upd.ChangeStatus{Merged: pr.Merged, Closed: pr.Closed && !pr.Merged}
	if pr.Merged {
		st.CommitSHA = pr.MergeSHA
	}
	return st, nil
}

// diffChange reads the single line a commit changed: file, old and new text.
func diffChange(ctx context.Context, f Forge, repo, sha string) (file, removed, added string, err error) {
	diff, err := f.Diff(ctx, repo, sha)
	if err != nil {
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
		return "", "", "", fmt.Errorf("commit %s is not a one-line change in a single file: Farranest does not revert it by itself", short(sha))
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
	fail := upd.Change{Mode: ch.Mode, Repo: ch.Repo, Branch: ch.Branch}
	if ch.CommitSHA == "" {
		return fail, errors.New("there is no commit to revert")
	}
	f, err := c.forge()
	if err != nil {
		return fail, err
	}
	file, removed, added, err := diffChange(ctx, f, ch.Repo, ch.CommitSHA)
	if err != nil {
		return fail, err
	}
	content, sha, err := f.Read(ctx, ch.Repo, ch.Branch, file)
	if err != nil {
		return fail, err
	}
	ls := splitLines(content)
	hit := -1
	for i, l := range ls {
		if l.text == added {
			if hit >= 0 {
				return fail, fmt.Errorf("the line %q appears several times in %s: revert it by hand", strings.TrimSpace(added), file)
			}
			hit = i
		}
	}
	if hit < 0 {
		return fail, fmt.Errorf("%s no longer says %q: someone changed it afterwards; Farranest does not overwrite it", file, strings.TrimSpace(added))
	}
	ls[hit].text = removed
	mode := ch.Mode
	if mode == "" {
		mode = "commit"
	}
	name := "farranest/revert-" + short(ch.CommitSHA)
	return c.commitOrPR(ctx, f, ch.Repo, ch.Branch, file, sha, joinLines(ls), message, mode, name)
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
	var fg Forge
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
		if fg == nil {
			// Resolved only here: an unmapped folder needs no git host.
			if fg, err = c.forge(); err != nil {
				fg, lastErr = nil, err
				continue
			}
		}
		content, _, err := fg.Read(ctx, m.Repo, branch, repoFile)
		if errors.Is(err, ErrNotFound) {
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
