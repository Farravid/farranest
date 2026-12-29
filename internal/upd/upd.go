// Package upd holds the types the phase-5 pieces share (ARCHITECTURE.md,
// "Phase 5: Updates"): image references, update strategies and the
// interfaces of the registry client, release-notes assessment, GitOps and
// in-place updates. The orchestrator (internal/updates) only sees these.
package upd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/redact"
)

// ImageRef is a parsed image reference: registry/repository:tag@digest.
type ImageRef struct {
	Registry   string // docker.io, ghcr.io, lscr.io, quay.io, codeberg.org…
	Repository string // library/postgres, immich-app/immich-server
	Tag        string // "" means latest when Digest is empty too
	Digest     string // sha256:… when pinned by digest
}

// ParseImageRef follows Docker's rules: no registry → docker.io, a single
// path element on docker.io → library/<name>, a first element with a dot,
// a colon or "localhost" is a registry.
func ParseImageRef(s string) (ImageRef, error) {
	s = strings.TrimSpace(s)
	if s == "" || strings.ContainsAny(s, " \t\n") {
		return ImageRef{}, fmt.Errorf("invalid image reference: %q", s)
	}
	var r ImageRef
	if i := strings.Index(s, "@"); i >= 0 {
		r.Digest, s = s[i+1:], s[:i]
		if !strings.HasPrefix(r.Digest, "sha256:") || len(r.Digest) != 71 {
			return ImageRef{}, fmt.Errorf("invalid digest in %q", s)
		}
	}
	if i := strings.LastIndex(s, ":"); i >= 0 && !strings.Contains(s[i:], "/") {
		r.Tag, s = s[i+1:], s[:i]
	}
	parts := strings.SplitN(s, "/", 2)
	if len(parts) == 2 && (strings.ContainsAny(parts[0], ".:") || parts[0] == "localhost") {
		r.Registry, r.Repository = parts[0], parts[1]
	} else {
		r.Registry, r.Repository = "docker.io", s
	}
	if r.Registry == "index.docker.io" || r.Registry == "registry-1.docker.io" {
		r.Registry = "docker.io"
	}
	if r.Registry == "docker.io" && !strings.Contains(r.Repository, "/") {
		r.Repository = "library/" + r.Repository
	}
	if r.Repository == "" || strings.ToLower(r.Repository) != r.Repository {
		return ImageRef{}, fmt.Errorf("invalid repository in %q", s)
	}
	if r.Tag == "" && r.Digest == "" {
		r.Tag = "latest"
	}
	return r, nil
}

// String writes the reference the way people write it (docker.io and
// library/ omitted).
func (r ImageRef) String() string {
	repo := r.Repository
	s := r.Registry + "/" + repo
	if r.Registry == "docker.io" {
		s = strings.TrimPrefix(repo, "library/")
	}
	if r.Tag != "" {
		s += ":" + r.Tag
	}
	if r.Digest != "" {
		s += "@" + r.Digest
	}
	return s
}

// Name is the reference without tag or digest.
func (r ImageRef) Name() string {
	return ImageRef{Registry: r.Registry, Repository: r.Repository}.String()
}

// Strategy is how a container is kept up to date.
type Strategy struct {
	// Kind: digest (same tag, new digest), semver (constraint), pattern
	// (regex over tags), pinned (never touched: a digest or a tag fixed by hand).
	Kind       string `json:"kind"`
	Constraint string `json:"constraint,omitempty"` // semver: "^1.2", "~1.2.3", ">=1.2 <2"
	Pattern    string `json:"pattern,omitempty"`    // pattern: Go regexp anchored on the whole tag
	// Auto is the biggest change applied without a person: none, digest,
	// patch, minor or major.
	Auto       string `json:"auto"`
	MinAgeDays int    `json:"minAgeDays"`
	// OneMajor: a person asked never to skip a major version of this image.
	OneMajor bool `json:"oneMajor,omitempty"`
	// Source says where the strategy came from: inferred, label or person.
	Source string `json:"source"`
	Reason string `json:"reason,omitempty"` // plain words: why this strategy
}

// Change kinds, from smallest to biggest.
var ChangeOrder = []string{"digest", "patch", "minor", "major", "other"}

// Candidate is a newer version found in the registry.
type Candidate struct {
	Tag     string    `json:"tag"`
	Digest  string    `json:"digest"`
	Created time.Time `json:"created"`
	Change  string    `json:"change"` // digest, patch, minor, major, other
}

// Manifest is what the registry says about one tag.
type Manifest struct {
	Digest  string            // manifest (or index) digest
	Created time.Time         // image config "created"; zero if unknown
	Labels  map[string]string // image config labels (org.opencontainers.image.source, …)
	Env     map[string]string // image config environment (PG_MAJOR, NEXTCLOUD_VERSION…)
}

