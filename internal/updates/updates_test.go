package updates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/gitops"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/upd"
	"github.com/farravid/farranest/internal/versions"
)

// world is a fake host + registry + git host.
type world struct {
	mu        sync.Mutex
	targets   map[string]*Target
	logs      map[string][]LogLine
	tags      map[string][]string  // repository → tags
	created   map[string]time.Time // repository:tag → created
	digests   map[string]string    // repository:tag → digest
	rateLimit bool
	// After a commit, the push deploys: the container's image follows the repo.
	deploy      bool
	unhealthy   bool // the new version comes up unhealthy
	merged      bool
	refuseMerge bool // the git host doesn't let Farranest merge its own PR
	revertPR    bool // the revert is a PR (mode «pr»), not a commit
	closed      bool
	commits     []string
	reverts     int
	inplace     []string
	pulls       []string
	changeCalls int
	running     int
	maxRunning  int
	notified    []notify.Notification
	breakLogs   []LogLine       // logs the container writes once recreated
	noAccess    map[string]bool // repositories the registry says it doesn't have
	tagCalls    []string
	onTags      func()                       // runs while a check waits for the registry
	tagsErr     error                        // the tag list fails while manifests still resolve
	logsErr     error                        // the logs can't be read (the socket proxy says 403)
	changeErr   error                        // the git host fails the commit
	recreateErr error                        // Recreate fails with this
	onPull      func(context.Context) error  // runs while an image downloads
	rollbackErr error                        // Rollback puts the old one back and says this
	recover     func() (upd.Recovery, error) // what Recover finds
	env         map[string]map[string]string // repository:tag or digest → the image's variables
}

func newWorld() *world {
	old := time.Now().Add(-30 * 24 * time.Hour)
	w := &world{targets: map[string]*Target{}, logs: map[string][]LogLine{}, deploy: true,
		tags:    map[string][]string{},
		created: map[string]time.Time{}, digests: map[string]string{}}
	add := func(repo string, tags ...string) {
		w.tags[repo] = tags
		for _, t := range tags {
			w.created[repo+":"+t] = old
			w.digests[repo+":"+t] = "sha256:" + strings.Repeat(t[len(t)-1:], 4) + repo
		}
	}
	add("library/postgres", "16.4", "16.6", "17.0")
	add("acme/app", "1.2.3", "1.2.4", "2.0.0")
	add("acme/web", "latest")
	return w
}

func (w *world) add(t Target) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if t.State == "" {
		t.State = "running"
	}
	w.targets[t.ID] = &t
}

func (w *world) Targets(context.Context) ([]Target, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []Target
	for _, t := range w.targets {
		out = append(out, *t)
	}
	return out, nil
}

func (w *world) Logs(_ context.Context, id string, n int) ([]LogLine, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.logsErr != nil {
		return nil, w.logsErr
	}
	return w.logs[id], nil
}

func (w *world) Tags(_ context.Context, ref upd.ImageRef) ([]string, error) {
	if f := w.onTags; f != nil {
		w.onTags = nil
		f()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.rateLimit {
		return nil, &upd.RateLimitedError{Registry: "docker.io", RetryAfter: time.Now().Add(time.Hour)}
	}
	w.tagCalls = append(w.tagCalls, ref.Registry+"/"+ref.Repository)
	if w.tagsErr != nil {
		return nil, w.tagsErr
	}
	if w.noAccess[ref.Repository] {
		return nil, &upd.NoAccessError{Registry: "docker.io", What: "tags", Status: 401}
	}
	return w.tags[ref.Repository], nil
}

func (w *world) Resolve(_ context.Context, ref upd.ImageRef) (upd.Manifest, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.rateLimit {
		return upd.Manifest{}, &upd.RateLimitedError{Registry: "docker.io", RetryAfter: time.Now().Add(time.Hour)}
	}
	if w.noAccess[ref.Repository] {
		return upd.Manifest{}, &upd.NoAccessError{Registry: "docker.io", What: "manifest " + ref.Tag, Status: 401}
	}
	k := ref.Repository + ":" + ref.Tag
	if ref.Digest != "" && ref.Digest != w.digests[k] {
		return upd.Manifest{Digest: ref.Digest, Env: w.env[ref.Digest]}, nil
	}
	return upd.Manifest{Digest: w.digests[k], Created: w.created[k], Env: w.env[k]}, nil
}

// publish adds a repository's tags, all of them a month old.
func (w *world) publish(repo string, tags ...string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.tags[repo] = tags
	for _, t := range tags {
		w.created[repo+":"+t] = time.Now().Add(-30 * 24 * time.Hour)
		w.digests[repo+":"+t] = "sha256:" + repo + t
	}
}

// setImage is what a deploy does: the container now runs ref.
func (w *world) setImage(name string, ref upd.ImageRef) {
	for _, t := range w.targets {
		if t.Name == name {
			t.Image = ref.String()
			t.Digests = []string{ref.Name() + "@" + w.digests[ref.Repository+":"+ref.Tag]}
			t.Health = "healthy"
			if w.unhealthy && strings.HasPrefix(ref.Tag, "1.2.4") {
				t.Health = "unhealthy"
			}
		}
	}
}

// GitOps

func (w *world) Locate(_ context.Context, wd string, files []string, service, image string) (*upd.Location, error) {
	return &upd.Location{Repo: "alex/homelab", Branch: "main", Path: "stacks/" + service + "/compose.yaml", Service: service, Line: 3}, nil
}

func (w *world) ChangeImage(_ context.Context, loc upd.Location, from, to upd.ImageRef, msg, mode string) (upd.Change, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.changeCalls++
	w.running++
	w.maxRunning = max(w.maxRunning, w.running)
	ch := upd.Change{Mode: mode, Repo: loc.Repo, Branch: loc.Branch}
	if w.changeErr != nil {
		return ch, w.changeErr
	}
	if mode == "pr" {
		ch.PRNumber, ch.PRURL = 7, "https://git/pr/7"
		return ch, nil
	}
	if mode == "pr_automerge" && w.refuseMerge {
		ch.PRNumber, ch.PRURL, ch.CommitSHA = 7, "https://git/pr/7", "branch12"
		return ch, fmt.Errorf("%w (branch protected)", gitops.ErrNotMergeable)
	}
	ch.CommitSHA = "abc1234def"
	w.commits = append(w.commits, msg)
	if w.deploy {
		w.setImage(loc.Service, to)
	}
	return ch, nil
}

func (w *world) Status(context.Context, upd.Change) (upd.ChangeStatus, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.merged {
		// The merge deploys.
		for _, t := range w.targets {
			if t.Labels["com.docker.compose.service"] != "" && strings.Contains(t.Image, "1.2.3") {
				r, _ := upd.ParseImageRef(t.Image)
				r.Tag = "1.2.4"
				w.setImage(t.Name, r)
			}
		}
	}
	return upd.ChangeStatus{Merged: w.merged, Closed: w.closed, CommitSHA: "merge123"}, nil
}

func (w *world) Revert(_ context.Context, ch upd.Change, msg string) (upd.Change, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.reverts++
	w.running--
	if w.revertPR {
		return upd.Change{Mode: "pr", Repo: ch.Repo, Branch: ch.Branch, PRNumber: 8, PRURL: "https://git/pr/8"}, nil
	}
	for _, t := range w.targets {
		r, _ := upd.ParseImageRef(t.Image)
		if r.Tag == "1.2.4" || (r.Tag == "1.2.3" && !w.deploy) {
			r.Tag = "1.2.3"
			w.setImage(t.Name, r)
		}
	}
	return upd.Change{Mode: "commit", Repo: ch.Repo, Branch: ch.Branch, CommitSHA: "rev9876"}, nil
}

// InPlace

func (w *world) Pull(ctx context.Context, ref upd.ImageRef) (string, error) {
	if w.onPull != nil {
		if err := w.onPull(ctx); err != nil {
			return "", err
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pulls = append(w.pulls, ref.String())
	return "sha256:new", nil
}

func (w *world) Recreate(_ context.Context, name string, ref upd.ImageRef) (string, string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.inplace = append(w.inplace, "recreate "+name)
	if w.recreateErr != nil {
		return "", "", w.recreateErr
	}
	for _, t := range w.targets {
		if t.Name == name {
			t.Digests = []string{ref.Name() + "@sha256:fresh"}
			if w.breakLogs != nil {
				w.logs[t.ID] = w.breakLogs
			}
		}
	}
	return "new-id", "sha256:old", nil
}

func (w *world) Rollback(_ context.Context, name, old string) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.inplace = append(w.inplace, "rollback "+name)
	return "old-id", w.rollbackErr
}

func (w *world) Recover(_ context.Context, name string, _ time.Time) (upd.Recovery, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.inplace = append(w.inplace, "recover "+name)
	if w.recover == nil {
		return upd.Recovery{}, nil
	}
	return w.recover()
}

type fakeDoer struct {
	mu    sync.Mutex
	calls []string
}

func (d *fakeDoer) Do(_ context.Context, _ caller.Caller, method, path string, body any, _ map[string]string) (int, json.RawMessage, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, method+" "+path)
	switch {
	case method == "POST" && path == "/api/v1/maintenance":
		return 201, json.RawMessage(`{"id":9}`), nil
	}
	return 204, nil, nil
}

func setup(t *testing.T, w *world, mut func(*settings.Updates)) (*Manager, *fakeDoer) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	set := settings.DefaultUpdates()
	set.Enabled, set.Windows, set.InPlace = true, nil, true
	set.VerifySeconds, set.DeployTimeoutSeconds = 60, 80
	if mut != nil {
		mut(&set)
	}
	d := &fakeDoer{}
	m := &Manager{DB: st.DB, Settings: func() settings.Updates { return set }, Inventory: w, Registry: w,
		GitOps: func() upd.GitOps { return w }, InPlace: func() upd.InPlace { return w }, Doer: d,
		Notify: func(n notify.Notification) { w.mu.Lock(); w.notified = append(w.notified, n); w.mu.Unlock() },
		Infer:  versions.Infer, Select: versions.Select, Newest: versions.Newest, IsVersion: versions.IsVersion, MajorStarts: versions.MajorStarts, Classify: versions.Classify,
		AllowedWithoutApproval: versions.AllowedWithoutApproval, Eligible: versions.Eligible, IsDatabase: versions.IsDatabase,
		Unit: time.Millisecond, PollEvery: 2 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	// Runs keep writing to the database after the test body returns: stop
	// and wait for them before st.Close (cleanups run last-in first-out).
	t.Cleanup(func() { cancel(); m.Wait() })
	m.mu.Lock()
	m.init()
	m.base = ctx
	m.mu.Unlock()
	return m, d
}

func gitTarget(id, image string) Target {
	name := strings.TrimPrefix(id, "1:")
	return Target{ID: id, MachineID: 1, Local: true, Name: name, Image: image,
		Labels: map[string]string{"com.docker.compose.project.working_dir": "/srv/stacks/" + name, "com.docker.compose.service": name}}
}

func waitRun(t *testing.T, m *Manager, id int64) Run {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		// Idle first: read after the state, a run that finished in between
		// looked parked with the state from before.
		idle := m.Idle()
		r, _ := m.Run(context.Background(), id)
		if finished(r.State) || r.State == RPROpen && idle {
			return r
		}
		time.Sleep(3 * time.Millisecond)
	}
	r, _ := m.Run(context.Background(), id)
	t.Fatalf("run %d did not finish: %s", id, r.State)
	return r
}

