package gitops

import (
	"context"
	"errors"
	"fmt"

	"github.com/farravid/farranest/internal/upd"
)

// Forge is the slice of a git host's API that Client needs. Repo is
// "owner/name"; ref is a branch or a commit sha.
type Forge interface {
	// Read returns the file and its blob sha; ErrNotFound if it isn't there.
	Read(ctx context.Context, repo, ref, path string) (content []byte, sha string, err error)
	// Commit writes every file in ONE commit on branch. Each file carries the
	// sha it was read with; if any changed since, nothing is written (ErrConflict).
	Commit(ctx context.Context, repo, branch, message string, author Identity, files []upd.RepoFile) (Commit, error)
	// Branch creates name from base and returns base's head sha;
	// ErrBranchExists if the name is taken.
	Branch(ctx context.Context, repo, base, name string) (baseSHA string, err error)
	OpenPR(ctx context.Context, repo, head, base, title, body string) (PR, error)
	// Merge merges and deletes the head branch; ErrNotMergeable when refused.
	Merge(ctx context.Context, repo string, number int) error
	PR(ctx context.Context, repo string, number int) (PR, error)
	// Diff is the unified diff of one commit.
	Diff(ctx context.Context, repo, sha string) (string, error)
}

type Identity struct{ Name, Email string }

type Commit struct{ SHA, URL string }

type PR struct {
	Number         int
	URL            string
	Merged, Closed bool
	MergeSHA       string
}

var (
	ErrNotFound     = errors.New("no existe en el repositorio")
	ErrConflict     = errors.New("el fichero ha cambiado desde que se leyó")
	ErrBranchExists = errors.New("la rama ya existe")
)

// ErrNotMergeable: the pull request exists but the forge refused to merge it
// (conflict, failing checks, protected branch). It stays open for a person;
// the returned Change still describes it.
var ErrNotMergeable = errors.New("El servidor git no deja fusionar el PR: queda abierto para que lo revise una persona")

// APIError is a non-2xx answer from the forge.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("El servidor git respondió %d: %s", e.Status, e.Message)
}

// HTTPStatus lets upd.Transient tell a 5xx/429 from a refusal.
func (e *APIError) HTTPStatus() int { return e.Status }
