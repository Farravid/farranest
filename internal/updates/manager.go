package updates

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/gitops"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/upd"
	"github.com/farravid/farranest/internal/versions"

	"github.com/farravid/farranest/internal/pilotgate"
)

// Manager is the phase-5 orchestrator.
type Manager struct {
	DB        *sql.DB
	Settings  func() settings.Updates
	Airgapped func() bool
	Inventory Inventory
	Registry  upd.Registry
	Notes     upd.NotesFetcher // nil: no release notes
	Assessor  upd.Assessor     // nil: no assessment (risk unknown → medium)
	Fixer     upd.Fixer        // nil: no fix proposals (phase 6)
	// Agents asks the update agent (agent.go) and takes note of the
	// corrections a person makes to it (internal/agentes). nil or an error:
	// the rules alone decide.
	Agents perfiles.Runner
	// GitOps and InPlace may be nil (git host not configured / updater proxy off).
	GitOps  func() upd.GitOps
	InPlace func() upd.InPlace
	// Host changes the compose of third-party apps on their machine (nil: off).
	Host func() upd.HostCompose
	// ListedAt is when a machine's containers were last reported since Farranest
	// started (nil: the list is always current).
	ListedAt func(machine int64) time.Time
	// Doer runs runbooks (pre-update hook) and maintenance windows.
	Doer caller.Doer
	// MonitorStatus is a monitor's current status (up, degraded, down…), the
	// real one also inside a maintenance window.
	MonitorStatus func(id int64) (string, bool)
	Notify        func(n notify.Notification)
	Publish       func(event string, data any)
	Audit         func(ctx context.Context, actor, action, target, summary string, undo *audit.Undo)
	Review        *review.Store
	Log           *slog.Logger
	PublicURL     func() string
	// Enable turns settings.updates.enabled on (review "Check for updates?").
	Enable func(ctx context.Context, actor string) error
	// Gate is the autopilot (phase 8): updates Farranest starts on its own ask it
	// first. Nil: they start as before.
	Gate pilotgate.Gate
	// ReadOnly (FARRANEST_READ_ONLY): look for updates, never apply or revert.
	ReadOnly bool
	// DefaultAuto (FARRANEST_UPDATES_AUTO) replaces the inferred «patch» for
	// containers without update labels; "" keeps it.
	DefaultAuto string

	// Strategy logic (internal/versions).
	Infer                  func(ref upd.ImageRef, labels map[string]string) upd.Strategy
	Select                 func(current upd.ImageRef, s upd.Strategy, tags []string) []string
	Newest                 func(current upd.ImageRef, tags []string) string
	IsVersion              func(tag string) bool
	MajorStarts            func(current upd.ImageRef, to string, tags []string) []string
	Classify               func(from, to string) string
	AllowedWithoutApproval func(s upd.Strategy, change string, isDB bool) bool
	Eligible               func(created time.Time, minAgeDays int, now time.Time) (bool, time.Time)
	IsDatabase             func(repo string) bool

	// Unit scales every duration in settings (seconds); tests use milliseconds.
	Unit      time.Duration
	PollEvery time.Duration
	Now       func() time.Time

	mu sync.Mutex
	// bg counts the runs and fixes started in the background, so a caller
	// that closes the database first can wait for them (Wait).
	bg      sync.WaitGroup
	startMu sync.Mutex // one run planned at a time: check-then-insert
	items   map[string]*Item
	seq     int64            // evaluations started
	running map[int64]string // runs in progress → their group (groupKey), and what Hold gave, below zero
	holds   int64            // last id of Hold
	keys    map[int64]string // queued runs → their group, read once
	queue   []int64
	rerun   map[int64]bool // asked for again while running: queued again when it ends
	base    context.Context
	wake    chan struct{}
	started bool
}

var ErrNotFound = errors.New("not_found")

// ErrBusy: another update is running; the new one waits its turn.
type ApplyError struct {
	Code, Message string
}

func (e *ApplyError) Error() string { return e.Message }

var errReadOnly = &ApplyError{"read_only", "Farranest is in read-only mode (FARRANEST_READ_ONLY)"}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) unit() time.Duration {
	if m.Unit > 0 {
		return m.Unit
	}
	return time.Second
}

func (m *Manager) poll() time.Duration {
	if m.PollEvery > 0 {
		return m.PollEvery
	}
	return 5 * time.Second
}

func (m *Manager) log() *slog.Logger {
	if m.Log != nil {
		return m.Log
	}
	return slog.Default()
}

func (m *Manager) publish(ev string, data any) {
	if m.Publish != nil {
		m.Publish(ev, data)
	}
}

func (m *Manager) audit(ctx context.Context, actor, action, target, summary string) {
	m.auditUndo(ctx, actor, action, target, summary, nil)
}

func (m *Manager) auditUndo(ctx context.Context, actor, action, target, summary string, undo *audit.Undo) {
	if m.Audit != nil {
		m.Audit(ctx, actor, action, target, summary, undo)
	}
}

func (m *Manager) init() {
	if m.items == nil {
		m.items = map[string]*Item{}
		m.wake = make(chan struct{}, 1)
		m.running = map[int64]string{}
		m.keys = map[int64]string{}
		m.rerun = map[int64]bool{}
	}
}

// Start loads the last checks, finishes runs interrupted by a restart, and
// runs the check loop.
func (m *Manager) Start(ctx context.Context) {
	m.mu.Lock()
	m.init()
	m.base = ctx
	m.started = true
	m.mu.Unlock()
	m.loadItems(ctx)
	m.resumeRuns(ctx)
	m.askToEnable(ctx)
	go m.loop(ctx)
	go m.watchPRs(ctx)
	go m.windowLoop(ctx)
	go m.dayLoop(ctx)
}

// CheckNow wakes the loop (POST /updates/check).
func (m *Manager) CheckNow() {
	m.mu.Lock()
	m.init()
	m.mu.Unlock()
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *Manager) loop(ctx context.Context) {
	// First check soon after start, then every checkEveryMinutes ± 10 %.
	next := 20 * time.Second
	if m.Unit > 0 && m.Unit < time.Second {
		next = m.poll()
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(next):
		case <-m.wake:
		}
		m.Check(ctx)
		every := time.Duration(max(m.Settings().CheckEveryMinutes, 15)) * time.Minute
		next = every + time.Duration(rand.Int64N(int64(every/5))) - every/10
	}
}