// notices waits for the run's notice: the run is saved as finished just
// before it is sent.
func (w *world) notices(n int) []notify.Notification {
	deadline := time.Now().Add(2 * time.Second)
	for {
		// The notice of a version outside the rule has its own test.
		var out []notify.Notification
		w.mu.Lock()
		for _, x := range w.notified {
			if x.Kind != "update.beyond" {
				out = append(out, x)
			}
		}
		w.mu.Unlock()
		if len(out) >= n || time.Now().After(deadline) {
			return out
		}
		time.Sleep(3 * time.Millisecond)
	}
}

func TestEvaluateStates(t *testing.T) {
	w := newWorld()
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	w.add(gitTarget("1:pg", "postgres:16.4"))
	w.add(Target{ID: "1:pinned", Name: "pinned", Image: "acme/app@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"})
	w.add(Target{ID: "1:web", Name: "web", Image: "acme/web:latest", Digests: []string{"docker.io/acme/web@sha256:old"}})
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	ctx := context.Background()
	m.Check(ctx)
	// Patch allowed alone → scheduled and applied; wait for the queue.
	for !m.Idle() {
		time.Sleep(5 * time.Millisecond)
	}
	m.Check(ctx)
	got := map[string]string{}
	for _, it := range m.Items(ctx, "") {
		got[it.Name] = it.State
	}
	// web isn't on Farranest's host: it can't go in place, so after the first
	// try it waits for the next check instead of being tried every pass.
	want := map[string]string{"pinned": StPinned, "pg": StUpToDate, "web": StAvailable}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %s, want %s (all %v)", k, got[k], v, got)
		}
	}
	// app went 1.2.3 → 1.2.4 alone (patch); 2.0.0 is outside ^1.2.3.
	if got["app"] != StUpToDate {
		t.Errorf("app: %s", got["app"])
	}

	// Minimum age: a release from today waits.
	w.mu.Lock()
	w.created["library/postgres:16.6"] = time.Now()
	w.mu.Unlock()
	w2 := newWorld()
	w2.created["acme/app:1.2.4"] = time.Now().Add(-24 * time.Hour)
	w2.add(gitTarget("1:app", "acme/app:1.2.3"))
	m2, _ := setup(t, w2, nil) // MinAgeDays 3
	m2.Check(ctx)
	it, _, _ := m2.Item(ctx, "1:app")
	if it.State != StWaitingAge || it.EligibleAt == nil || it.EligibleAt.Before(time.Now().Add(47*time.Hour)) {
		t.Errorf("waiting age: %+v", it)
	}

	// Rate limited: never an error, never an alert.
	w2.rateLimit = true
	m2.Check(ctx)
	it, _, _ = m2.Item(ctx, "1:app")
	if it.State != StRateLimit || it.RetryAt == nil {
		t.Errorf("rate limited: %+v", it)
	}

	// Off: nothing is asked to the registry.
	m3, _ := setup(t, newWorld(), func(s *settings.Updates) { s.Enabled = false })
	m3.Inventory = w2
	m3.Check(ctx)
	it, _, _ = m3.Item(ctx, "1:app")
	if it.State != StDisabled {
		t.Errorf("disabled: %s", it.State)
	}
}

// What the rule leaves out still shows: ^1.2.3 offers 1.2.4, and 2.0.0 is
// there for a person to choose (an app sat at 0.6.x with 0.8.2 out).
func TestBeyondTheRuleShows(t *testing.T) {
	w := newWorld()
	tg := gitTarget("1:app", "acme/app:1.2.3")
	tg.Labels["farranest.update.auto"] = "none"
	w.add(tg)
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	ctx := context.Background()
	m.Check(ctx)
	it, _, _ := m.Item(ctx, "1:app")
	if it.Available == nil || it.Available.Tag != "1.2.4" {
		t.Fatalf("available: %+v", it.Available)
	}
	if it.Beyond == nil || it.Beyond.Tag != "2.0.0" || it.Beyond.Change != "major" {
		t.Fatalf("beyond: %+v", it.Beyond)
	}
	// A person takes it on purpose.
	run, err := m.Apply(ctx, "1:app", "2.0.0", Actor{Name: "sam", Kind: "user"}, true)
	if err != nil || run.To.Tag != "2.0.0" {
		t.Fatalf("apply: %+v %v", run, err)
	}
}

// A tag followed by its digest still says when a version it never reaches
// is out: v3 (WUD range ^v3$) shows v4.0.0, not v3.4.3, which v3 already
// runs. A tag list the registry refuses leaves the digest check alone.
func TestBeyondPastADigestTag(t *testing.T) {
	w := newWorld()
	add := func(repo string, tags ...string) {
		w.tags[repo] = tags
		for _, tag := range tags {
			w.created[repo+":"+tag] = time.Now().Add(-30 * 24 * time.Hour)
			w.digests[repo+":"+tag] = "sha256:" + tag + repo
		}
	}
	add("acme/photos", "v3", "v3.4", "v3.4.3", "v4", "v4.0.0", "latest")
	w.add(Target{ID: "1:photos", Name: "photos", Image: "ghcr.io/acme/photos:v3",
		Labels: map[string]string{"wud.tag.include": "^v3$"}, Digests: []string{"ghcr.io/acme/photos@" + w.digests["acme/photos:v3"]}})
	w.add(Target{ID: "1:web", Name: "web", Image: "acme/web:latest", Digests: []string{"docker.io/acme/web@" + w.digests["acme/web:latest"]}})
	m, _ := setup(t, w, nil)
	ctx := context.Background()
	m.Check(ctx)
	it, _, _ := m.Item(ctx, "1:photos")
	if it.Strategy.Kind != "digest" || it.State != StUpToDate {
		t.Fatalf("photos: %s %+v", it.State, it.Strategy)
	}
	if it.Beyond == nil || it.Beyond.Tag != "v4.0.0" || it.Beyond.Change != "major" || it.Beyond.Held != "" {
		t.Fatalf("beyond: %+v", it.Beyond)
	}
	web, _, _ := m.Item(ctx, "1:web")
	if web.State != StUpToDate || web.Beyond != nil {
		t.Fatalf("web: %s %+v", web.State, web.Beyond)
	}
	for _, c := range w.tagCalls {
		if c == "docker.io/acme/web" {
			t.Fatal("the tags of a tag that is not a version were listed")
		}
	}

	// The tag list fails: the digest is still checked, and the version
	// already seen past it stays.
	w.mu.Lock()
	w.tagsErr = &upd.RateLimitedError{Registry: "ghcr.io", RetryAfter: time.Now().Add(time.Hour)}
	w.digests["acme/photos:v3"] = "sha256:v3-rebuilt"
	w.mu.Unlock()
	m.Check(ctx)
	it, _, _ = m.Item(ctx, "1:photos")
	if it.Error != nil || it.Available == nil || it.Available.Change != "digest" {
		t.Fatalf("digest check: %s %+v %v", it.State, it.Available, it.Error)
	}
	if it.Beyond == nil || it.Beyond.Tag != "v4.0.0" {
		t.Fatalf("beyond kept: %+v", it.Beyond)
	}
	m2, _ := setup(t, w, nil)
	m2.Check(ctx)
	it, _, _ = m2.Item(ctx, "1:photos")
	if it.Error != nil || it.Available == nil || it.Beyond != nil {
		t.Fatalf("without a previous check: %s %+v %+v %v", it.State, it.Available, it.Beyond, it.Error)
	}
}

