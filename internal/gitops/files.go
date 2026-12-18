package gitops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/farravid/farranest/internal/upd"
)

// Phase 6: fix proposals change several files (compose and .env) in one
// commit, always on a branch with a pull request a person merges.

var _ upd.FixGit = (*Client)(nil)

// ReadFile implements upd.FixGit.
func (c *Client) ReadFile(ctx context.Context, repo, branch, file string) (*upd.RepoFile, error) {
	f, err := c.forge()
	if err != nil {
		return nil, err
	}
	b, sha, err := f.Read(ctx, repo, branch, file)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &upd.RepoFile{Path: file, Content: b, SHA: sha}, nil
}

// ProposeFiles implements upd.FixGit: a branch, one commit, a pull request.
// It never merges.
func (c *Client) ProposeFiles(ctx context.Context, repo, base, branchHint string, files []upd.RepoFile, title, body string) (upd.Change, error) {
	ch := upd.Change{Mode: "pr", Repo: repo, Branch: base}
	if len(files) == 0 {
		return ch, errors.New("there are no files to change")
	}
	f, err := c.forge()
	if err != nil {
		return ch, err
	}
	name := "farranest/" + strings.Trim(unsafeRef.ReplaceAllString(branchHint, "-"), "-.")
	headBranch, baseSHA, err := c.newBranch(ctx, f, repo, base, name)
	if err != nil {
		return ch, err
	}
	ch.BaseSHA = baseSHA
	if _, err := f.Commit(ctx, repo, headBranch, title, c.o.Author, files); err != nil {
		return ch, err
	}
	pr, err := f.OpenPR(ctx, repo, headBranch, base, title,
		strings.TrimSpace(body+"\n\nOpened by Farranest. Farranest does not merge it: review it and merge it yourself."))
	if err != nil {
		return ch, err
	}
	ch.PRNumber, ch.PRURL = pr.Number, pr.URL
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
		return out, errors.New("it is not known which version of the files to go back to")
	}
	f, err := c.forge()
	if err != nil {
		return out, err
	}
	paths := make([]string, 0, len(expect))
	for p := range expect {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var files []upd.RepoFile
	for _, p := range paths {
		cur, sha, err := f.Read(ctx, ch.Repo, ch.Branch, p)
		if err != nil {
			return out, err
		}
		if sum(cur) != expect[p] {
			return out, fmt.Errorf("%s changed after the fix: Farranest does not overwrite it", p)
		}
		before, _, err := f.Read(ctx, ch.Repo, ch.BaseSHA, p)
		if err != nil {
			return out, fmt.Errorf("could not read %s as it was before: %w", p, err)
		}
		files = append(files, upd.RepoFile{Path: p, Content: before, SHA: sha})
	}
	cm, err := f.Commit(ctx, ch.Repo, ch.Branch, message, c.o.Author, files)
	out.CommitSHA, out.CommitURL = cm.SHA, cm.URL
	return out, err
}