// Check evaluates every container once and starts automatic updates that are
// allowed, eligible and inside a window.
func (m *Manager) Check(ctx context.Context) {
	set := m.Settings()
	targets, err := m.Inventory.Targets(ctx)
	if err != nil {
		m.log().Warn("updates: could not read the container list", "err", err)
		return
	}
	seen := map[string]bool{}
	var checked []*Item
	for _, t := range targets {
		seen[t.ID] = true
		it := m.evaluate(ctx, t, set)
		m.store(ctx, it)
		checked = append(checked, it)
	}
	m.noticeBeyond(ctx, checked)
	m.mu.Lock()
	var gone []string
	for id := range m.items {
		if !seen[id] {
			delete(m.items, id)
			gone = append(gone, id)
		}
	}
	m.mu.Unlock()
	// Also the stored rows, or they come back on the next start.
	rows, err := m.DB.QueryContext(ctx, `SELECT container_id FROM update_items`)
	if err == nil {
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil && !seen[id] {
				gone = append(gone, id)
			}
		}
		rows.Close()
	}
	for _, id := range gone {
		m.DB.ExecContext(ctx, `DELETE FROM update_items WHERE container_id=?`, id)
	}
	m.withdrawGone(ctx)
	m.publish("update", map[string]any{"checked": true})
	if set.Enabled && !m.airgapped() {
		m.autoApply(ctx, targets)
	}
}

func (m *Manager) airgapped() bool { return m.Airgapped != nil && m.Airgapped() }

// strategy is the person's override, else the inferred one, with the default
// minimum age filled in.
func (m *Manager) strategy(ref upd.ImageRef, labels map[string]string, p Policy, set settings.Updates) upd.Strategy {
	var s upd.Strategy
	if p.Strategy != nil {
		s = *p.Strategy
		s.Source = "person"
	} else {
		s = m.Infer(ref, labels)
		if labels["farranest.update.min-age"] == "" {
			s.MinAgeDays = set.MinAgeDays
		}
		switch {
		case m.DefaultAuto == "" || s.Kind == "pinned" || labels["farranest.update.auto"] != "":
		case s.Source == "inferred":
			s.Auto = m.DefaultAuto
			if m.DefaultAuto == "none" {
				s.Reason = fmt.Sprintf("%s Without update labels: it only notifies (FARRANEST_UPDATES_AUTO=none).", s.Reason)
			}
			if m.DefaultAuto == "major" && s.Kind == "semver" && !m.isDB(ref) {
				// Majors too, so the inferred "^x.y.z" would hide them. A
				// database keeps its patch-only rule: a major needs a data
				// migration that recreating the container doesn't do.
				s.Constraint = "*"
				s.Reason = "Semantic version: any newer version; a major change only if the AI deems it safe."
			}
		case autoRank[m.DefaultAuto] > autoRank[s.Auto]:
			// Carried over from WUD: FARRANEST_UPDATES_AUTO is the floor
			// (everything alone except majors).
			s.Auto = m.DefaultAuto
			s.Reason = fmt.Sprintf("%s Because of FARRANEST_UPDATES_AUTO, it updates by itself up to %s changes.", s.Reason, m.DefaultAuto)
		}
	}
	if ref.Digest != "" {
		// A digest written by hand is never touched, whatever else says.
		s = upd.Strategy{Kind: "pinned", Auto: "none", Source: "inferred", Reason: "The image is pinned to a digest (@sha256) in the compose file: Farranest does not touch it."}
	}
	return s
}

func localDigest(t Target, ref upd.ImageRef) string {
	for _, d := range t.Digests {
		if i := strings.LastIndex(d, "@"); i >= 0 {
			name := d[:i]
			if r, err := upd.ParseImageRef(name); err == nil && r.Registry == ref.Registry && r.Repository == ref.Repository {
				return d[i+1:]
			}
		}
	}
	if len(t.Digests) > 0 {
		if i := strings.LastIndex(t.Digests[0], "@"); i >= 0 {
			return t.Digests[0][i+1:]
		}
	}
	return ""
}