// An image built at home has no registry to read versions from: it shows as
// fixed, not as an error.
func TestHomeBuiltImagesArePinned(t *testing.T) {
	w := newWorld()
	w.noAccess = map[string]bool{"library/invoices": true}
	w.add(gitTarget("1:invoices", "invoices:20250314-0900-0a1b2c3"))
	w.add(gitTarget("1:chat-bot", "127.0.0.1:5000/chat-bot:1"))
	m, _ := setup(t, w, nil)
	ctx := context.Background()
	m.Check(ctx)
	for _, id := range []string{"1:invoices", "1:chat-bot"} {
		it, _, _ := m.Item(ctx, id)
		if it.State != StPinned || it.Error != nil || !strings.Contains(it.Strategy.Reason, "built on this machine") {
			t.Errorf("%s: %s %v %q", id, it.State, it.Error, it.Strategy.Reason)
		}
	}
	for _, c := range w.tagCalls {
		if strings.HasPrefix(c, "127.0.0.1") {
			t.Errorf("the local registry is not asked: %v", w.tagCalls)
		}
	}
}

// A container that is gone leaves the list for good, also after a restart
// (shop and notes were back on every deploy).
func TestGoneContainersLeaveTheStore(t *testing.T) {
	w := newWorld()
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	w.add(gitTarget("1:old", "acme/app:1.2.3"))
	m, _ := setup(t, w, nil)
	ctx := context.Background()
	m.Check(ctx)
	w.mu.Lock()
	delete(w.targets, "1:old")
	w.mu.Unlock()
	m.Check(ctx)
	var n int
	m.DB.QueryRow(`SELECT count(*) FROM update_items WHERE container_id='1:old'`).Scan(&n)
	if n != 0 {
		t.Fatalf("the gone container is still stored")
	}
}

