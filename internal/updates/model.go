// Package updates keeps containers up to date (ARCHITECTURE.md, "Phase 5:
// Updates"): it checks registries, decides what may be applied alone,
// applies through GitOps (a commit or PR in a git repo) or in place, verifies,
// and reverts on failure. It only sees the interfaces in internal/upd.
package updates

import (
	"context"
	"time"

	"github.com/farravid/farranest/internal/upd"
)

// Target is a running container as the orchestrator needs it.
type Target struct {
	ID          string // "<machineId>:<name>"
	MachineID   int64
	Local       bool // on the hub's own host (in-place possible)
	Name        string
	Image       string            // as configured: ghcr.io/x/y:tag (or @sha256)
	Digests     []string          // repo digests of the running image: "repo@sha256:…"
	Labels      map[string]string // compose and farranest.update.* labels
	State       string            // running, exited…
	Health      string            // healthy, unhealthy, starting or ""
	ServiceID   *int64
	ServiceName string // the Home service's name when ServiceID is set
	MonitorID   *int64
	// NetworkFor: containers that use this one's network (network_mode:
	// service:/container:). Recreating it leaves them without network.
	NetworkFor []string
}

// Inventory lists containers and their recent logs.
type Inventory interface {
	Targets(ctx context.Context) ([]Target, error)
	Logs(ctx context.Context, id string, n int) ([]LogLine, error)
}

type LogLine struct {
	T    time.Time
	Line string
}

type Version struct {
	Tag    string `json:"tag"`
	Digest string `json:"digest"`
}

// Sighting is when a check first found an image.
type Sighting struct {
	Digest string    `json:"digest"`
	At     time.Time `json:"at"`
}

type Available struct {
	Tag     string    `json:"tag"`
	Digest  string    `json:"digest"`
	Created time.Time `json:"created"`
	AgeDays float64   `json:"ageDays"`
	Change  string    `json:"change"`
	// Database: it changes the major version of a database.
	Database *Database `json:"database,omitempty"`
}

type Ref struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type RepoInfo struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Path   string `json:"path"`
	Mode   string `json:"mode"`
}

// ComposeInfo: the compose file on the host that says a third-party app's
// version (Source "compose").
type ComposeInfo struct {
	Path    string `json:"path"`
	Service string `json:"service"`
	Line    int    `json:"line"`
}

// Item is the API view of one container (contract UpdateItem).
type Item struct {
	ContainerID   string       `json:"containerId"`
	Name          string       `json:"name"`
	MachineID     int64        `json:"machineId"`
	Image         string       `json:"image"`
	CurrentTag    string       `json:"currentTag"`
	CurrentDigest string       `json:"currentDigest"`
	Service       *Ref         `json:"service"`
	Strategy      upd.Strategy `json:"strategy"`
	Source        string       `json:"source"` // gitops | compose | inplace
	Repo          *RepoInfo    `json:"repo"`
	Compose       *ComposeInfo `json:"compose"`
	Available     *Available   `json:"available"`
	// Beyond: the newest version in the registry when the strategy keeps it
	// out (a 0.x minor, a major). Shown, never applied alone; a person can.
	Beyond *Beyond `json:"beyond"`
	// Stop: the mandatory version that goes before the newest one. StopRule is
	// the rule its image is born with (a person's own is in Strategy.OneMajor).
	Stop       *upd.Stop       `json:"stop,omitempty"`
	StopRule   *upd.StopRule   `json:"stopRule,omitempty"`
	EligibleAt *time.Time      `json:"eligibleAt"`
	Assessment *upd.Assessment `json:"assessment"`
	NotesURL   *string         `json:"notesUrl"`
	State      string          `json:"state"`
	LastCheck  *time.Time      `json:"lastCheck"`
	RetryAt    *time.Time      `json:"retryAt"`
	Error      *string         `json:"error"`
	RunID      *int64          `json:"runId"`
	// FirstSeen is kept from one check to the next, through failed ones: the
	// minimum age of an image with no believable date counts from it.
	FirstSeen *Sighting `json:"firstSeen,omitempty"`
	// Policy extras shown in the editor.
	VerifySeconds int    `json:"verifySeconds"`
	SkippedTag    string `json:"skippedTag,omitempty"`

	seq int64 // when its evaluation started, see store
}

type Beyond struct {
	Tag    string `json:"tag"`
	Change string `json:"change"`
	// Held: why a major the strategy allows waits for a person, while the
	// versions of the current major go on ("" when the strategy keeps it out).
	Held       string          `json:"held,omitempty"`
	Digest     string          `json:"digest,omitempty"`
	Assessment *upd.Assessment `json:"assessment,omitempty"`
	Database   *Database       `json:"database,omitempty"`
}

// Item states.
const (
	StUpToDate = "up_to_date"
	// StSkipped: there is a newer version, but a person skipped it (or went
	// back from it). It shows, and never applies alone.
	StSkipped    = "skipped"
	StAvailable  = "available"
	StWaitingAge = "waiting_age"
	StAwaiting   = "awaiting_approval"
	StScheduled  = "scheduled"
	StInProgress = "in_progress"
	StFailed     = "failed"
	StPinned     = "pinned"
	StRateLimit  = "rate_limited"
	StError      = "error"
	StDisabled   = "disabled"
)

type Commit struct {
	SHA string `json:"sha"`
	URL string `json:"url"`
}

type PR struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	State  string `json:"state"` // open, merged, closed
}