// evaluate is one container's check: strategy, candidate, assessment, state.
func (m *Manager) evaluate(ctx context.Context, t Target, set settings.Updates) *Item {
	now := m.now()
	m.mu.Lock()
	m.seq++
	seq := m.seq
	m.mu.Unlock()
	it := &Item{ContainerID: t.ID, Name: t.Name, MachineID: t.MachineID, Image: t.Image, Source: "inplace", LastCheck: &now, seq: seq}
	pol := m.policy(ctx, t.ID)
	it.VerifySeconds, it.SkippedTag = pol.VerifySeconds, pol.SkipTag
	if prev := m.cached(t.ID); prev != nil {
		it.FirstSeen = prev.FirstSeen
	}
	if t.ServiceID != nil {
		name := t.ServiceName
		if name == "" {
			name = t.Name
		}
		it.Service = &Ref{ID: *t.ServiceID, Name: name}
	}
	if run := m.activeRunFor(ctx, t.ID); run != nil {
		it.RunID = &run.ID
	}
	ref, err := upd.ParseImageRef(t.Image)
	if err != nil {
		msg := fmt.Sprintf("The image has a name Farranest does not understand: %s", t.Image)
		it.State, it.Error = StError, &msg
		return it
	}
	it.CurrentTag, it.CurrentDigest = ref.Tag, localDigest(t, ref)
	it.Strategy = m.strategy(ref, t.Labels, pol, set)
	if isSelf(t) {
		it.Strategy = upd.Strategy{Kind: "pinned", Auto: "none", Source: "label",
			Reason: "It is part of Farranest (farranest.self): it does not update itself; it is updated with its deployment."}
	}
	if len(t.NetworkFor) > 0 && it.Strategy.Auto != "none" && pol.Strategy == nil {
		it.Strategy.Auto = "none"
		it.Strategy.Reason = fmt.Sprintf("%s It does not update by itself: %s use its network and recreating it leaves them without a network.", it.Strategy.Reason, strings.Join(t.NetworkFor, ", "))
	}
	it.StopRule = versions.StopRule(ref.Repository)
	loc, hl, manual, unsure := m.where(ctx, t)
	if loc != nil {
		it.Source = "gitops"
		it.Repo = &RepoInfo{Repo: loc.Repo, Branch: loc.Branch, Path: loc.Path, Mode: set.DefaultMode}
	} else if hl != nil {
		it.Source = "compose"
		it.Compose = &ComposeInfo{Path: hl.Path, Service: hl.Service, Line: hl.Line}
	}
	if it.RunID != nil {
		it.State = StInProgress
		return it
	}
	if it.Strategy.Kind == "pinned" {
		it.State = StPinned
		return it
	}
	if !set.Enabled || m.airgapped() {
		it.State = StDisabled
		return it
	}
	if isLocalRegistry(ref.Registry) {
		it.Strategy = homeBuilt(ref.Registry)
		it.State = StPinned
		return it
	}
	cand, manifest, newest, err := m.candidate(ctx, ref, it)
	heldStop := ""
	if err == nil && cand != nil {
		var stop *upd.Stop
		if stop, heldStop, err = m.movingStop(ctx, ref, it.Strategy, it.CurrentDigest, manifest); stop != nil {
			it.Stop = stop
			msg := stop.Text
			if stop.Tag != "" {
				msg = fmt.Sprintf("Tag %s now carries version %s, which skips a mandatory stop: write %s in its compose file first.", ref.Tag, stop.Target, stop.Tag)
			}
			it.State, it.Error = StError, &msg
			return it
		}
	}
	var db *Database
	if err == nil && cand != nil {
		if db, err = m.dbMajor(ctx, ref, it.CurrentDigest, cand.Tag, manifest); db != nil {
			db.NoCopy = it.Source != "compose"
			cand.Change = "major"
		}
	}
	var na *upd.NoAccessError
	if errors.As(err, &na) && !hasCred(set, ref.Registry) {
		it.Strategy = homeBuilt(ref.Registry)
		it.State = StPinned
		return it
	}
	if rl, ok := upd.IsRateLimited(err); ok {
		// Never an alert: the registry asked to wait.
		it.State, it.RetryAt = StRateLimit, &rl.RetryAfter
		msg := rl.Error()
		it.Error = &msg
		if prev := m.cached(t.ID); prev != nil && prev.Available != nil {
			it.Available, it.Assessment, it.NotesURL = prev.Available, prev.Assessment, prev.NotesURL
		}
		if prev := m.cached(t.ID); prev != nil {
			it.Beyond, it.Stop = prev.Beyond, prev.Stop
		}
		return it
	}
	if s := isMissingStop(err); s != nil {
		it.Stop = s
	}
	if err != nil {
		msg := err.Error()
		it.State, it.Error = StError, &msg
		return it
	}
	if it.Strategy.Kind == "digest" {
		newest = m.pastTag(ctx, ref, it)
	}
	if cand != nil && cand.Change == "major" {
		// Without a WUD range the newest allowed is often a major: while it
		// waits for a person, the current major's versions go on.
		skip := cand.Tag == pol.SkipTag
		if a, _ := m.assess(ctx, ref, Version{Tag: ref.Tag, Digest: it.CurrentDigest}, *cand, manifest); skip || db != nil || needsPerson(a, cand.Change) {
			if alt, amf, err := m.inMajor(ctx, ref, it); err == nil && alt != nil {
				it.Beyond = &Beyond{Tag: cand.Tag, Change: cand.Change, Held: heldWhy(skip, db), Digest: cand.Digest, Assessment: a, Database: db}
				cand, manifest, db = alt, amf, nil
			}
		}
	}
	if it.Beyond == nil && newest != "" && (cand == nil || newest != cand.Tag) {
		it.Beyond = &Beyond{Tag: newest, Change: m.Classify(ref.Tag, newest)}
		if bdb, err := m.dbMajor(ctx, ref, it.CurrentDigest, newest, nil); err == nil && bdb != nil {
			bdb.NoCopy = it.Source != "compose"
			it.Beyond.Change, it.Beyond.Database = "major", bdb
		}
	}
	if cand == nil {
		it.State = StUpToDate
		return it
	}
	if f := it.FirstSeen; f == nil || f.Digest != cand.Digest || f.At.After(now) {
		it.FirstSeen = &Sighting{Digest: cand.Digest, At: now}
	}
	// Reproducible builds date their images 1970 or 1980: such a date, like a
	// missing or a future one, says nothing of when it was published.
	since := cand.Created
	if since.Year() < 2000 || since.After(now) {
		since = it.FirstSeen.At
	}
	age := now.Sub(since).Hours() / 24
	it.Available = &Available{Tag: cand.Tag, Digest: cand.Digest, Created: cand.Created, AgeDays: float64(int(age*10)) / 10, Change: cand.Change, Database: db}
	if cand.Tag == pol.SkipTag && cand.Change != "digest" || pol.SkipTag == skippedImage(cand.Tag, cand.Digest) {
		// Skipped, not hidden: "up to date" here made a newer version invisible.
		it.State = StSkipped
		if last := m.lastFailedFor(ctx, t.ID); last != nil && last.To.Tag == cand.Tag {
			it.State = StFailed
		}
		return it
	}
	sameTag := cand.Tag == ref.Tag
	if sameTag && it.Source == "gitops" {
		// Same tag, new digest: the compose in git doesn't change, so it is
		// applied in place (docs/architecture/updates.md).
		// A host compose still goes through compose: pull + up keeps it the truth.
		it.Source = "inplace"
	}
	if manual != "" && !sameTag {
		msg := fmt.Sprintf("There is a new version (%s), but Farranest cannot change this container's compose file (%s): update it by hand.", cand.Tag, manual)
		it.State, it.Error = StError, &msg
		return it
	}
	a, notesURL := m.assess(ctx, ref, Version{Tag: ref.Tag, Digest: it.CurrentDigest}, *cand, manifest)
	it.Assessment, it.NotesURL = a, notesURL
	if last := m.lastFailedFor(ctx, t.ID); last != nil && last.To.Tag == cand.Tag && last.To.Digest == cand.Digest {
		it.State = StFailed
		return it
	}
	ok, at := m.Eligible(since, it.Strategy.MinAgeDays, now)
	switch {
	case !ok:
		it.State, it.EligibleAt = StWaitingAge, &at
	case heldStop != "":
		it.State, it.Error = StAwaiting, &heldStop
	case db != nil || needsPerson(a, cand.Change):
		it.State = StAwaiting
	case !m.AllowedWithoutApproval(it.Strategy, cand.Change, m.isDB(ref)):
		it.State = StAvailable
	case unsure != nil && cand.Change != "digest":
		// the git host or the agent didn't answer: nobody knows where the version
		// is written, so it doesn't go alone this time (start would refuse
		// it on every pass of the window); the next check looks again.
		msg := fmt.Sprintf("Could not read the compose file now (%s); it will be retried at the next check", unsure)
		it.State, it.Error = StAvailable, &msg
	default:
		it.State = StScheduled
		if next := nextWindow(set.Windows, now); !next.IsZero() {
			it.EligibleAt = &next
		}
		if h := m.held(ctx, t.ID, cand.Tag); h != "" {
			it.State, it.Error, it.EligibleAt = StAwaiting, &h, nil
		}
	}
	return it
}