// The «Update?» of a container that was deleted could be neither approved nor
// rejected. If the container comes back, it is asked again.
func TestGoneContainersLeaveNoQuestion(t *testing.T) {
	w := newWorld()
	tg := gitTarget("1:app", "acme/app:1.2.3")
	w.add(tg)
	w.tags["acme/app"] = []string{"1.2.3", "2.0.0"} // nothing goes alone meanwhile
	m, _ := setup(t, w, nil)
	m.DefaultAuto = "major"
	m.Notes, m.Assessor = fakeNotes{}, notesAI{} // 2.0.0 without notes waits for a person
	m.Review = review.New(m.DB, events.NewHub())
	ctx := context.Background()
	open := func() int {
		items, err := m.Review.List(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		return len(items)
	}
	m.Check(ctx)
	if open() != 1 {
		t.Fatalf("open questions before: %d", open())
	}
	w.mu.Lock()
	delete(w.targets, "1:app")
	w.mu.Unlock()
	m.Check(ctx)
	if open() != 0 {
		t.Fatalf("the question of a gone container is still open")
	}
	w.add(tg)
	m.Check(ctx)
	if open() != 1 {
		t.Fatalf("the container is back and nobody is asked")
	}
}

// FARRANEST_UPDATES_AUTO is the floor for containers carried over from WUD too
// (everything alone except majors); a farranest.update.auto label
// and a person's policy still win.
func TestDefaultAutoIsTheFloor(t *testing.T) {
	w := newWorld()
	add := func(id string, labels map[string]string) {
		tg := gitTarget(id, "acme/app:1.2.3")
		for k, v := range labels {
			tg.Labels[k] = v
		}
		w.add(tg)
	}
	add("1:plain", nil)
	add("1:wud", map[string]string{"wud.tag.include": `^\d+\.\d+\.\d+$`})
	add("1:wudpatch", map[string]string{"wud.tag.include": `^\d+\.\d+\.\d+$`, "wud.trigger.include": "dockercompose.local:patch"})
	add("1:wudmajor", map[string]string{"wud.trigger.include": "dockercompose.local"})
	add("1:explicit", map[string]string{"farranest.update.auto": "none"})
	m, _ := setup(t, w, nil)
	m.DefaultAuto = "minor"
	ctx := context.Background()
	m.Check(ctx)
	for id, want := range map[string]string{"1:plain": "minor", "1:wud": "minor", "1:wudpatch": "minor", "1:wudmajor": "major", "1:explicit": "none"} {
		if it, _, _ := m.Item(ctx, id); it.Strategy.Auto != want {
			t.Errorf("%s: auto %q, want %q (%s)", id, it.Strategy.Auto, want, it.Strategy.Reason)
		}
	}
}

// Everything alone; a major only waits for the AI to read
// its notes, then the «before» review decides.
func TestNeedsPersonOnlyForUnreadMajors(t *testing.T) {
	ai := func(risk string, breaking ...string) *upd.Assessment {
		return &upd.Assessment{Risk: risk, By: "ai", Breaking: breaking}
	}
	heur := &upd.Assessment{Risk: "medium", By: "heuristic"}
	cases := []struct {
		name   string
		a      *upd.Assessment
		change string
		want   bool
	}{
		{"minor, no assessment", nil, "minor", false},
		{"minor, AI high", ai("high"), "minor", false},
		{"major, AI medium (the floor of every major)", ai("medium"), "major", false},
		{"major, AI high: the «before» review decides", ai("high"), "major", false},
		{"major, AI finds breaking changes: the «before» review decides", ai("medium", "drops the v1 API"), "major", false},
		{"major, only the heuristic", heur, "major", true},
		{"major, no assessment", nil, "major", true},
		{"other kind of tag", ai("low"), "other", true},
	}
	for _, c := range cases {
		if got := needsPerson(c.a, c.change); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	// A key's major skips the «before» review: only one the AI cleared goes.
	if !keyNeedsPerson(ai("high"), "major") || !keyNeedsPerson(ai("medium", "drops the v1 API"), "major") || keyNeedsPerson(ai("medium"), "major") || keyNeedsPerson(ai("high"), "minor") {
		t.Error("keyNeedsPerson")
	}
}

// With FARRANEST_UPDATES_AUTO=major an inferred semver rule takes any newer
// version (an app on 0.6.x only); a database keeps its patch-only rule.
func TestMajorAutoWidensTheInferredRule(t *testing.T) {
	w := newWorld()
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	w.add(gitTarget("1:db", "library/postgres:16.4"))
	m, _ := setup(t, w, nil)
	m.DefaultAuto = "major"
	m.Assessor = clearAll{}
	ctx := context.Background()
	m.Check(ctx)
	it, _, _ := m.Item(ctx, "1:app")
	if it.Strategy.Constraint != "*" || it.Available == nil || it.Available.Tag != "2.0.0" || it.State == StAwaiting {
		t.Fatalf("app: %+v %+v %s", it.Strategy, it.Available, it.State)
	}
	db, _, _ := m.Item(ctx, "1:db")
	if db.Strategy.Constraint != "~16.4" || db.Beyond == nil || db.Beyond.Tag != "17.0" {
		t.Fatalf("db: %+v %+v", db.Strategy, db.Beyond)
	}
}

// Farranest's own containers (the socket proxies) are never recreated in place:
// the updater proxy would stop itself halfway and stay stopped.
func TestSelfIsNeverUpdatedInPlace(t *testing.T) {
	w := newWorld()
	w.add(Target{ID: "1:proxy", Name: "proxy", Local: true, Image: "acme/web:latest", Digests: []string{"docker.io/acme/web@sha256:old"},
		Labels: map[string]string{"farranest.self": "true"}})
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	ctx := context.Background()
	m.Check(ctx)
	it, _, _ := m.Item(ctx, "1:proxy")
	if it.State != StPinned || !strings.Contains(it.Strategy.Reason, "farranest.self") {
		t.Fatalf("%+v", it)
	}
	_, err := m.Apply(ctx, "1:proxy", "latest", Actor{Name: "sam", Kind: "user"}, true)
	var ae *ApplyError
	if !errors.As(err, &ae) || ae.Code != "self" {
		t.Fatalf("apply: %v", err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.inplace) != 0 {
		t.Fatalf("recreated: %v", w.inplace)
	}
}

// A major is judged on the notes of every major it crosses: 1.2.3 → 2.1.0
// reads 2.0.0's, where the breaking change is told; 2.1.0 only fixes bugs.
// Read by the AI it is scheduled (the «before» review decides); without the
// notes of 2.0.0 nobody read it and it waits for a person.
func TestMajorReadsTheNotesOfTheMajorItCrosses(t *testing.T) {
	for _, c := range []struct {
		name     string
		notes    fakeNotes
		state    string
		breaking int
	}{
		{"breaking in 2.0.0", fakeNotes{"2.0.0": "BREAKING: config moved", "2.1.0": "Bug fixes"}, StScheduled, 1},
		{"no notes for 2.0.0", fakeNotes{"2.1.0": "Bug fixes"}, StAwaiting, 0},
	} {
		w := newWorld()
		w.add(gitTarget("1:app", "acme/app:1.2.3"))
		w.tags["acme/app"] = []string{"1.2.3", "2.0.0", "2.1.0"} // nothing else to go to meanwhile
		w.created["acme/app:2.1.0"], w.digests["acme/app:2.1.0"] = w.created["acme/app:2.0.0"], "sha256:21"
		m, _ := setup(t, w, nil)
		m.DefaultAuto = "major"
		m.Notes, m.Assessor = c.notes, notesAI{}
		ctx := context.Background()
		m.Check(ctx)
		it, _, _ := m.Item(ctx, "1:app")
		if it.Available == nil || it.Available.Tag != "2.1.0" || it.State != c.state || it.Assessment == nil || len(it.Assessment.Breaking) != c.breaking {
			t.Errorf("%s: %+v %s %+v", c.name, it.Available, it.State, it.Assessment)
		}
	}
}

// A major that waits for a person doesn't stop the current major's versions:
// it is shown held, with its own "Update?", and the patch goes alone.
func TestHeldMajorLetsTheCurrentMajorGoOn(t *testing.T) {
	w := newWorld()
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	m, _ := setup(t, w, nil)
	m.DefaultAuto = "major"
	m.Notes, m.Assessor = fakeNotes{"1.2.4": "Bug fixes"}, notesAI{} // 2.0.0 without notes: nobody read it
	m.Review = review.New(m.DB, events.NewHub())
	ctx := context.Background()
	m.Check(ctx)
	it, _, _ := m.Item(ctx, "1:app")
	if it.Available == nil || it.Available.Tag != "1.2.4" || it.Beyond == nil || it.Beyond.Tag != "2.0.0" || !strings.Contains(it.Beyond.Held, "has not read") {
		t.Fatalf("%+v %+v %s", it.Available, it.Beyond, it.State)
	}
	items, _ := m.Review.List(ctx, false)
	if len(items) != 1 || !strings.Contains(items[0].Summary, "1.2.3 → 2.0.0") {
		t.Errorf("the held major still asks a person: %+v", items)
	}
}

// The «before» review reads the same notes: it is told which major could not be
// read, and a long one does not push out the notes of the others.
func TestBeforeReviewKnowsWhichNotesItLacks(t *testing.T) {
	long := strings.Repeat("x", 20000)
	for _, c := range []struct {
		name       string
		notes      upd.NotesFetcher
		want, lack []string
	}{
		{"all read", fakeNotes{"2.0.0": "config moved", "3.0.0": "port changed"}, []string{"config moved", "port changed"}, []string{"could not be read", "too long"}},
		{"2.0.0 has none", fakeNotes{"3.0.0": "port changed"}, []string{"could not be read: 2.0.0.", "port changed"}, []string{"too long"}},
		{"GitHub fails", &failingNotes{down: true}, []string{"could not be read: 3.0.0."}, []string{"There are no release notes"}},
		{"2.0.0 is very long", fakeNotes{"2.0.0": long, "3.0.0": "port changed"}, []string{"too long: 2.0.0.", "port changed"}, []string{"could not be read"}},
		{"both are very long", fakeNotes{"2.0.0": long, "3.0.0": "port changed " + long}, []string{"too long: 2.0.0, 3.0.0.", "port changed"}, nil},
	} {
		w := newWorld()
		w.tags["acme/app"] = []string{"1.2.3", "2.0.0", "3.0.0"}
		w.created["acme/app:3.0.0"], w.digests["acme/app:3.0.0"] = w.created["acme/app:2.0.0"], "sha256:30"
		m, _ := setup(t, w, nil)
		m.Notes = c.notes
		facts := m.factsBefore(context.Background(), &Item{Name: "app", Image: "acme/app:1.2.3", CurrentTag: "1.2.3",
			Available: &Available{Tag: "3.0.0", Change: "major"}}, gitTarget("1:app", "acme/app:1.2.3"))
		for _, s := range c.want {
			if !strings.Contains(facts, s) {
				t.Errorf("%s: %q is not in the facts:\n%.600s", c.name, s, facts)
			}
		}
		for _, s := range c.lack {
			if strings.Contains(facts, s) {
				t.Errorf("%s: %q is in the facts", c.name, s)
			}
		}
		if len(facts) > maxNotes+1500 {
			t.Errorf("%s: %d characters", c.name, len(facts))
		}
	}
}

// While GitHub fails the assessment is not kept, and the AI is not asked; when it
// answers again the next check reads the notes, asks the AI once and keeps that.
func TestFailedNotesAreReadAgain(t *testing.T) {
	for _, c := range []struct {
		name, only string // only: the version whose notes fail; empty, all
	}{{"every version", ""}, {"the major it crosses", "2.0.0"}} {
		w := newWorld()
		w.add(gitTarget("1:app", "acme/app:1.2.3"))
		w.tags["acme/app"] = []string{"1.2.3", "2.0.0", "2.1.0"}
		w.created["acme/app:2.1.0"], w.digests["acme/app:2.1.0"] = w.created["acme/app:2.0.0"], "sha256:21"
		m, _ := setup(t, w, nil)
		m.DefaultAuto = "major"
		notes := &failingNotes{fakeNotes{"2.0.0": "config moved", "2.1.0": "Bug fixes"}, true, c.only}
		ai := &countingAI{}
		m.Notes, m.Assessor = notes, ai
		ctx := context.Background()
		for range 3 {
			m.Check(ctx)
		}
		it, _, _ := m.Item(ctx, "1:app")
		if ai.read != 0 || it.State != StAwaiting || it.Assessment == nil || it.Assessment.By != "heuristic" {
			t.Errorf("%s, failing: AI asked %d times, %s %+v", c.name, ai.read, it.State, it.Assessment)
		}
		notes.down = false
		for range 3 {
			m.Check(ctx)
		}
		it, _, _ = m.Item(ctx, "1:app")
		if ai.read != 1 || it.State != StScheduled || it.Assessment == nil || it.Assessment.By != "ai" {
			t.Errorf("%s, back: AI asked %d times, %s %+v", c.name, ai.read, it.State, it.Assessment)
		}
	}
}

// countingAI counts the notes it reads; like the real one, without notes it
// answers with the heuristic.
type countingAI struct {
	notesAI
	read int
}

func (c *countingAI) Assess(ctx context.Context, image string, from, to upd.Candidate, n *upd.ReleaseNotes) (upd.Assessment, error) {
	if n != nil {
		c.read++
	}
	return c.notesAI.Assess(ctx, image, from, to, n)
}

// failingNotes is GitHub, that answers with an error while it is down.
type failingNotes struct {
	fakeNotes
	down bool
	only string // the one version that fails; empty, all
}

func (f *failingNotes) Notes(ctx context.Context, src, tag string) (*upd.ReleaseNotes, error) {
	if f.down && (f.only == "" || f.only == tag) {
		return nil, errors.New("github: 403")
	}
	return f.fakeNotes.Notes(ctx, src, tag)
}

type fakeNotes map[string]string

func (f fakeNotes) Notes(_ context.Context, _, tag string) (*upd.ReleaseNotes, error) {
	b, ok := f[tag]
	if !ok {
		return nil, nil
	}
	return &upd.ReleaseNotes{Title: tag, Body: b}, nil
}

// notesAI clears what it reads unless the notes say BREAKING.
type notesAI struct{}

func (notesAI) Assess(_ context.Context, _ string, _, _ upd.Candidate, n *upd.ReleaseNotes) (upd.Assessment, error) {
	if n == nil {
		return upd.Assessment{Risk: "medium", By: "heuristic"}, nil
	}
	a := upd.Assessment{Risk: "medium", By: "ai", Summary: "ok"}
	if strings.Contains(n.Body, "BREAKING") {
		a.Breaking = []string{"config moved"}
	}
	return a, nil
}

// clearAll is an AI that clears everything it reads.
type clearAll struct{}

func (clearAll) Assess(_ context.Context, _ string, _, to upd.Candidate, _ *upd.ReleaseNotes) (upd.Assessment, error) {
	return upd.Assessment{Risk: "medium", By: "ai", Summary: "ok"}, nil
}

// A major judged without the AI (orion off) is asked again later instead of
// waiting forever on a cached heuristic.
func TestHeuristicMajorIsAskedAgain(t *testing.T) {
	w := newWorld()
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	w.tags["acme/app"] = []string{"1.2.3", "2.0.0"}
	m, _ := setup(t, w, nil)
	m.DefaultAuto = "major"
	now := time.Now()
	m.Now = func() time.Time { return now }
	ai := &flakyAI{}
	m.Assessor = ai
	ctx := context.Background()
	m.Check(ctx)
	if it, _, _ := m.Item(ctx, "1:app"); it.Assessment == nil || it.Assessment.By != "heuristic" || it.State != StAwaiting {
		t.Fatalf("first: %+v %s", it.Assessment, it.State)
	}
	ai.up = true
	m.Check(ctx)
	if ai.calls != 1 {
		t.Fatalf("asked again too soon: %d", ai.calls)
	}
	now = now.Add(7 * time.Hour)
	m.Check(ctx)
	if it, _, _ := m.Item(ctx, "1:app"); it.Assessment == nil || it.Assessment.By != "ai" {
		t.Fatalf("later: %+v", it.Assessment)
	}
}

type flakyAI struct {
	up    bool
	calls int
}

func (f *flakyAI) Assess(_ context.Context, _ string, _, to upd.Candidate, _ *upd.ReleaseNotes) (upd.Assessment, error) {
	f.calls++
	if !f.up {
		return upd.Assessment{Risk: "medium", By: "heuristic"}, nil
	}
	return upd.Assessment{Risk: "medium", By: "ai"}, nil
}

// A key gets no more than Farranest alone: a pinned image or a database above a
// patch waits for a person even when the change is small and low risk.
func TestKeyRespectsPinnedAndDatabases(t *testing.T) {
	w := newWorld()
	w.add(gitTarget("1:pinned", "acme/app:1.2.3@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"))
	w.add(gitTarget("1:pg", "postgres:16.4"))
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	ctx := context.Background()
	m.Check(ctx)
	key := Actor{Name: "key:hermes", Kind: "apikey"}
	for id, tag := range map[string]string{"1:pinned": "1.2.4", "1:pg": "16.6"} {
		_, err := m.Apply(ctx, id, tag, key, false)
		var ae *ApplyError
		if !errors.As(err, &ae) || ae.Code != "approval_required" {
			t.Errorf("%s → %s by a key: %v", id, tag, err)
		}
	}
	if rs, _ := m.Runs(ctx, "", 50); len(rs) != 0 {
		t.Fatalf("%d runs started", len(rs))
	}
}

// A person pins an image while a check waits for the registry: the check read
// the policy before, and must not bring it back.
func TestPolicyChangedDuringCheck(t *testing.T) {
	w := newWorld()
	app := gitTarget("1:app", "acme/app:1.2.3")
	app.Labels["farranest.update.auto"] = "none"
	w.add(app)
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	ctx := context.Background()
	m.Check(ctx)
	w.onTags = func() {
		if _, err := m.SetPolicy(ctx, "1:app", PolicyInput{Kind: "pinned", Auto: "none"}, "sam"); err != nil {
			t.Error(err)
		}
	}
	m.Check(ctx)
	if w.onTags != nil {
		t.Fatal("the check did not ask the registry")
	}
	if it, _, _ := m.Item(ctx, "1:app"); it.Strategy.Kind != "pinned" {
		t.Fatalf("the check brought the old policy back: %+v", it.Strategy)
	}
}

func TestMajorNeedsPerson(t *testing.T) {
	w := newWorld()
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	ctx := context.Background()
	m.Check(ctx)
	waitRun(t, m, mustRuns(t, m)[0].ID) // the patch goes alone
	if _, err := m.SetPolicy(ctx, "1:app", PolicyInput{Kind: "semver", Constraint: ">=1.0.0", Auto: "patch"}, "sam"); err != nil {
		t.Fatal(err)
	}
	it, _, _ := m.Item(ctx, "1:app")
	if it.Available == nil || it.Available.Tag != "2.0.0" || it.State != StAwaiting {
		t.Fatalf("major: %+v", it)
	}
	_, err := m.Apply(ctx, "1:app", "", Actor{Name: "key:hermes", Kind: "apikey"}, false)
	var ae *ApplyError
	if !errors.As(err, &ae) || ae.Code != "approval_required" {
		t.Fatalf("a key applying a major must need approval, got %v", err)
	}
	if w.changeCalls != 1 {
		t.Fatal("nothing must change before approval")
	}
	// A person can.
	r, err := m.Apply(ctx, "1:app", "", Actor{Name: "sam", Kind: "user"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if r = waitRun(t, m, r.ID); r.State != RSucceeded || r.To.Tag != "2.0.0" {
		t.Fatalf("%+v", r)
	}
}

func TestGitOpsCommitSucceeds(t *testing.T) {
	w := newWorld()
	mon := int64(4)
	tg := gitTarget("1:app", "acme/app:1.2.3")
	tg.MonitorID = &mon
	w.add(tg)
	m, d := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	ctx := context.Background()
	m.Check(ctx)
	it, _, _ := m.Item(ctx, "1:app")
	if it.Source != "gitops" || it.Repo == nil || it.Repo.Path != "stacks/app/compose.yaml" {
		t.Fatalf("gitops source: %+v", it)
	}
	var run Run
	for _, r := range mustRuns(t, m) {
		run = r
	}
	run = waitRun(t, m, run.ID)
	if run.State != RSucceeded || run.Mode != "commit" || run.Commit == nil || run.Commit.SHA != "abc1234def" {
		t.Fatalf("%+v", run)
	}
	if run.Actor != "system" {
		t.Errorf("actor %s", run.Actor)
	}
	if len(w.commits) != 1 || !strings.Contains(w.commits[0], "1.2.3 → 1.2.4") {
		t.Errorf("commits %v", w.commits)
	}
	if len(w.inplace) != 0 {
		t.Error("a GitOps container must not be touched on the host")
	}
	joined := strings.Join(d.calls, ",")
	if !strings.Contains(joined, "POST /api/v1/maintenance") || !strings.Contains(joined, "DELETE /api/v1/maintenance/9") {
		t.Errorf("maintenance: %v", d.calls)
	}
	if got := w.notices(1); len(got) != 1 || got[0].Kind != "update.succeeded" || got[0].Webhook == nil {
		t.Errorf("notified %+v", got)
	}
}

// Unreadable logs don't fail the update, but verify must not claim "no errors".
func TestVerifySaysWhenLogsAreUnreadable(t *testing.T) {
	w := newWorld()
	w.logsErr = errors.New("docker logs: 403 Forbidden")
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	m.Check(context.Background())
	run := waitRun(t, m, mustRuns(t, m)[0].ID)
	if run.State != RSucceeded {
		t.Fatalf("%+v", run)
	}
	var verify string
	for _, st := range run.Steps {
		if st.Name == "verify" {
			verify = st.Message
		}
	}
	if !strings.Contains(verify, "could not be read") {
		t.Errorf("verify: %q", verify)
	}
}

func mustRuns(t *testing.T, m *Manager) []Run {
	t.Helper()
	runs, _ := m.Runs(context.Background(), "", 10)
	if len(runs) == 0 {
		t.Fatal("no runs")
	}
	return runs
}

func TestVerifyFailureRevertsWithCommit(t *testing.T) {
	w := newWorld()
	w.unhealthy = true
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	ctx := context.Background()
	m.Check(ctx)
	run := waitRun(t, m, mustRuns(t, m)[0].ID)
	if run.State != RReverted || run.RevertCommit == nil || run.RevertCommit.SHA != "rev9876" || w.reverts != 1 {
		t.Fatalf("%+v", run)
	}
	if run.Diagnosis == nil || !strings.Contains(*run.Diagnosis, "healthcheck") {
		t.Errorf("diagnosis %v", run.Diagnosis)
	}
	if !strings.Contains(w.targets["1:app"].Image, "1.2.3") {
		t.Errorf("not back: %s", w.targets["1:app"].Image)
	}
	if got := w.notices(1); len(got) == 0 || got[0].Kind != "update.failed" {
		t.Errorf("notified %+v", got)
	}
	// The failed version isn't tried again alone.
	m.Check(ctx)
	it, _, _ := m.Item(ctx, "1:app")
	if it.State != StFailed || w.changeCalls != 1 {
		t.Errorf("after revert: %s, %d changes", it.State, w.changeCalls)
	}
}

func TestNeverDeploysRevertsCommit(t *testing.T) {
	w := newWorld()
	w.deploy = false
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	m.Check(context.Background())
	run := waitRun(t, m, mustRuns(t, m)[0].ID)
	if run.State != RReverted || w.reverts != 1 || !strings.Contains(*run.Diagnosis, "was not deployed") {
		t.Fatalf("%+v %v", run, *run.Diagnosis)
	}
}

func TestPullRequestWaitsForMerge(t *testing.T) {
	w := newWorld()
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0; s.DefaultMode = "pr" })
	ctx := context.Background()
	m.Check(ctx)
	run := waitRun(t, m, mustRuns(t, m)[0].ID)
	if run.State != RPROpen || run.PR == nil || run.PR.Number != 7 {
		t.Fatalf("%+v", run)
	}
	if !m.Idle() {
		t.Fatal("a PR waiting for a person must not hold the queue")
	}
	go m.watchPRs(m.ctx())
	time.Sleep(30 * time.Millisecond)
	if r, _ := m.Run(ctx, run.ID); r.State != RPROpen {
		t.Fatalf("still open: %s", r.State)
	}
	w.mu.Lock()
	w.merged = true
	w.mu.Unlock()
	for i := 0; i < 1000 && !finished(run.State); i++ {
		time.Sleep(3 * time.Millisecond)
		run, _ = m.Run(ctx, run.ID)
	}
	if run.State != RSucceeded || run.PR.State != "merged" {
		t.Fatalf("%+v", run)
	}
}

// pr_automerge that the git host won't merge (protected branch): the PR is open,
// so the run waits for a person and, once merged, deploys and verifies it
// (before, the run failed and a later merge deployed unverified).
func TestAutomergeRefusedWaitsForMerge(t *testing.T) {
	w := newWorld()
	w.refuseMerge = true
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0; s.DefaultMode = "pr_automerge" })
	ctx := context.Background()
	m.Check(ctx)
	run := waitRun(t, m, mustRuns(t, m)[0].ID)
	if run.State != RPROpen || run.PR == nil || run.PR.Number != 7 || run.Change == nil {
		t.Fatalf("%+v", run)
	}
	w.mu.Lock()
	w.merged = true
	w.mu.Unlock()
	m.enqueue(run.ID)
	if run = waitRun(t, m, run.ID); run.State != RSucceeded || run.PR.State != "merged" {
		t.Fatalf("%+v", run)
	}
	names := []string{}
	for _, st := range run.Steps {
		names = append(names, st.Name)
	}
	if strings.Join(names, " ") != "maintenance pr merge deploy verify notify" {
		t.Fatalf("steps %v", names)
	}
}

// In mode «pr» the way back is a PR: until someone merges it the broken
// version keeps running, so the run can't say it was reverted.
func TestPullRequestRevertIsNotReverted(t *testing.T) {
	w := newWorld()
	w.unhealthy, w.revertPR = true, true
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0; s.DefaultMode = "pr" })
	ctx := context.Background()
	m.Check(ctx)
	run := waitRun(t, m, mustRuns(t, m)[0].ID)
	w.mu.Lock()
	w.merged = true
	w.mu.Unlock()
	m.enqueue(run.ID)
	run = waitRun(t, m, run.ID)
	if run.State != RRevertFailed || run.Diagnosis == nil || !strings.Contains(*run.Diagnosis, "https://git/pr/8") {
		t.Fatalf("%+v", run)
	}
}