type Step struct {
	Name    string     `json:"name"`
	Status  string     `json:"status"` // pending, running, ok, failed, skipped
	At      *time.Time `json:"at"`
	Message string     `json:"message"`
}

// Run is one update or revert (contract UpdateRun).
type Run struct {
	ID           int64           `json:"id"`
	ContainerID  string          `json:"containerId"`
	Name         string          `json:"name"`
	From         Version         `json:"from"`
	To           Version         `json:"to"`
	Mode         string          `json:"mode"` // commit, pr, pr_automerge, inplace, compose
	Actor        string          `json:"actor"`
	ActorKind    string          `json:"actorKind"`
	State        string          `json:"state"`
	StartedAt    time.Time       `json:"startedAt"`
	EndedAt      *time.Time      `json:"endedAt"`
	Assessment   *upd.Assessment `json:"assessment"`
	NotesURL     *string         `json:"notesUrl"`
	Commit       *Commit         `json:"commit"`
	PR           *PR             `json:"pr"`
	RevertCommit *Commit         `json:"revertCommit"`
	Steps        []Step          `json:"steps"`
	Diagnosis    *string         `json:"diagnosis"`
	RevertOf     *int64          `json:"revertOf,omitempty"` // "revert to this version": the run whose "from" this restores
	// VerifySeconds is the verification window (the UI's countdown).
	VerifySeconds int `json:"verifySeconds,omitempty"`
	// Fix: the AI's fix proposed for this failed run, or the fix this run
	// opens as a PR (FixID). Filled when read.
	Fix   *FixRef `json:"fix"`
	FixID int64   `json:"fixId,omitempty"`
	// PilotID is the autopilot action this run carries out (phase 8).
	PilotID int64 `json:"pilotId,omitempty"`

	// Internal, persisted with the run so a restart can finish a revert.
	Change     *upd.Change `json:"change,omitempty"`
	OldImageID string      `json:"oldImageId,omitempty"`
	NewID      string      `json:"newContainerId,omitempty"`
	// compose mode: where the compose is and what Farranest wrote (to restore it).
	HostLoc  *upd.HostLocation `json:"hostLocation,omitempty"`
	HostEdit *upd.HostEdit     `json:"hostEdit,omitempty"`
	// KeptNew: a compose run that changed version and failed stays on the new
	// version (it may have migrated its data); a fix goes forward from there.
	KeptNew bool `json:"keptNewVersion,omitempty"`
	// Superseded: the tag moved to another image before anything changed.
	// Not a failure of that version: no alert, and it may be tried again.
	Superseded bool `json:"superseded,omitempty"`
	// Database: the major version of a database it changes. Without a copy of
	// the data it stops before touching anything.
	Database *Database `json:"database,omitempty"`
	// Transient: the image pull failed for a reason that has nothing to do
	// with the version (registry rate limit, network). lastFailedFor lets the
	// next window try again, up to maxTransientTries times, and the AI fix
	// (which can only edit compose/.env) isn't asked.
	Transient bool `json:"transient,omitempty"`
	// ErrorBaseline: error lines per minute in the logs before applying, for
	// the agent's look a day later.
	ErrorBaseline float64 `json:"errorBaseline,omitempty"`
	Maintenance   int64   `json:"maintenanceId,omitempty"`
	// Group is its groupKey when it started, for when the container is missing
	// from the list.
	Group string `json:"group,omitempty"`
	// ChangeKind: patch, minor, major, other or digest.
	ChangeKind string `json:"changeKind,omitempty"`
	// Snapshot: the copy of the app's data taken before changing version,
	// until the update is judged good or the copy is put back (backup.go).
	Snapshot *upd.Snapshot `json:"snapshot,omitempty"`
	// DataBack: that copy is back in place, so going back must not repeat it
	// over what the old version wrote since.
	DataBack bool `json:"dataBack,omitempty"`
}

// Run states.
const (
	RPlanned      = "planned"
	RAwaiting     = "awaiting_approval"
	RHook         = "hook" // the pre-update runbook, removed on 4 Dec 2026; old runs may still say it
	RApplying     = "applying"
	RPROpen       = "pr_open"
	RDeploying    = "deploying"
	RVerifying    = "verifying"
	RSucceeded    = "succeeded"
	RFailed       = "failed"
	RReverted     = "reverted"
	RRevertFailed = "revert_failed"
)

func finished(state string) bool {
	switch state {
	case RSucceeded, RFailed, RReverted, RRevertFailed:
		return true
	}
	return false
}

// Policy is what a person set for a container.
type Policy struct {
	Strategy      *upd.Strategy `json:"strategy"`
	VerifySeconds int           `json:"verifySeconds"`
	SkipTag       string        `json:"skipTag"`
}

// PolicyInput is PUT /updates/{id}/policy.
type PolicyInput struct {
	Kind          string `json:"kind"`
	Constraint    string `json:"constraint"`
	Pattern       string `json:"pattern"`
	Auto          string `json:"auto"`
	MinAgeDays    *int   `json:"minAgeDays"`
	OneMajor      bool   `json:"oneMajor"`
	VerifySeconds int    `json:"verifySeconds"`
	// Reset drops the person's strategy and goes back to the inferred one.
	Reset bool `json:"reset"`
}

// Who started something.
type Actor struct {
	Name string // audit actor: "sam", "key:hermes", "system"
	Kind string // user, apikey, system
	// PilotID: the autopilot action this update carries out (told how it ended).
	PilotID int64
}

var System = Actor{Name: "system", Kind: "system"}