// unschedule takes an update out of the automatic ones until the next check:
// Farranest tried to start it and couldn't, and trying again on every 5-minute
// pass would only spend the pilot's actions.
func (m *Manager) unschedule(ctx context.Context, id, why string) {
	it := m.cached(id)
	if it == nil || it.State != StScheduled {
		return
	}
	msg := fmt.Sprintf("Could not start by itself: %s. It will be retried at the next check", why)
	it.State, it.Error, it.EligibleAt = StAvailable, &msg, nil
	m.store(ctx, it)
	m.publish("update", map[string]any{"containerId": id})
}

// isSelf: Farranest's own containers. Recreating the proxy the request goes
// through stops it halfway (and Farranest itself dies mid-swap): it stays stopped.
func isSelf(t Target) bool { return t.Labels["farranest.self"] == "true" }

var autoRank = map[string]int{"": 0, "none": 0, "digest": 1, "patch": 2, "minor": 3, "major": 4}

// isLocalRegistry: the homelab's own registry holds images built at home.
func isLocalRegistry(host string) bool {
	h, _, _ := strings.Cut(host, ":")
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

func hasCred(set settings.Updates, host string) bool {
	for _, c := range set.Registries {
		if strings.EqualFold(c.Host, host) {
			return true
		}
	}
	return false
}

// homeBuilt is the strategy of an image no registry has: nothing to compare.
func homeBuilt(registry string) upd.Strategy {
	return upd.Strategy{Kind: "pinned", Auto: "none", Source: "inferred",
		Reason: fmt.Sprintf("Image built on this machine: %s does not have it, so there are no versions to compare and Farranest does not update it. If it is private, add its credential in Settings → Update policy.", registry)}
}

func (m *Manager) isDB(ref upd.ImageRef) bool {
	return m.IsDatabase != nil && m.IsDatabase(ref.Repository)
}

// needsPerson: what waits for a person. Farranest acts
// alone unless it would destroy data irreversibly. A major
// needs the AI to have read its notes; whether it goes is then the "before"
// review's call (it sees the compose too), which holds only what reverting
// the image could not undo. A change between unrelated tags ("other") always
// waits: nobody can tell what it is.
func needsPerson(a *upd.Assessment, change string) bool {
	switch change {
	case "other":
		return true
	case "major":
		return a == nil || a.By != "ai"
	}
	return false
}

// keyNeedsPerson: what a key may not apply without a person. A key gets no
// more than Farranest alone, and Farranest's majors pass the "before" review, which a
// key's don't: its major goes only if the AI found nothing breaking.
func keyNeedsPerson(a *upd.Assessment, change string) bool {
	if change == "major" {
		return a == nil || a.By != "ai" || a.Risk == "high" || len(a.Breaking) > 0
	}
	return needsPerson(a, change)
}

// candidate finds the update the strategy allows, if any, and the newest
// version of the same kind in the registry, allowed or not ("" if none; for
// a digest, evaluate asks pastTag).
//
// A version behind a mandatory stop gives way to the stop, in both.
func (m *Manager) candidate(ctx context.Context, ref upd.ImageRef, it *Item) (*upd.Candidate, *upd.Manifest, string, error) {
	s, localDigest := it.Strategy, it.CurrentDigest
	switch s.Kind {
	case "digest":
		mf, err := m.Registry.Resolve(ctx, ref)
		if err != nil {
			return nil, nil, "", err
		}
		if localDigest == "" {
			return nil, nil, "", errors.New("the digest of the running image is unknown; it cannot be compared")
		}
		if mf.Digest == "" || mf.Digest == localDigest {
			return nil, &mf, "", nil
		}
		return &upd.Candidate{Tag: ref.Tag, Digest: mf.Digest, Created: mf.Created, Change: "digest"}, &mf, "", nil
	case "semver", "pattern":
		tags, err := m.Registry.Tags(ctx, ref)
		if err != nil {
			return nil, nil, "", err
		}
		newest := ""
		if m.Newest != nil {
			newest = m.Newest(ref, tags)
		}
		tag, stop, err := reachable(ref, s, m.Select(ref, s, tags), newest, tags)
		it.Stop = stop
		if stop != nil && stop.Target == newest {
			newest = stop.Tag
		}
		if err != nil || tag == "" {
			return nil, nil, newest, err
		}
		r := ref
		r.Tag, r.Digest = tag, ""
		mf, err := m.Registry.Resolve(ctx, r)
		if err != nil {
			return nil, nil, "", err
		}
		return &upd.Candidate{Tag: tag, Digest: mf.Digest, Created: mf.Created, Change: m.Classify(ref.Tag, tag)}, &mf, newest, nil
	}
	return nil, nil, "", nil
}

// pastTag is the newest version a tag followed by its digest does not reach
// (v4.0.0 for v3), or "". The digest is what is checked: a tag list the
// registry refuses (a rate limit, no access) leaves the last one known.
func (m *Manager) pastTag(ctx context.Context, ref upd.ImageRef, it *Item) string {
	if m.Newest == nil || m.IsVersion == nil || !m.IsVersion(ref.Tag) {
		return ""
	}
	tags, err := m.Registry.Tags(ctx, ref)
	if err != nil {
		m.log().Debug("updates: could not list tags to look past the digest", "image", ref.String(), "err", err)
		if prev := m.cached(it.ContainerID); prev != nil && prev.CurrentTag == ref.Tag && prev.Beyond != nil && prev.Beyond.Held == "" {
			it.Stop = prev.Stop
			return prev.Beyond.Tag
		}
		return ""
	}
	newest := m.Newest(ref, tags)
	if _, it.Stop, _ = reachable(ref, it.Strategy, nil, newest, tags); it.Stop != nil {
		return it.Stop.Tag
	}
	return newest
}

// inMajor: the best version the strategy allows without leaving the
// current major (the app's and its database's) or skipping a stop, or nil.
func (m *Manager) inMajor(ctx context.Context, ref upd.ImageRef, it *Item) (*upd.Candidate, *upd.Manifest, error) {
	tags, err := m.Registry.Tags(ctx, ref)
	if err != nil {
		return nil, nil, err
	}
	for _, tag := range m.Select(ref, it.Strategy, tags) {
		change := m.Classify(ref.Tag, tag)
		if change != "minor" && change != "patch" || versions.NextStop(ref.Repository, it.Strategy.OneMajor, ref.Tag, tag, tags) != nil {
			continue
		}
		r := ref
		r.Tag, r.Digest = tag, ""
		mf, err := m.Registry.Resolve(ctx, r)
		if err != nil {
			return nil, nil, err
		}
		if db, err := m.dbMajor(ctx, ref, it.CurrentDigest, tag, &mf); err != nil {
			return nil, nil, err
		} else if db != nil {
			continue
		}
		return &upd.Candidate{Tag: tag, Digest: mf.Digest, Created: mf.Created, Change: change}, &mf, nil
	}
	return nil, nil, nil
}

// heldWhy tells a person why a major waits for them.
func heldWhy(skipped bool, db *Database) string {
	switch {
	case skipped:
		return "You skipped it."
	case db != nil:
		return heldDatabase
	}
	return "The AI has not read its release notes yet."
}

// assess fetches release notes and judges the risk, cached by image and tag.
// reassessMajorAfter: a major judged without the AI (orion off, say) is asked
// again after this; otherwise it would wait for a person forever.
const reassessMajorAfter = 6 * time.Hour

func (m *Manager) assess(ctx context.Context, ref upd.ImageRef, from Version, to upd.Candidate, mf *upd.Manifest) (*upd.Assessment, *string) {
	key := to.Tag
	switch to.Change {
	case "digest":
		key = to.Digest
	case "major":
		// The majors a jump crosses, and so the notes read, depend on where it starts.
		key = from.Tag + " → " + to.Tag
		if from.Tag == to.Tag {
			key = to.Digest // latest, now with another major of its database
		}
	}
	var cached struct {
		A   upd.Assessment `json:"assessment"`
		URL string         `json:"notesUrl"`
	}
	var raw string
	var at int64
	if m.DB.QueryRowContext(ctx, `SELECT data, created_at FROM update_assessments WHERE image=? AND tag=?`, ref.Name(), key).Scan(&raw, &at) == nil && json.Unmarshal([]byte(raw), &cached) == nil &&
		!(to.Change == "major" && cached.A.By != "ai" && m.now().Sub(time.UnixMilli(at)) > reassessMajorAfter) {
		u := cached.URL
		var up *string
		if u != "" {
			up = &u
		}
		return &cached.A, up
	}
	var notes *upd.ReleaseNotes
	failed := false
	if m.Notes != nil && to.Change != "digest" {
		src := ""
		if mf != nil {
			src = mf.Labels["org.opencontainers.image.source"]
		}
		n, err := m.Notes.Notes(ctx, src, to.Tag)
		if err != nil {
			m.log().Debug("release notes", "image", ref.Name(), "err", err)
			failed = true
		}
		notes = n
		if notes != nil && to.Change == "major" {
			all, missing, err := m.crossedNotes(ctx, ref, src, to.Tag, notes)
			failed = err != nil
			if len(missing) > 0 {
				notes = nil // so nobody clears the jump without a person
			} else if len(all) > 1 {
				joined := *notes
				joined.Body = joinNotes(all)
				notes = &joined
			}
		}
	}
	var a upd.Assessment
	if m.Assessor != nil {
		var err error
		a, err = m.Assessor.Assess(ctx, ref.Name(), upd.Candidate{Tag: from.Tag, Digest: from.Digest}, to, notes)
		if err != nil {
			return nil, nil
		}
	} else {
		a = upd.Assessment{Risk: "low", By: "heuristic", Summary: "Not assessed: there are no release notes."}
		if to.Change == "major" {
			a.Risk = "high"
		}
	}
	if failed {
		// Not saved, or it would stay as "no release notes" once GitHub answers.
		// Without notes the AI isn't called, so asking again costs none.
		return &a, nil
	}
	cached.A = a
	if notes != nil {
		cached.URL = notes.URL
	}
	b, _ := json.Marshal(cached)
	m.DB.ExecContext(ctx, `INSERT OR REPLACE INTO update_assessments(image,tag,data,created_at) VALUES(?,?,?,?)`, ref.Name(), key, string(b), m.now().UnixMilli())
	var up *string
	if cached.URL != "" {
		u := cached.URL
		up = &u
	}
	return &a, up
}

// versionNotes are the release notes of one version.
type versionNotes struct{ tag, text string }

func joinNotes(all []versionNotes) string {
	var b strings.Builder
	for _, n := range all {
		fmt.Fprintf(&b, "## %s\n%s\n\n", n.tag, n.text)
	}
	return b.String()
}

// crossedNotes puts before the notes of `to` those of the first release of
// every major the jump crosses (2.0.0 for 1.9 → 3.1): breaking changes are
// told there, not in the newest release. missing says what could not be read,
// and err is set if any of it was a failure rather than notes nobody wrote.
func (m *Manager) crossedNotes(ctx context.Context, ref upd.ImageRef, src, to string, last *upd.ReleaseNotes) (all []versionNotes, missing []string, err error) {
	if m.MajorStarts != nil {
		tags, tagsErr := m.Registry.Tags(ctx, ref)
		if tagsErr != nil {
			err = tagsErr
			missing = append(missing, "any major version in between")
		} else {
			for _, t := range m.MajorStarts(ref, to, tags) {
				n, notesErr := m.Notes.Notes(ctx, src, t)
				if notesErr != nil {
					err = notesErr
				}
				if notesErr != nil || n == nil {
					m.log().Debug("release notes: an intermediate major is missing", "image", ref.Name(), "tag", t, "err", notesErr)
					missing = append(missing, t)
					continue
				}
				all = append(all, versionNotes{t, n.Title + "\n" + n.Body})
			}
		}
	}
	return append(all, versionNotes{to, last.Title + "\n" + last.Body}), missing, err
}

// locate finds the compose file in a repo, if GitOps is configured.
// A location with Line 0 and an error: the file is in git but Farranest can't
// change its image line.
func (m *Manager) locate(ctx context.Context, t Target) (*upd.Location, error) {
	if m.GitOps == nil {
		return nil, nil
	}
	g := m.GitOps()
	if g == nil {
		return nil, nil
	}
	wd := t.Labels["com.docker.compose.project.working_dir"]
	if wd == "" {
		return nil, nil
	}
	var files []string
	for _, f := range strings.Split(t.Labels["com.docker.compose.project.config_files"], ",") {
		if f = strings.TrimSpace(f); f != "" {
			files = append(files, f)
		}
	}
	loc, err := g.Locate(ctx, wd, files, t.Labels["com.docker.compose.service"], t.Image)
	if err != nil {
		m.log().Debug("gitops: compose file not found", "container", t.ID, "err", err)
		return nil, err
	}
	return loc, nil
}

// where says who keeps a container's version: its repo (loc), its host
// compose (hl), or nobody. manual is why Farranest found a compose whose image
// line it can't change (a ${VARIABLE}, a digest written by hand, another
// version): then a version change can't go "in place", the file would
// keep saying the old one and the next docker compose up would go back to
// it. unsure is the git host or the agent not answering: nobody knows yet, so
// nothing goes in place this time either, but it isn't the person's job.
func (m *Manager) where(ctx context.Context, t Target) (loc *upd.Location, hl *upd.HostLocation, manual string, unsure error) {
	loc, gerr := m.locate(ctx, t)
	if loc != nil && loc.Line > 0 && gerr == nil {
		return loc, nil, "", nil
	}
	hl, herr := m.hostLocate(ctx, t)
	if hl != nil && hl.Line > 0 && herr == nil {
		return nil, hl, "", nil
	}
	for _, err := range []error{gerr, herr} {
		if gitops.IsNeedsPerson(err) {
			return nil, nil, err.Error(), nil
		}
	}
	if loc != nil || hl != nil {
		return nil, nil, "its image: line was not found", nil
	}
	if gerr != nil {
		return nil, nil, "", gerr
	}
	return nil, nil, "", herr
}

// --- item cache and store ---

// store keeps an evaluation, unless a later one is already there: a check that
// was waiting for the registry while a person changed the policy would bring the
// old policy back, and apply by it.
func (m *Manager) store(ctx context.Context, it *Item) {
	m.mu.Lock()
	m.init()
	if old := m.items[it.ContainerID]; old != nil && old.seq > it.seq {
		m.mu.Unlock()
		return
	}
	m.items[it.ContainerID] = it
	m.mu.Unlock()
	b, _ := json.Marshal(it)
	m.DB.ExecContext(ctx, `INSERT OR REPLACE INTO update_items(container_id,data,checked_at) VALUES(?,?,?)`, it.ContainerID, string(b), m.now().UnixMilli())
	m.syncReview(ctx, it)
}

func (m *Manager) cached(id string) *Item {
	m.mu.Lock()
	defer m.mu.Unlock()
	if it, ok := m.items[id]; ok {
		cp := *it
		return &cp
	}
	return nil
}

func (m *Manager) loadItems(ctx context.Context) {
	rows, err := m.DB.QueryContext(ctx, `SELECT data FROM update_items`)
	if err != nil {
		return
	}
	defer rows.Close()
	m.mu.Lock()
	defer m.mu.Unlock()
	for rows.Next() {
		var raw string
		var it Item
		if rows.Scan(&raw) == nil && json.Unmarshal([]byte(raw), &it) == nil {
			m.items[it.ContainerID] = &it
		}
	}
}

// Items lists every container with its last check (state filter optional).
func (m *Manager) Items(ctx context.Context, state string) []Item {
	m.mu.Lock()
	m.init()
	out := make([]Item, 0, len(m.items))
	for _, it := range m.items {
		out = append(out, *it)
	}
	m.mu.Unlock()
	open := m.openRuns(ctx)
	for i := range out {
		m.live(ctx, &out[i], open)
	}
	if state != "" {
		f := out[:0]
		for _, it := range out {
			if it.State == state {
				f = append(f, it)
			}
		}
		out = f
	}
	sort.Slice(out, func(i, j int) bool {
		if r, s := stateRank(out[i].State), stateRank(out[j].State); r != s {
			return r < s
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// live fills what changes between checks: a run in progress or just finished.
func (m *Manager) live(ctx context.Context, it *Item, open openRuns) {
	if id, ok := open.active[it.ContainerID]; ok {
		it.State, it.RunID = StInProgress, &id
		return
	}
	if it.State == StInProgress {
		// The run finished since the last check: show its outcome until the next one.
		if last := m.lastRunFor(ctx, it.ContainerID); last != nil {
			it.RunID = &last.ID
			if last.State == RSucceeded {
				it.State, it.Available = StUpToDate, nil
				it.CurrentTag, it.CurrentDigest = last.To.Tag, last.To.Digest
			} else {
				it.State = StFailed
			}
		}
	}
	if it.State == StAwaiting || it.State == StAvailable {
		if id, ok := open.awaiting[it.ContainerID]; ok {
			it.RunID = &id
		}
	}
}

func stateRank(s string) int {
	order := []string{StInProgress, StFailed, StAwaiting, StAvailable, StScheduled, StWaitingAge, StSkipped, StRateLimit, StError, StUpToDate, StPinned, StDisabled}
	for i, o := range order {
		if o == s {
			return i
		}
	}
	return len(order)
}

// Item is one container with its history.
func (m *Manager) Item(ctx context.Context, id string) (Item, []Run, error) {
	it := m.cached(id)
	if it == nil {
		return Item{}, nil, ErrNotFound
	}
	m.live(ctx, it, m.openRuns(ctx))
	runs, _ := m.Runs(ctx, id, 50)
	return *it, runs, nil
}

// ContainerRef names one container of a machine.
type ContainerRef struct {
	MachineID int64
	Name      string
}

// ByService maps service ids to their pending update (tiles in Inicio). only
// names, for a service that is one container and no other, that container:
// others are matched to it by the start of their name (farranest-scanner).
func (m *Manager) ByService(ctx context.Context, only map[int64]ContainerRef) map[int64]map[string]string {
	out := map[int64]map[string]string{}
	chosen := map[int64]Item{}
	for _, it := range m.Items(ctx, "") {
		if it.Service == nil || it.Available == nil {
			continue
		}
		switch it.State {
		case StAvailable, StAwaiting, StScheduled, StWaitingAge, StInProgress, StFailed:
		default:
			continue
		}
		if c, ok := only[it.Service.ID]; ok && c != (ContainerRef{it.MachineID, it.Name}) {
			continue
		}
		// Several containers can belong to one service (immich-server and its
		// postgres): the tile shows the app's own update, not the database's.
		if prev, ok := chosen[it.Service.ID]; ok && !m.tileBeats(it, prev) {
			continue
		}
		chosen[it.Service.ID] = it
		out[it.Service.ID] = map[string]string{"tag": it.Available.Tag, "change": it.Available.Change, "state": it.State}
	}
	return out
}

func (m *Manager) tileBeats(a, b Item) bool {
	adb, bdb := m.itemIsDB(a), m.itemIsDB(b)
	if adb != bdb {
		return !adb
	}
	return len(a.Name) < len(b.Name)
}

func (m *Manager) itemIsDB(it Item) bool {
	ref, err := upd.ParseImageRef(it.Image)
	return err == nil && m.isDB(ref)
}

// Widget is GET /widgets/updates.
func (m *Manager) Widget(ctx context.Context) map[string]any {
	var avail, awaiting, inprog int
	list := []Item{}
	// available counts what Containers marks with an arrow: every newer
	// version not applied yet, also one that failed and was rolled back.
	for _, it := range m.Items(ctx, "") {
		switch it.State {
		case StAvailable, StScheduled, StSkipped, StWaitingAge:
			avail++
		case StAwaiting:
			avail++
			awaiting++
		case StInProgress:
			inprog++
		case StFailed:
			if it.Available == nil {
				continue
			}
			avail++
		default:
			continue
		}
		if len(list) < 5 {
			list = append(list, it)
		}
	}
	return map[string]any{"available": avail, "awaiting": awaiting, "inProgress": inprog, "items": list}
}

// --- policies ---

func (m *Manager) policy(ctx context.Context, id string) Policy {
	var p Policy
	var strat sql.NullString
	m.DB.QueryRowContext(ctx, `SELECT strategy, verify_seconds, skip_tag FROM update_policies WHERE container_id=?`, id).Scan(&strat, &p.VerifySeconds, &p.SkipTag)
	if strat.Valid && strat.String != "" {
		var s upd.Strategy
		if json.Unmarshal([]byte(strat.String), &s) == nil {
			p.Strategy = &s
		}
	}
	return p
}

var validKinds = map[string]bool{"digest": true, "semver": true, "pattern": true, "pinned": true}
var validAuto = map[string]bool{"none": true, "digest": true, "patch": true, "minor": true, "major": true}

// SetPolicy stores a person's choices and re-evaluates the container.
func (m *Manager) SetPolicy(ctx context.Context, id string, in PolicyInput, actor string) (Item, error) {
	it := m.cached(id)
	if it == nil {
		return Item{}, ErrNotFound
	}
	var strat any
	if !in.Reset {
		if !validKinds[in.Kind] {
			return Item{}, &ApplyError{"invalid_strategy", "Strategy: digest, semver, pattern or pinned"}
		}
		if in.Auto == "" {
			in.Auto = "patch"
		}
		if !validAuto[in.Auto] {
			return Item{}, &ApplyError{"invalid_auto", "auto: none, digest, patch, minor or major"}
		}
		if in.Kind == "semver" && strings.TrimSpace(in.Constraint) == "" {
			return Item{}, &ApplyError{"invalid_constraint", "The semver strategy needs a constraint (^1.2, ~1.2.3 or a range)"}
		}
		if in.Kind == "pattern" {
			if err := checkPattern(in.Pattern); err != nil {
				return Item{}, &ApplyError{"invalid_pattern", fmt.Sprintf("The pattern is not a valid regular expression: %s", err)}
			}
		}
		min := 0
		if in.MinAgeDays != nil {
			min = *in.MinAgeDays
		} else {
			min = m.Settings().MinAgeDays
		}
		if min < 0 || min > 90 {
			return Item{}, &ApplyError{"invalid_min_age", "The minimum age goes from 0 to 90 days"}
		}
		b, _ := json.Marshal(upd.Strategy{Kind: in.Kind, Constraint: strings.TrimSpace(in.Constraint), Pattern: in.Pattern, Auto: in.Auto, MinAgeDays: min, OneMajor: in.OneMajor, Source: "person"})
		strat = string(b)
	}
	if in.VerifySeconds != 0 && (in.VerifySeconds < 60 || in.VerifySeconds > 7200) {
		return Item{}, &ApplyError{"invalid_verify", "The verification window goes from 60 s to 2 h"}
	}
	_, err := m.DB.ExecContext(ctx, `INSERT INTO update_policies(container_id,strategy,verify_seconds) VALUES(?,?,?)
		ON CONFLICT(container_id) DO UPDATE SET strategy=excluded.strategy, verify_seconds=excluded.verify_seconds`,
		id, strat, in.VerifySeconds)
	if err != nil {
		return Item{}, err
	}
	summary := fmt.Sprintf("Update policy of “%s”: %s", it.Name, in.Kind)
	if in.Reset {
		summary = fmt.Sprintf("Update policy of “%s”: back to the inferred one", it.Name)
	}
	m.audit(ctx, actor, "update.policy", "container:"+id, summary)
	m.recheck(ctx, id)
	out, _, err := m.Item(ctx, id)
	return out, err
}

// Skip ignores one version (until a newer one appears).
func (m *Manager) Skip(ctx context.Context, id, tag, actor string) (Item, error) {
	it := m.cached(id)
	if it == nil {
		return Item{}, ErrNotFound
	}
	was := skipUndo{id, m.policy(ctx, id).SkipTag, &tag}
	if err := m.saveSkip(ctx, id, tag); err != nil {
		return Item{}, err
	}
	what := fmt.Sprintf("Skips version %s of “%s”", tag, it.Name)
	if tag == "" {
		what = fmt.Sprintf("Offers the skipped version of “%s” again", it.Name)
	}
	m.auditUndo(ctx, actor, "update.skip", "container:"+id, what, audit.NewUndo("update.skip", was))
	m.recheck(ctx, id)
	out, _, err := m.Item(ctx, id)
	return out, err
}

// recheck evaluates one container again (after a policy change or a run).
func (m *Manager) recheck(ctx context.Context, id string) {
	targets, err := m.Inventory.Targets(ctx)
	if err != nil {
		return
	}
	for _, t := range targets {
		if t.ID == id {
			m.store(ctx, m.evaluate(ctx, t, m.Settings()))
		}
	}
	m.publish("update", map[string]any{"containerId": id})
}

// --- review items: "Apply?" for what waits for a person ---

func (m *Manager) syncReview(ctx context.Context, it *Item) {
	if m.Review == nil {
		return
	}
	// Any other open «Update?» of this container is stale: one decided while
	// a newer tag came, then reopened by a failed handler or a restart.
	defer m.DB.ExecContext(ctx, `UPDATE review_items SET state='acked', decided_at=?, decided_by='system'
		WHERE kind='approval' AND resource='update' AND resource_id=? AND state='open' AND NOT `+review.Claimed+`
		AND id IS NOT (SELECT review_id FROM update_policies WHERE container_id=?)`, m.now().UnixMilli(), it.ContainerID, it.ContainerID)
	var rid sql.NullInt64
	var rtag string
	m.DB.QueryRowContext(ctx, `SELECT review_id, review_tag FROM update_policies WHERE container_id=?`, it.ContainerID).Scan(&rid, &rtag)
	// What waits: the available version, or a major held back while the
	// current major's versions go on.
	var to, digest, change string
	var db *Database
	a := it.Assessment
	switch b := it.Beyond; {
	case it.State == StAwaiting && it.Available != nil:
		to, digest, change = it.Available.Tag, it.Available.Digest, it.Available.Change
		db = it.Available.Database
	case b != nil && b.Held != "" && b.Tag != it.SkippedTag:
		to, digest, change, a = b.Tag, b.Digest, b.Change, b.Assessment
		db = b.Database
	}
	want := to != "" && (db == nil || !db.NoCopy) // nothing to approve: a person does it by hand
	tag := ""
	if want {
		tag = to + "@" + digest
	}
	if rid.Valid && (!want || rtag != tag) {
		m.DB.ExecContext(ctx, `UPDATE review_items SET state='acked', decided_at=?, decided_by='system' WHERE id=? AND state='open' AND NOT `+review.Claimed, m.now().UnixMilli(), rid.Int64)
		m.DB.ExecContext(ctx, `UPDATE update_policies SET review_id=NULL, review_tag='' WHERE container_id=?`, it.ContainerID)
		rid.Valid = false
	}
	if !want || rid.Valid {
		return
	}
	summary := fmt.Sprintf("%s: version %s → %s (%s, %s).", it.Name, it.CurrentTag, to, changeWord(change), riskWord(a))
	if a != nil && a.Summary != "" {
		summary = fmt.Sprintf("%s: version %s → %s (%s, %s). %s", it.Name, it.CurrentTag, to, changeWord(change), riskWord(a), a.Summary)
	}
	if db != nil {
		summary = fmt.Sprintf("%s: version %s → %s. %s %s", it.Name, it.CurrentTag, to, db.Why, db.Text)
	}
	id := m.Review.NeedsApproval(ctx, "update", it.ContainerID, fmt.Sprintf("Update %s?", it.Name), summary,
		review.NewAction("update", map[string]string{"containerId": it.ContainerID, "tag": to, "digest": digest}))
	m.DB.ExecContext(ctx, `INSERT INTO update_policies(container_id,review_id,review_tag) VALUES(?,?,?) ON CONFLICT(container_id) DO UPDATE SET review_id=excluded.review_id, review_tag=excluded.review_tag`, it.ContainerID, id, tag)
	m.publish("review", map[string]any{"updates": it.ContainerID})
}

// withdrawGone closes the «Update?» of containers that no longer exist: Apply
// and Skip can't find them, so nobody could answer it. The policy forgets the
// question, or a container that comes back would not be asked about again.
func (m *Manager) withdrawGone(ctx context.Context) {
	if m.Review == nil {
		return
	}
	// Read again: asking the registries took a while, and a container may
	// have come back since.
	targets, err := m.Inventory.Targets(ctx)
	if err != nil {
		return
	}
	seen := map[string]bool{}
	for _, t := range targets {
		seen[t.ID] = true
	}
	rows, err := m.DB.QueryContext(ctx, `SELECT id, resource_id FROM review_items WHERE kind='approval' AND resource='update' AND state='open'`)
	if err != nil {
		return
	}
	gone := map[int64]string{}
	for rows.Next() {
		var rid int64
		var id string
		if rows.Scan(&rid, &id) == nil && !seen[id] {
			gone[rid] = id
		}
	}
	rows.Close()
	for rid, id := range gone {
		m.Review.Withdraw(ctx, rid)
		m.DB.ExecContext(ctx, `UPDATE update_policies SET review_id=NULL, review_tag='' WHERE container_id=?`, id)
	}
}

// RegisterReview wires approve/reject of "Update X?" items: approve
// applies as the person who decided; reject skips that version.
func (m *Manager) RegisterReview() {
	if m.Review == nil {
		return
	}
	if m.Enable != nil {
		m.registerEnable()
	}
	type data struct {
		ContainerID string `json:"containerId"`
		Tag         string `json:"tag"`
	}
	m.Review.HandleApprove("update", func(ctx context.Context, raw json.RawMessage) error {
		var d data
		json.Unmarshal(raw, &d)
		who := review.DecidedBy(ctx)
		_, err := m.Apply(ctx, d.ContainerID, d.Tag, Actor{Name: who, Kind: "user"}, true)
		return err
	})
	m.Review.HandleReject("update", func(ctx context.Context, raw json.RawMessage) error {
		var d data
		json.Unmarshal(raw, &d)
		_, err := m.Skip(ctx, d.ContainerID, d.Tag, review.DecidedBy(ctx))
		return err
	})
}

// Wait blocks until the runs and fixes started in the background have
// returned. Cancel the context given to Start first.
func (m *Manager) Wait() { m.bg.Wait() }