// StopRule says which versions an update of an image can't jump over.
type StopRule struct {
	Kind string `json:"kind"` // major (one at a time) or versions (the ones the app names)
	Doc  string `json:"doc"`  // the page of the official documentation that says it
}

// Stop is the version that has to go before Target.
type Stop struct {
	Tag     string `json:"tag,omitempty"`
	Target  string `json:"target"`
	Left    int    `json:"left"`              // stops after this one, before Target
	Missing string `json:"missing,omitempty"` // the stop the registry doesn't have
	Text    string `json:"text"`
}

// RateLimitedError is a registry asking to wait. It is never an alert.
type RateLimitedError struct {
	Registry   string
	RetryAfter time.Time
}

func (e *RateLimitedError) Error() string {
	return fmt.Sprintf("%s limits queries; it will retry at %s", e.Registry, e.RetryAfter.Format("15:04"))
}

// NoAccessError: the registry says it has no such image, or won't show it
// (401/403/404). Without a credential for it, the image was built at home.
type NoAccessError struct {
	Registry, What string
	Status         int
}

func (e *NoAccessError) Error() string {
	if e.Status == 404 {
		return fmt.Sprintf("%s: %s does not exist (404)", e.Registry, e.What)
	}
	return fmt.Sprintf("%s: no access to %s (%d); is a credential needed?", e.Registry, e.What, e.Status)
}

// UndoFailedError: a change failed and putting things back failed too. The
// machine is in an unknown state: nothing retries it on its own.
type UndoFailedError struct {
	Err, Undo error
}

func (e *UndoFailedError) Error() string {
	return fmt.Sprintf("%v; putting back the previous state failed too: %v", e.Err, e.Undo)
}

func (e *UndoFailedError) Unwrap() error { return e.Err }

// Transient says whether err is a failure of the outside world (registry
// limit, network, a server's 5xx) that says nothing about the version being
// updated, so trying again later is reasonable. Typed errors decide first;
// the text is only read for what comes from docker/compose or the agent as a
// string. Access denied and «not found» are configuration, never transient.
func Transient(err error) bool {
	if err == nil {
		return false
	}
	var na *NoAccessError
	if errors.As(err, &na) {
		return false
	}
	var rl *RateLimitedError
	if errors.As(err, &rl) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var hs interface{ HTTPStatus() int }
	if errors.As(err, &hs) {
		return hs.HTTPStatus() == 429 || hs.HTTPStatus() >= 500
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return true
	}
	msg := err.Error()
	return !permanentRe.MatchString(msg) && transientRe.MatchString(msg)
}

var (
	permanentRe = regexp.MustCompile(`(?i)access denied|manifest unknown|not found|unauthorized|forbidden|\b40[134]\b`)
	transientRe = regexp.MustCompile(`(?i)retry-after|toomanyrequests|too many requests|\b429\b|rate limit|timeout|timed out|deadline exceeded|connection reset|connection refused|no such host|not_connected|bad gateway|service unavailable|gateway time-?out|internal server error|http status: 5\d\d`)
)

func IsRateLimited(err error) (*RateLimitedError, bool) {
	var rl *RateLimitedError
	ok := errors.As(err, &rl)
	return rl, ok
}

// Registry reads tags and manifests (cached, with backoff).
type Registry interface {
	Tags(ctx context.Context, ref ImageRef) ([]string, error)
	Resolve(ctx context.Context, ref ImageRef) (Manifest, error)
}

// ReleaseNotes for a version, from GitHub or Gitea-compatible releases.
type ReleaseNotes struct {
	URL    string `json:"url"`
	Title  string `json:"title"`
	Body   string `json:"-"`      // untrusted text; never shown as HTML
	Source string `json:"source"` // github, gitea
}

type NotesFetcher interface {
	// Notes returns nil, nil when there are none. sourceURL is the image's
	// org.opencontainers.image.source label (a repo URL) or "".
	Notes(ctx context.Context, sourceURL, tag string) (*ReleaseNotes, error)
}

// Assessment is the risk of an update. By says who judged it; the AI can
// only raise the heuristic's risk, never lower it.
type Assessment struct {
	Summary    string   `json:"summary"`
	Risk       string   `json:"risk"` // low, medium, high
	Breaking   []string `json:"breaking"`
	Migrations []string `json:"migrations"`
	NewEnv     []string `json:"newEnv"`
	By         string   `json:"by"` // heuristic, ai
}

type Assessor interface {
	Assess(ctx context.Context, image string, from, to Candidate, notes *ReleaseNotes) (Assessment, error)
}