func TestInPlaceDigestAndRollbackOnErrors(t *testing.T) {
	w := newWorld()
	w.digests["acme/web:latest"] = "sha256:new"
	w.add(Target{ID: "1:web", Name: "web", Local: true, Image: "acme/web:latest", Digests: []string{"docker.io/acme/web@sha256:old"}})
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	ctx := context.Background()
	m.Check(ctx)
	run := waitRun(t, m, mustRuns(t, m)[0].ID)
	if run.State != RSucceeded || run.Mode != "inplace" || len(w.inplace) != 1 || w.changeCalls != 0 {
		t.Fatalf("%+v %v", run, w.inplace)
	}
	// The digest that was assessed (and is old enough), not what the tag
	// points to when the run starts.
	if fmt.Sprint(w.pulls) != "[acme/web:latest@sha256:new]" {
		t.Fatalf("pulls %v", w.pulls)
	}
	// "Revert to this version" goes back to the old digest of the same tag.
	for !m.Idle() { // the run's end re-checks the container
		time.Sleep(3 * time.Millisecond)
	}
	back, err := m.Revert(ctx, run.ID, Actor{Name: "sam", Kind: "user"}, true)
	if err != nil {
		t.Fatal(err)
	}
	waitRun(t, m, back.ID)
	w.mu.Lock()
	pulls := fmt.Sprint(w.pulls)
	w.mu.Unlock()
	if pulls != "[acme/web:latest@sha256:new acme/web:latest@sha256:old]" {
		t.Fatalf("pulls %v", pulls)
	}

	// New errors in the logs after recreating → roll back to the old image.
	w2 := newWorld()
	w2.digests["acme/web:latest"] = "sha256:new"
	w2.add(Target{ID: "1:web", Name: "web", Local: true, Image: "acme/web:latest", Digests: []string{"docker.io/acme/web@sha256:old"}})
	for i := 0; i < 400; i++ {
		w2.breakLogs = append(w2.breakLogs, LogLine{Line: "FATAL: could not open database"})
	}
	m2, _ := setup(t, w2, func(s *settings.Updates) { s.MinAgeDays = 0 })
	m2.Check(ctx)
	run = waitRun(t, m2, mustRuns(t, m2)[0].ID)
	if run.State != RReverted || len(w2.inplace) != 2 || w2.inplace[1] != "rollback web" {
		t.Fatalf("%+v %v", run, w2.inplace)
	}
}