// Location is where a container's image line lives in a git repo.
type Location struct {
	Repo    string `json:"repo"`   // owner/name on the git host
	Branch  string `json:"branch"` // usually main
	Path    string `json:"path"`   // compose file inside the repo
	Service string `json:"service"`
	Line    int    `json:"line"` // 1-based line of `image:`
}

// Change is a commit or pull request Farranest made.
type Change struct {
	Mode      string `json:"mode"` // commit, pr, pr_automerge
	Repo      string `json:"repo"`
	Branch    string `json:"branch"`
	CommitSHA string `json:"commitSha,omitempty"`
	CommitURL string `json:"commitUrl,omitempty"`
	PRNumber  int    `json:"prNumber,omitempty"`
	PRURL     string `json:"prUrl,omitempty"`
	// BaseSHA is the head of Branch when a multi-file PR started from it
	// (FixGit): restoring goes back to the files as they were there.
	BaseSHA string `json:"baseSha,omitempty"`
}

// ChangeStatus: for a PR, whether it is merged (and the merge commit).
type ChangeStatus struct {
	Merged    bool   `json:"merged"`
	Closed    bool   `json:"closed"`
	CommitSHA string `json:"commitSha,omitempty"`
}

// GitOps edits compose files in a git repo instead of the host.
type GitOps interface {
	// Locate finds the compose file of a container from its compose labels
	// (project working dir and config files). nil, nil: not in a repo.
	Locate(ctx context.Context, workingDir string, configFiles []string, service, image string) (*Location, error)
	// ChangeImage rewrites only the image line (tag or digest), keeping the
	// rest of the file byte for byte.
	ChangeImage(ctx context.Context, loc Location, from, to ImageRef, message, mode string) (Change, error)
	Status(ctx context.Context, ch Change) (ChangeStatus, error)
	// Revert makes a new commit (or PR) that undoes ch.
	Revert(ctx context.Context, ch Change, message string) (Change, error)
}

// InPlace updates a container on the host through the updater socket proxy
// (opt-in): pull, recreate with the same configuration, roll back.
type InPlace interface {
	Pull(ctx context.Context, ref ImageRef) (imageID string, err error)
	Recreate(ctx context.Context, containerID string, image ImageRef) (newContainerID, oldImageID string, err error)
	Rollback(ctx context.Context, containerID, oldImageID string) (newContainerID string, err error)
	// Recover ends a Recreate or a Rollback of the container called name, begun after
	// since, that Farranest did not live to see end. An error: the app may be
	// down and a person has to look.
	Recover(ctx context.Context, name string, since time.Time) (Recovery, error)
}

// Recovery is how Recover left the app. Only Image: nothing had changed.
type Recovery struct {
	NewID, OldImageID string // the new container is up, and what to go back to
	Restored          bool   // the previous container is back
	Image             string // the image ID the app runs now
}

// HostLocation is where a container's compose file lives on its machine,
// for apps whose compose is not in a repo (third-party apps).
type HostLocation struct {
	MachineID  int64    `json:"machineId"`
	Project    string   `json:"project"`
	WorkingDir string   `json:"workingDir"`
	Files      []string `json:"files"` // every compose file of the project, as docker compose got them
	// EnvFiles is what it was started with (--env-file); empty: Compose reads
	// the .env of WorkingDir without being told.
	EnvFiles []string `json:"envFiles,omitempty"`
	Path     string   `json:"path"` // the one with the service's image: line
	Service  string   `json:"service"`
	Line     int      `json:"line"` // 1-based; 0 with a NeedsPerson error: Farranest can't edit it
}

// HostEdit is a change Farranest wrote to files on a machine. Its agent keeps the
// previous contents under ID until Forget.
type HostEdit struct {
	ID        string            `json:"id"`
	MachineID int64             `json:"machineId"`
	After     map[string]string `json:"after"` // path → hex sha256 written
}