func TestInPlaceOffRefuses(t *testing.T) {
	w := newWorld()
	w.digests["acme/web:latest"] = "sha256:new"
	w.add(Target{ID: "1:web", Name: "web", Local: true, Image: "acme/web:latest", Digests: []string{"docker.io/acme/web@sha256:old"}})
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0; s.InPlace = false })
	ctx := context.Background()
	m.Check(ctx)
	_, err := m.Apply(ctx, "1:web", "", Actor{Name: "sam", Kind: "user"}, true)
	var ae *ApplyError
	if !errors.As(err, &ae) || ae.Code != "inplace_off" {
		t.Fatalf("%v", err)
	}
}

// Two containers of one compose project update one after the other: an app
// and its database are verified together, not blamed for each other.
func TestSameProjectOneAtATime(t *testing.T) {
	a, b := twoRuns(t, "stack", "stack")
	// The second one's first step starts after the first one ended.
	if b.Steps[0].At == nil || a.EndedAt == nil || b.Steps[0].At.Before(*a.EndedAt) {
		t.Fatalf("overlap: %v %v", a.EndedAt, b.Steps[0].At)
	}
}

// Different projects don't wait for each other's verification window.
func TestOtherProjectsSideBySide(t *testing.T) {
	a, b := twoRuns(t, "ha", "jellyfin")
	if b.Steps[0].At == nil || a.EndedAt == nil || !b.Steps[0].At.Before(*a.EndedAt) {
		t.Fatalf("they waited: %v %v", a.EndedAt, b.Steps[0].At)
	}
}

func twoRuns(t *testing.T, p1, p2 string) (Run, Run) {
	t.Helper()
	w := newWorld()
	for id, p := range map[string]string{"1:app": p1, "1:app2": p2} {
		tg := gitTarget(id, "acme/app:1.2.3")
		tg.Labels["com.docker.compose.project"] = p
		w.add(tg)
	}
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	ctx := context.Background()
	m.Check(ctx)
	runs := mustRuns(t, m)
	if p1 == p2 {
		// Farranest alone only starts what can run now; a person's apply waits
		// in the queue behind the run of the same project.
		if len(runs) != 1 {
			t.Fatalf("%d runs started alone in one project", len(runs))
		}
		other := "1:app2"
		if runs[0].ContainerID == other {
			other = "1:app"
		}
		if _, err := m.Apply(ctx, other, "", Actor{Name: "sam", Kind: "user"}, true); err != nil {
			t.Fatal(err)
		}
		runs = mustRuns(t, m)
	}
	if len(runs) != 2 {
		t.Fatalf("%d runs", len(runs))
	}
	return waitRun(t, m, runs[1].ID), waitRun(t, m, runs[0].ID)
}

func TestRevertToVersion(t *testing.T) {
	w := newWorld()
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	ctx := context.Background()
	m.Check(ctx)
	first := waitRun(t, m, mustRuns(t, m)[0].ID)
	m.Check(ctx)
	back, err := m.Revert(ctx, first.ID, Actor{Name: "sam", Kind: "user"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if back.To.Tag != "1.2.3" || back.RevertOf == nil || *back.RevertOf != first.ID {
		t.Fatalf("%+v", back)
	}
	back = waitRun(t, m, back.ID)
	if back.State != RSucceeded || !strings.Contains(w.commits[1], "roll app back to 1.2.3") {
		t.Fatalf("%+v %v", back, w.commits)
	}
}

func TestWindows(t *testing.T) {
	loc := time.Local
	at := func(day, h, m int) time.Time { return time.Date(2026, 11, 22+day, h, m, 0, 0, loc) } // 23 Nov 2026 = Monday
	night := []settings.UpdateWindow{{Days: []int{1}, From: "23:00", To: "02:00"}}
	cases := []struct {
		t    time.Time
		want bool
	}{
		{at(1, 23, 30), true},  // Monday night
		{at(2, 1, 30), true},   // Tuesday early: still Monday's window
		{at(2, 2, 0), false},   // ends
		{at(2, 23, 30), false}, // Tuesday isn't in the list
		{at(1, 12, 0), false},
	}
	for _, c := range cases {
		if got := inWindow(night, c.t); got != c.want {
			t.Errorf("%v: %v", c.t, got)
		}
	}
	if !inWindow(nil, at(3, 12, 0)) {
		t.Error("no windows = always")
	}
	next := nextWindow(night, at(1, 12, 0))
	if next.Hour() != 23 || next.Weekday() != time.Monday {
		t.Errorf("next %v", next)
	}
}

func TestMatchServiceLinksContainersToTiles(t *testing.T) {
	svcs := []ServiceRef{{ID: 1, Name: "Immich", Source: "manual"}, {ID: 2, Name: "Paperless-ngx", Source: "manual"},
		{ID: 3, Name: "Jelly", Source: "docker", SourceRef: "jellyfin"}, {ID: 4, Name: "Home Assistant"}}
	for name, want := range map[string]int64{"immich-server": 1, "paperless": 2, "jellyfin": 3, "home-assistant": 4} {
		if got := matchService(name, svcs); got == nil || got.ID != want {
			t.Errorf("%s → %v, want %d", name, got, want)
		}
	}
	if got := matchService("speedtest-tracker", svcs); got != nil {
		t.Errorf("unrelated container matched %d", got.ID)
	}
}

func TestReadOnlyNeverApplies(t *testing.T) {
	w := newWorld()
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	m.ReadOnly = true
	ctx := context.Background()
	m.Check(ctx)
	_, err := m.Apply(ctx, "1:app", "", Actor{Name: "sam", Kind: "user"}, true)
	var ae *ApplyError
	if !errors.As(err, &ae) || ae.Code != "read_only" {
		t.Fatalf("apply in read-only mode: %v", err)
	}
	if runs, _ := m.Runs(ctx, "", 10); w.changeCalls != 0 || len(runs) != 0 {
		t.Fatalf("read-only mode changed something: %d calls", w.changeCalls)
	}
}

// A timeout or a 5xx from the git host says nothing about the version: it is
// tried again. A 403 is configuration (the token), and stays failed.
func TestGitPushFailure(t *testing.T) {
	for _, c := range []struct {
		name      string
		err       error
		transient bool
	}{
		{"timeout", fmt.Errorf("push: %w", context.DeadlineExceeded), true},
		{"500", &gitops.APIError{Status: 500, Message: "boom"}, true},
		{"403", &gitops.APIError{Status: 403, Message: "token without write permission"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld()
			w.add(gitTarget("1:app", "acme/app:1.2.3"))
			w.changeErr = c.err
			m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
			ctx := context.Background()
			m.Check(ctx)
			var run Run
			for _, r := range mustRuns(t, m) {
				run = r
			}
			run = waitRun(t, m, run.ID)
			if run.State != RFailed || run.Transient != c.transient {
				t.Fatalf("%+v", run)
			}
			// The item is re-evaluated after the run ends, asynchronously.
			var it Item
			for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				it, _, _ = m.Item(ctx, "1:app")
				if it.State != StScheduled && it.State != StInProgress {
					break
				}
			}
			if blocked := it.State == StFailed; blocked == c.transient {
				t.Fatalf("state %s", it.State)
			}
			if c.transient {
				w.mu.Lock()
				w.changeErr = nil
				w.mu.Unlock()
				m.Check(ctx)
				var ok bool
				for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && !ok; time.Sleep(20 * time.Millisecond) {
					for _, r := range mustRuns(t, m) {
						ok = ok || r.State == RSucceeded
					}
				}
				if !ok {
					t.Fatal("not retried")
				}
			}
		})
	}
}

// Overview's count is the rows Containers marks with an arrow: a version
// waiting its days and a rolled-back one count too, a failed check doesn't.
func TestWidgetCountsEveryPendingVersion(t *testing.T) {
	m, _ := setup(t, newWorld(), nil)
	newer := &Available{Tag: "2.0"}
	m.mu.Lock()
	for id, it := range map[string]Item{
		"1:a": {State: StAvailable, Available: newer},
		"1:b": {State: StWaitingAge, Available: newer},
		"1:c": {State: StAwaiting, Available: newer},
		"1:d": {State: StFailed, Available: newer},
		"1:e": {State: StFailed},
		"1:f": {State: StUpToDate},
		"1:g": {State: StPinned},
	} {
		it.ContainerID = id
		m.items[id] = &it
	}
	m.mu.Unlock()
	w := m.Widget(context.Background())
	if w["available"] != 4 || w["awaiting"] != 1 {
		t.Errorf("available %v, awaiting %v; want 4 and 1", w["available"], w["awaiting"])
	}
}

// A version outside the rule is announced once per container and version,
// also after a restart; a newer one is announced again, and a major that
// waits for a person is left to its approval.
func TestBeyondIsAnnouncedOnce(t *testing.T) {
	w := newWorld()
	add := func(repo string, tags ...string) {
		w.tags[repo] = tags
		for _, tag := range tags {
			w.created[repo+":"+tag] = time.Now().Add(-30 * 24 * time.Hour)
			w.digests[repo+":"+tag] = "sha256:" + tag + repo
		}
	}
	add("acme/photos", "v3", "v3.4.3", "v4", "v4.0.0")
	w.add(Target{ID: "1:photos", Name: "photos", Image: "ghcr.io/acme/photos:v3",
		Labels: map[string]string{"wud.tag.include": "^v3$"}, Digests: []string{"ghcr.io/acme/photos@" + w.digests["acme/photos:v3"]}})
	m, _ := setup(t, w, nil)
	ctx := context.Background()
	beyond := func() []notify.Notification {
		w.mu.Lock()
		defer w.mu.Unlock()
		var out []notify.Notification
		for _, n := range w.notified {
			if n.Kind == "update.beyond" {
				out = append(out, n)
			}
		}
		return out
	}
	m.Check(ctx)
	m.Check(ctx)
	got := beyond()
	if len(got) != 1 || got[0].Title != "New version outside its rule: photos" || got[0].Severity != notify.SeverityInfo || !strings.Contains(got[0].Message, "v4.0.0") {
		t.Fatalf("after two checks: %+v", got)
	}
	// A restart reads what was announced from the database.
	it, _, _ := m.Item(ctx, "1:photos")
	again := &Manager{DB: m.DB, Notify: func(n notify.Notification) { t.Errorf("announced again after a restart: %s", n.Title) }}
	again.noticeBeyond(ctx, []*Item{&it})

	// A patch over the last version announced is not worth a notice.
	add("acme/photos", "v3", "v3.4.3", "v4", "v4.0.0", "v4.0.1")
	m.Check(ctx)
	if got := beyond(); len(got) != 1 {
		t.Fatalf("a patch was announced: %+v", got)
	}
	// A minor is, compared with the last one announced (v4.0.0).
	add("acme/photos", "v3", "v3.4.3", "v4", "v4.0.0", "v4.0.1", "v4.1.0")
	m.Check(ctx)
	if got := beyond(); len(got) != 2 || !strings.Contains(got[1].Message, "v4.1.0") {
		t.Fatalf("a minor: %+v", got)
	}
	add("acme/photos", "v3", "v3.4.3", "v4", "v4.0.0", "v4.0.1", "v4.1.0", "v5.0.0")
	m.Check(ctx)
	if got := beyond(); len(got) != 3 || !strings.Contains(got[2].Message, "v5.0.0") {
		t.Fatalf("a newer version: %+v", got)
	}

	held := Item{ContainerID: "1:db", Name: "db", CurrentTag: "1.2.3", Beyond: &Beyond{Tag: "2.0.0", Held: "the agent has not read the notes"}}
	quiet := &Manager{DB: m.DB, Notify: func(n notify.Notification) { t.Errorf("a held major was announced: %s", n.Title) }}
	quiet.noticeBeyond(ctx, []*Item{&held})
}

// S49: recreating failed and so did putting the old container back: the app
// is down, so the run is revert_failed and never retried on its own.
func TestInPlaceUndoFailureIsRevertFailed(t *testing.T) {
	w := newWorld()
	w.digests["acme/web:latest"] = "sha256:new"
	w.add(Target{ID: "1:web", Name: "web", Local: true, Image: "acme/web:latest", Digests: []string{"docker.io/acme/web@sha256:old"}})
	w.recreateErr = &upd.UndoFailedError{Err: errors.New("the new container does not start: exec format error"), Undo: errors.New("start: exec format error")}
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	m.Check(context.Background())
	run := waitRun(t, m, mustRuns(t, m)[0].ID)
	if run.State != RRevertFailed || run.Transient || run.Diagnosis == nil || strings.Contains(*run.Diagnosis, "left as it was") {
		t.Fatalf("%+v", run)
	}
}

// An «Update?» (A) being decided when what waits changed (the check moved on
// from it), then reopened (its handler failed, or a restart): the next check
// closes A instead of leaving it open forever with the old version.
func TestStaleUpdateApprovalIsClosed(t *testing.T) {
	w := newWorld()
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	m, _ := setup(t, w, nil)
	m.DefaultAuto = "major"
	m.Notes, m.Assessor = fakeNotes{"1.2.4": "Bug fixes"}, notesAI{}
	m.Review = review.New(m.DB, events.NewHub())
	ctx := context.Background()
	m.Check(ctx)
	first, _ := m.Review.List(ctx, false)
	if len(first) != 1 {
		t.Fatalf("%+v", first)
	}
	a := first[0].ID
	m.DB.Exec(`UPDATE review_items SET decided_at=1, decided_by='sam' WHERE id=?`, a)
	m.DB.Exec(`UPDATE update_policies SET review_tag='1.9.0@sha256:old' WHERE container_id='1:app'`) // what A was about
	m.Check(ctx)
	m.DB.Exec(`UPDATE review_items SET decided_at=NULL, decided_by=NULL WHERE id=?`, a) // A reopened
	m.Check(ctx)
	if it, _, _ := m.Review.Get(ctx, a); it.State == "open" {
		t.Fatalf("the stale «Update?» stays open: %+v", it)
	}
}

// A run parked waiting for its PR to be merged keeps its pilot action alive
// across a restart; a finished one doesn't.
func TestPilotRunActiveWhilePROpen(t *testing.T) {
	w := newWorld()
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	m, _ := setup(t, w, nil)
	ctx := context.Background()
	run := &Run{ContainerID: "1:app", Name: "app", From: Version{Tag: "1.2.3"}, To: Version{Tag: "1.2.4"}, Mode: "pr", Actor: "pilot",
		ActorKind: "system", State: RPROpen, StartedAt: time.Now(), PilotID: 7}
	if err := m.saveRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	if !m.PilotRunActive(ctx, 7) || m.PilotRunActive(ctx, 8) {
		t.Fatal("a PR waiting to be merged is a live flow")
	}
	run.State = RSucceeded
	m.saveRun(ctx, run)
	if m.PilotRunActive(ctx, 7) {
		t.Fatal("a finished run is not")
	}
}

// Going back from an image under the same tag lasts: that image does not come
// again by itself, and a later one does.
func TestRevertOfADigestLasts(t *testing.T) {
	w := newWorld()
	ctx := context.Background()
	runs := func(digest string) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.targets["1:web"].Digests = []string{"docker.io/acme/web@" + digest}
	}
	w.digests["acme/web:latest"] = "sha256:bbb"
	w.add(Target{ID: "1:web", Name: "web", Local: true, Image: "acme/web:latest", Digests: []string{"docker.io/acme/web@sha256:aaa"}})
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	m.Check(ctx)
	first := waitRun(t, m, mustRuns(t, m)[0].ID)
	waitIdle(t, m)
	runs("sha256:bbb")
	m.Check(ctx)
	back, err := m.Revert(ctx, first.ID, Actor{Name: "sam", Kind: "user"}, true)
	if err != nil {
		t.Fatal(err)
	}
	waitRun(t, m, back.ID)
	waitIdle(t, m)
	runs("sha256:aaa")
	m.Check(ctx)
	waitIdle(t, m)
	if it := m.cached("1:web"); it.State != StSkipped || len(mustRuns(t, m)) != 2 {
		t.Fatalf("the image left behind came again: %s, %d runs", it.State, len(mustRuns(t, m)))
	}
	if it, err := m.Skip(ctx, "1:web", "", "sam"); err != nil || it.State != StScheduled {
		t.Fatalf("offering it again: %s %v", it.State, err)
	}
	if _, err := m.Skip(ctx, "1:web", "latest@sha256:bbb", "sam"); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	w.digests["acme/web:latest"] = "sha256:ccc"
	w.mu.Unlock()
	m.Check(ctx)
	waitIdle(t, m)
	if rs := mustRuns(t, m); len(rs) != 3 || rs[0].To.Digest != "sha256:ccc" {
		t.Fatalf("a later image must come: %d runs", len(rs))
	}
}