// HostCompose changes compose and .env files on a machine through its agent
// and brings one service up again (docker compose pull + up -d --no-deps).
type HostCompose interface {
	// Locate finds the compose file with the service's image line. nil, nil:
	// the container isn't from a compose project the agent may change.
	Locate(ctx context.Context, machineID int64, project, workingDir string, configFiles []string, service, image string) (*HostLocation, error)
	// EnvFiles returns the full paths of the --env-file files of loc's project
	// once its agent can start the app with them; a gitops.NeedsPersonError
	// says why it can't.
	EnvFiles(ctx context.Context, loc HostLocation, files []string) ([]string, error)
	// ReadFile: RepoFile.SHA is the hex sha256 of the content.
	ReadFile(ctx context.Context, machineID int64, path string) (*RepoFile, error)
	// WriteFiles writes files whose SHA is still the one they were read with.
	WriteFiles(ctx context.Context, machineID int64, id string, files []RepoFile) (HostEdit, error)
	// Restore puts the files of e back as they were; it refuses a file
	// someone changed after Farranest wrote it. An edit the agent never
	// wrote is nothing to put back: nil.
	Restore(ctx context.Context, e HostEdit) error
	Forget(ctx context.Context, e HostEdit) error
	// Up pulls and recreates the service. retagFrom (name@sha256:…), when
	// set, is put back under the service's tag instead of pulling: the way
	// back from an update that kept the tag.
	Up(ctx context.Context, loc HostLocation, retagFrom, retagTo string) error
	// Snapshot copies the app's data before a version change: the folders
	// the project's containers mount inside compose.roots and its named
	// volumes, with the project stopped. More than max bytes: an error.
	// What it leaves out is in LeftOut, also when nothing was copied.
	Snapshot(ctx context.Context, loc HostLocation, id string, max int64) (Snapshot, error)
	// RestoreSnapshot puts the copy back over those folders and starts the
	// project's other services; loc.Service stays down for Up.
	RestoreSnapshot(ctx context.Context, loc HostLocation, s Snapshot) error
	ForgetSnapshot(ctx context.Context, s Snapshot) error
}

// Snapshot is a copy of an app's data an update keeps until it is judged good.
type Snapshot struct {
	ID        string   `json:"id"`
	MachineID int64    `json:"machineId"`
	Paths     []string `json:"paths"`
	Bytes     int64    `json:"bytes"`
	// LeftOut: the folders the app can write to that are not in the copy; nil
	// when the machine's agent is too old to tell.
	LeftOut []string `json:"leftOut"`
	Dir     string   `json:"dir,omitempty"` // on the machine
}

// --- Phase 6: the update assistant (ARCHITECTURE.md, "Update assistant") ---

// Masked replaces a secret value wherever the AI or the person would see it.
const Masked = redact.Masked

// ErrAIOff: the AI isn't configured or is turned off.
var ErrAIOff = errors.New("AI is off or not configured (Settings → AI)")

// RepoFile is one file read from a repo.
type RepoFile struct {
	Path    string
	Content []byte
	SHA     string // blob sha, needed to write it back
}

// FixGit is what a GitOps may also do for fix proposals: read the files next
// to a compose and propose a change of several files, always as a pull
// request a person merges.
type FixGit interface {
	// ReadFile returns nil, nil when the file doesn't exist.
	ReadFile(ctx context.Context, repo, branch, path string) (*RepoFile, error)
	// ProposeFiles commits files (with the SHAs they were read with) on a new
	// branch named like branchHint and opens a pull request into base. It
	// never writes to base. Change.BaseSHA is the head of base it started from.
	ProposeFiles(ctx context.Context, repo, base, branchHint string, files []RepoFile, title, body string) (Change, error)
	// RestoreFiles commits to ch.Branch the files of expect as they were at
	// ch.BaseSHA. It refuses if any of them changed since: expect maps each
	// path to the hex sha256 of the content Farranest wrote.
	RestoreFiles(ctx context.Context, ch Change, expect map[string]string, message string) (Change, error)
}

// FixFile is a file the AI sees, with secrets masked.
type FixFile struct {
	Path    string `json:"path"`
	Kind    string `json:"kind"` // compose, env
	Content string `json:"content"`
}

// FixRequest is everything the AI gets to propose a fix. Diagnosis, Logs and
// Notes are untrusted text.
type FixRequest struct {
	Image     string
	Service   string
	FromTag   string // the version it went back to
	ToTag     string // the version that failed
	Diagnosis string
	Logs      []string
	Notes     string
	Files     []FixFile
	// For the agent's activity: the update in a line, its page, and the
	// object a correction refers to (internal/perfiles).
	Subject, Link, Ref string
}

type FixEdit struct {
	File    string `json:"file"`
	Find    string `json:"find"`
	Replace string `json:"replace"`
}

type FixEnv struct {
	File  string `json:"file"`
	Key   string `json:"key"`
	Value string `json:"value"`
}

// FixAnswer is the AI's proposal, already parsed (not yet validated against
// the files).
type FixAnswer struct {
	Explanation string    `json:"explanation"`
	Confidence  string    `json:"confidence"` // low, medium, high
	Edits       []FixEdit `json:"edits"`
	Env         []FixEnv  `json:"env"`
	Model       string    `json:"model,omitempty"`
}

// Fixer asks the AI for a fix. ErrAIOff when there is no AI.
type Fixer interface {
	ProposeFix(ctx context.Context, req FixRequest) (FixAnswer, error)
}