// The app is back; only the failed container could not be deleted.
func TestInPlaceRollbackThatLeavesTheFailedContainer(t *testing.T) {
	w := newWorld()
	w.digests["acme/web:latest"] = "sha256:new"
	w.add(Target{ID: "1:web", Name: "web", Local: true, Image: "acme/web:latest", Digests: []string{"docker.io/acme/web@sha256:old"}})
	for range 400 {
		w.breakLogs = append(w.breakLogs, LogLine{Line: "FATAL: could not open database"})
	}
	w.rollbackErr = errors.New("rolled back, but the failed container could not be removed: Docker answered 500: busy")
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	m.Check(context.Background())
	run := waitRun(t, m, mustRuns(t, m)[0].ID)
	if run.State != RReverted || !strings.Contains(*run.Diagnosis, "web-farranest-failed-") {
		t.Fatalf("%+v", run)
	}
}

// Undoing an old skip must not drop the one that came after it.
func TestUndoSkipKeepsALaterOne(t *testing.T) {
	w := newWorld()
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	m, _ := setup(t, w, nil)
	l := audit.New(m.DB, events.NewHub())
	m.RegisterUndo(l)
	m.Audit = func(ctx context.Context, actor, action, target, summary string, undo *audit.Undo) {
		l.Record(ctx, actor, action, target, summary, undo)
	}
	ctx := context.Background()
	m.Check(ctx)
	last := func() (id int64) {
		m.DB.QueryRow(`SELECT max(id) FROM audit`).Scan(&id)
		return id
	}
	skip := func(tag string) int64 {
		t.Helper()
		if _, err := m.Skip(ctx, "1:app", tag, "alex"); err != nil {
			t.Fatal(err)
		}
		return last()
	}
	undo := func(id int64, want string) {
		t.Helper()
		if err := l.Undo(ctx, id, "alex"); err != nil {
			t.Fatal(err)
		}
		if got := m.policy(ctx, "1:app").SkipTag; got != want {
			t.Fatalf("skipped %q, want %q", got, want)
		}
	}
	first := skip("2.0.0")
	second := skip("2.1.0")
	if err := l.Undo(ctx, first, "alex"); err == nil {
		t.Error("the first undo went through")
	}
	if got := m.policy(ctx, "1:app").SkipTag; got != "2.1.0" {
		t.Fatalf("skipped %q", got)
	}
	undo(second, "2.0.0")
	again := last()
	undo(first, "") // refused before, not spent
	if err := l.Undo(ctx, again, "alex"); err == nil {
		t.Error("undoing the undo of the second went through after another change")
	}
	undo(last(), "2.0.0")

	// An entry from before Set was written down.
	l.Record(ctx, "alex", "update.skip", "container:1:app", "old", audit.NewUndo("update.skip", map[string]string{"container": "1:app", "tag": "1.9.0"}))
	undo(last(), "1.9.0")
}
