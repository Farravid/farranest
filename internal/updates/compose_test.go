package updates

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/gitops"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/upd"
)

// hostWorld is the agent of the fake machine: compose files on disk and
// docker compose pull/up, which make the container run what the file says.
type hostWorld struct {
	*world
	files map[string]string
	saved map[string]map[string]string
	// needsCache: 1.2.4 only starts healthy with CACHE_DIR in the compose
	// (what the AI's fix adds).
	needsCache bool
	upFails    bool   // docker compose can't bring the new version up
	upErr      string // the message of that failure (default: pull access denied)
	offline    bool   // the machine's agent isn't connected
	replyLost  bool   // compose.write writes, but its answer never arrives

	ups      []string
	forgets  int
	restores int

	// The app's data: the newest version that ran on it, which migrated it (an
	// older one does not undo that). snaps are the copies; snapErr makes
	// copying fail; noData: it mounts no data folders.
	data       string
	snaps      map[string]string
	snapLog    []string
	snapErr    error
	noData     bool
	leftOut    []string // mounts the copy does not include
	oldAgent   bool     // it does not say what it left out
	failTag    string   // this version starts unhealthy
	upFailsTag string   // docker compose can't bring this version up
	readErr    error    // what the agent answers to compose.read
	envErr     error    // why it can't start the app with its --env-file
	upEnvs     []string // the --env-file files of each docker compose up
	// hook runs once an order had its effect; its error replaces the answer.
	hook func(op string) error
}

var errOffline = errors.New("the agent of machine 1 is not connected")

const hostCompose = "/opt/appdata/app/compose.yaml"

func newHostWorld(w *world) *hostWorld {
	return &hostWorld{world: w, saved: map[string]map[string]string{}, data: "1.2.3", snaps: map[string]string{}, files: map[string]string{
		hostCompose: testCompose, "/opt/appdata/app/app.env": testEnv,
		"/opt/appdata/web/compose.yaml": "services:\n  web:\n    image: acme/web:latest\n",
	}}
}

func hexsum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func composeTarget(name, image string) Target {
	wd := "/opt/appdata/" + name
	return Target{ID: "1:" + name, MachineID: 1, Local: true, Name: name, Image: image, Labels: map[string]string{
		"com.docker.compose.project": name, "com.docker.compose.project.working_dir": wd,
		"com.docker.compose.project.config_files": wd + "/compose.yaml", "com.docker.compose.service": name}}
}

func (h *hostWorld) Locate(_ context.Context, machine int64, project, wd string, files []string, service, image string) (*upd.HostLocation, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.offline {
		return nil, errOffline
	}
	c, ok := h.files[files[0]]
	if !ok {
		return nil, nil
	}
	loc := &upd.HostLocation{MachineID: machine, Project: project, WorkingDir: wd, Files: files, Path: files[0], Service: service}
	line, err := gitops.ImageLine([]byte(c), service, image)
	if err != nil {
		return loc, err
	}
	loc.Line = line
	return loc, nil
}

func (h *hostWorld) EnvFiles(_ context.Context, _ upd.HostLocation, files []string) ([]string, error) {
	return files, h.envErr
}

func (h *hostWorld) ReadFile(_ context.Context, _ int64, p string) (*upd.RepoFile, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.offline {
		return nil, errOffline
	}
	if h.readErr != nil {
		return nil, h.readErr
	}
	c, ok := h.files[p]
	if !ok {
		return nil, fmt.Errorf("no existe %s", p)
	}
	return &upd.RepoFile{Path: p, Content: []byte(c), SHA: hexsum(c)}, nil
}

func (h *hostWorld) WriteFiles(_ context.Context, machine int64, id string, files []upd.RepoFile) (upd.HostEdit, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	e := upd.HostEdit{ID: id, MachineID: machine, After: map[string]string{}}
	old := map[string]string{}
	for _, f := range files {
		if hexsum(h.files[f.Path]) != f.SHA {
			return e, fmt.Errorf("%s changed", f.Path)
		}
		old[f.Path] = h.files[f.Path]
	}
	for _, f := range files {
		h.files[f.Path] = string(f.Content)
		e.After[f.Path] = hexsum(string(f.Content))
	}
	h.saved[id] = old
	if h.replyLost {
		return upd.HostEdit{}, errors.New("the agent of machine 1 did not answer")
	}
	return e, nil
}

func (h *hostWorld) Restore(_ context.Context, e upd.HostEdit) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.offline {
		return errOffline
	}
	h.restores++
	for p, c := range h.saved[e.ID] {
		h.files[p] = c
	}
	return nil
}

func (h *hostWorld) Forget(_ context.Context, e upd.HostEdit) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.forgets++
	delete(h.saved, e.ID)
	return nil
}

func (h *hostWorld) Up(_ context.Context, loc upd.HostLocation, from, to string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.offline {
		return errOffline
	}
	c := h.files[loc.Path]
	var image string
	for _, l := range strings.Split(c, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "image: "); ok {
			image = v
		}
	}
	r, _ := upd.ParseImageRef(image)
	h.ups = append(h.ups, fmt.Sprintf("%s %s %s", loc.Service, r.Tag, from))
	h.upEnvs = append(h.upEnvs, strings.Join(loc.EnvFiles, ","))
	if h.upFails && r.Tag == "1.2.4" || r.Tag == h.upFailsTag {
		if h.upErr != "" {
			return errors.New(h.upErr)
		}
		return fmt.Errorf("pull access denied")
	}
	h.setImage(loc.Service, r)
	for _, t := range h.targets {
		if t.Name != loc.Service {
			continue
		}
		t.State = "running"
		if from != "" {
			t.Digests = []string{from}
		} else if r.Tag == "latest" {
			t.Digests = []string{r.Name() + "@sha256:fresh"}
		}
		if h.needsCache && r.Tag == "1.2.4" && !strings.Contains(c, "CACHE_DIR") || r.Tag == h.failTag && from == "" {
			t.Health = "unhealthy"
		}
		if loc.Service == "app" && from == "" && r.Tag > h.data {
			h.data = r.Tag
		}
		if h.breakLogs != nil && r.Tag == "1.2.4" {
			h.logs[t.ID] = h.breakLogs
		}
	}
	if h.hook != nil {
		return h.hook("up")
	}
	return nil
}

func (h *hostWorld) Snapshot(_ context.Context, loc upd.HostLocation, id string, max int64) (upd.Snapshot, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.snapErr != nil {
		return upd.Snapshot{}, h.snapErr
	}
	if h.noData {
		return upd.Snapshot{ID: id, MachineID: loc.MachineID, LeftOut: h.left()}, nil
	}
	h.snaps[id] = h.data
	h.snapLog = append(h.snapLog, "copy "+h.data)
	if h.hook != nil {
		if err := h.hook("copy"); err != nil {
			return upd.Snapshot{}, err
		}
	}
	return upd.Snapshot{ID: id, MachineID: loc.MachineID, Paths: []string{"/opt/appdata/app/db"}, Bytes: 3 << 20, LeftOut: h.left(), Dir: "/var/lib/farranest-agent/copias/" + id}, nil
}

func (h *hostWorld) left() []string {
	if h.oldAgent {
		return nil
	}
	return append([]string{}, h.leftOut...)
}

func (h *hostWorld) RestoreSnapshot(_ context.Context, _ upd.HostLocation, s upd.Snapshot) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.offline {
		return errOffline
	}
	h.data = h.snaps[s.ID]
	h.snapLog = append(h.snapLog, "restore "+h.data)
	return nil
}

func (h *hostWorld) ForgetSnapshot(_ context.Context, s upd.Snapshot) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.offline {
		return errOffline
	}
	delete(h.snaps, s.ID)
	h.snapLog = append(h.snapLog, "forget")
	return nil
}

var hostAnswer = upd.FixAnswer{Explanation: "1.2.4 needs CACHE_DIR.", Confidence: "medium",
	Edits: []upd.FixEdit{{File: hostCompose, Find: "      MODE: prod", Replace: "      MODE: prod\n      CACHE_DIR: /data/cache"}},
	Env:   []upd.FixEnv{{File: "/opt/appdata/app/app.env", Key: "NEW_FLAG", Value: "1"}}}

func setupHost(t *testing.T, targets ...Target) (*Manager, *hostWorld) {
	w := newWorld()
	for _, tg := range targets {
		w.add(tg)
	}
	h := newHostWorld(w)
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	m.GitOps = nil // third-party apps: not in a repo
	m.Host = func() upd.HostCompose { return h }
	return m, h
}

func runsOf(t *testing.T, m *Manager, n int) []Run {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		rs, _ := m.Runs(context.Background(), "", 50)
		done := len(rs) >= n
		for _, r := range rs {
			done = done && finished(r.State)
		}
		if done && m.Idle() || time.Now().After(deadline) {
			for i, j := 0, len(rs)-1; i < j; i, j = i+1, j-1 {
				rs[i], rs[j] = rs[j], rs[i]
			}
			return rs
		}
		time.Sleep(3 * time.Millisecond)
	}
}

func envTarget(image string) Target {
	t := composeTarget("app", image)
	t.Labels["com.docker.compose.project.environment_file"] = "/opt/appdata/app/prod.env"
	return t
}

// An app started with --env-file goes on with it: when it updates, when that
// fails and it goes back, and when a person goes back to the version before.
func TestComposeKeepsTheEnvFile(t *testing.T) {
	ctx := context.Background()
	for name, failTag := range map[string]string{"goes well": "", "goes back": "1.2.4"} {
		t.Run(name, func(t *testing.T) {
			m, h := setupHost(t, envTarget("acme/app:1.2.3"))
			m.DefaultAuto = "none"
			h.failTag = failTag
			run := apply(t, m, "1.2.4")
			if failTag == "" {
				back, err := m.Revert(ctx, run.ID, Actor{Name: "alex", Kind: "user"}, true)
				if err != nil {
					t.Fatal(err)
				}
				waitRun(t, m, back.ID)
				waitIdle(t, m)
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			if want := "[/opt/appdata/app/prod.env /opt/appdata/app/prod.env]"; fmt.Sprint(h.upEnvs) != want {
				t.Errorf("--env-file of each up: %v (%v)", h.upEnvs, h.ups)
			}
		})
	}
}

// What the agent can't pass on stops the update before anything is written,
// and says why.
func TestComposeEnvFileOutOfReach(t *testing.T) {
	m, h := setupHost(t, envTarget("acme/app:1.2.3"))
	m.DefaultAuto = "none"
	ctx := context.Background()
	m.Check(ctx) // the agent is changed for an older one after the check
	h.mu.Lock()
	h.envErr = &gitops.NeedsPersonError{Reason: "the agent is too old"}
	h.mu.Unlock()
	run, err := m.Apply(ctx, "1:app", "1.2.4", Actor{Name: "alex", Kind: "user"}, true)
	if err != nil {
		t.Fatal(err)
	}
	waitRun(t, m, run.ID)
	waitIdle(t, m)
	run, _ = m.Run(ctx, run.ID)
	if run.State != RFailed || run.Diagnosis == nil || !strings.Contains(*run.Diagnosis, "too old") {
		t.Errorf("%s %v", run.State, run.Diagnosis)
	}
	m.Check(ctx)
	if it, _, _ := m.Item(ctx, "1:app"); it.State != StError || it.Error == nil || !strings.Contains(*it.Error, "too old") {
		t.Errorf("after a check: %s %v", it.State, it.Error)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.ups) != 0 || len(h.snapLog) != 0 || h.files[hostCompose] != testCompose {
		t.Errorf("touched: %v %v", h.ups, h.snapLog)
	}
}

// Another image under the same tag, on a machine that is not Farranest's: there
// is no in place there, and the reason is the compose file.
func TestDigestSaysWhyTheComposeIsNoUse(t *testing.T) {
	app := envTarget("acme/app:latest")
	app.ID, app.MachineID, app.Local = "2:app", 2, false
	app.Digests = []string{"docker.io/acme/app@sha256:old"}
	m, h := setupHost(t, app)
	m.DefaultAuto = "none"
	h.files[hostCompose] = strings.Replace(testCompose, "1.2.3", "latest", 1)
	h.created["acme/app:latest"] = time.Now().Add(-30 * 24 * time.Hour)
	h.digests["acme/app:latest"] = "sha256:fresh"
	h.envErr = &gitops.NeedsPersonError{Reason: "the agent is too old"}
	ctx := context.Background()
	m.Check(ctx)
	if _, err := m.Apply(ctx, "2:app", "latest", Actor{Name: "alex", Kind: "user"}, true); err == nil || !strings.Contains(err.Error(), "too old") {
		t.Errorf("%v", err)
	}
}

// With --env-file, Compose doesn't read the .env: the AI is not shown it.
func TestFixReadsTheEnvFileGiven(t *testing.T) {
	const c = "services:\n  app:\n    env_file: app.env\n"
	if got := envFiles("/a/compose.yml", []byte(c), "app", "/a/prod.env"); fmt.Sprint(got) != "[/a/app.env /a/prod.env]" {
		t.Error(got)
	}
	if got := envFiles("/a/compose.yml", []byte(c), "app"); fmt.Sprint(got) != "[/a/app.env /a/.env]" {
		t.Error(got)
	}
}

func TestComposeUpdateChangesTheHostFile(t *testing.T) {
	m, h := setupHost(t, composeTarget("app", "acme/app:1.2.3"))
	ctx := context.Background()
	m.Check(ctx)
	runs := runsOf(t, m, 1)
	if len(runs) != 1 || runs[0].Mode != "compose" || runs[0].State != RSucceeded {
		t.Fatalf("%+v", runs)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !strings.Contains(h.files[hostCompose], "image: acme/app:1.2.4\n") || strings.Contains(h.files[hostCompose], "1.2.3") {
		t.Fatalf("compose: %s", h.files[hostCompose])
	}
	if fmt.Sprint(h.ups) != "[app 1.2.4 ]" || h.forgets != 1 || len(h.saved) != 0 {
		t.Fatalf("ups %v forgets %d saved %v", h.ups, h.forgets, h.saved)
	}
}

// A version change that fails without a copy of the data stays on the new
// version (it may have migrated them). The AI's fix goes forward from there, but only when a person
// applies it: it never runs alone.
func TestComposeFailureKeepsNewThenAIFixWaitsForAPerson(t *testing.T) {
	m, h := setupHost(t, composeTarget("app", "acme/app:1.2.3"))
	h.snapErr = errors.New("not enough room")
	h.needsCache = true
	m.Fixer = &fakeFixer{ans: hostAnswer}
	ctx := context.Background()
	m.Check(ctx)
	runs := runsOf(t, m, 1)
	upd1 := runs[0]
	if upd1.State != RFailed || !upd1.KeptNew || upd1.Mode != "compose" || upd1.Diagnosis == nil || !strings.Contains(*upd1.Diagnosis, "snapshot") {
		t.Fatalf("update: %+v", upd1)
	}
	f := waitFix(t, m, upd1.ID)
	time.Sleep(50 * time.Millisecond)
	if f.State != FixProposed {
		t.Fatalf("fix: %+v", f)
	}
	if rs, _ := m.Runs(ctx, "", 50); len(rs) != 1 {
		t.Fatalf("the AI's fix must not run alone: %d runs", len(rs))
	}
	found := false
	for _, n := range h.notices(2) {
		found = found || n.Kind == "update.fix"
	}
	if !found {
		t.Error("the person must be told")
	}

	if _, err := m.OpenFixPR(ctx, f.ID, Actor{Name: "sam", Kind: "user"}, true); err != nil {
		t.Fatal(err)
	}
	runs = runsOf(t, m, 2)
	fix := runs[1]
	if fix.FixID == 0 || fix.Mode != "compose" || fix.State != RSucceeded || fix.Actor != "sam" {
		t.Fatalf("fix run: %+v", fix)
	}
	if f, _ := m.GetFix(ctx, fix.FixID); f.State != FixApplied {
		t.Fatalf("fix state: %s", f.State)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.files[hostCompose]
	if !strings.Contains(c, "acme/app:1.2.4") || !strings.Contains(c, "CACHE_DIR: /data/cache") || !strings.Contains(c, "DB_PASSWORD: hunter2") {
		t.Fatalf("compose after the fix: %s", c)
	}
	if !strings.Contains(h.files["/opt/appdata/app/app.env"], "NEW_FLAG=1") {
		t.Fatalf("env after the fix: %s", h.files["/opt/appdata/app/app.env"])
	}
	// The update, then the fix on 1.2.4: never back to 1.2.3.
	if fmt.Sprint(h.ups) != "[app 1.2.4  app 1.2.4 ]" || h.restores != 0 {
		t.Fatalf("ups %v restores %d", h.ups, h.restores)
	}
}

// A new variable can run code in the container (DOCKER_MODS in linuxserver
// images, LD_PRELOAD, NODE_OPTIONS): a fix that only adds variables waits for a
// person like any other.
func TestComposeAIFixOnlyVariablesWaitsForAPerson(t *testing.T) {
	m, h := setupHost(t, composeTarget("app", "acme/app:1.2.3"))
	h.needsCache = true
	m.Fixer = &fakeFixer{ans: upd.FixAnswer{Explanation: "x", Confidence: "high",
		Env: []upd.FixEnv{{File: "/opt/appdata/app/app.env", Key: "DOCKER_MODS", Value: "ghcr.io/example/mod"}}}}
	m.Check(context.Background())
	runsOf(t, m, 1)
	f := waitFix(t, m, 1)
	time.Sleep(50 * time.Millisecond)
	if f.State != FixProposed {
		t.Fatalf("fix: %+v", f)
	}
	if rs, _ := m.Runs(context.Background(), "", 50); len(rs) != 1 {
		t.Fatalf("a variables-only fix must not run alone: %d runs", len(rs))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.files["/opt/appdata/app/app.env"] != testEnv {
		t.Fatalf("env: %q", h.files["/opt/appdata/app/app.env"])
	}
}

// An API key (an AI agent that read hostile logs, or a stolen key) can't
// write a host compose: there is no PR for a person to read first.
func TestHostFixByKeyNeedsApproval(t *testing.T) {
	m, h := setupHost(t, composeTarget("app", "acme/app:1.2.3"))
	h.needsCache = true
	risky := hostAnswer
	risky.Edits = []upd.FixEdit{{File: hostCompose, Find: "    env_file:", Replace: "    privileged: true\n    env_file:"}}
	m.Fixer = &fakeFixer{ans: risky}
	ctx := context.Background()
	m.Check(ctx)
	runsOf(t, m, 1)
	f := waitFix(t, m, 1)
	h.mu.Lock()
	before, saved := h.files[hostCompose], len(h.saved)
	h.mu.Unlock()
	var ae *ApplyError
	if _, err := m.OpenFixPR(ctx, f.ID, Actor{Name: "key:hermes", Kind: "apikey"}, false); !errors.As(err, &ae) || ae.Code != "approval_required" {
		t.Fatalf("a key applying a host fix: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if rs, _ := m.Runs(ctx, "", 50); len(rs) != 1 {
		t.Fatalf("no run may start: %d runs", len(rs))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.files[hostCompose] != before || len(h.saved) != saved {
		t.Fatalf("the compose was written: %s", h.files[hostCompose])
	}
	if got, _ := m.GetFix(ctx, f.ID); got.State != FixProposed {
		t.Fatalf("fix state: %s", got.State)
	}
}

func TestComposeFixThatFailsIsRevertedOnce(t *testing.T) {
	m, h := setupHost(t, composeTarget("app", "acme/app:1.2.3"))
	h.snapErr = errors.New("not enough room")
	h.needsCache = true
	bad := hostAnswer
	bad.Edits = []upd.FixEdit{{File: hostCompose, Find: "      MODE: prod", Replace: "      MODE: debug"}}
	m.Fixer = &fakeFixer{ans: bad}
	ctx := context.Background()
	m.Check(ctx)
	runsOf(t, m, 1)
	f := waitFix(t, m, 1)
	if _, err := m.OpenFixPR(ctx, f.ID, Actor{Name: "sam", Kind: "user"}, true); err != nil {
		t.Fatal(err)
	}
	runs := runsOf(t, m, 2)
	time.Sleep(50 * time.Millisecond) // no third run may start
	if rs, _ := m.Runs(ctx, "", 50); len(rs) != 2 {
		t.Fatalf("only one fix is tried: %d runs", len(rs))
	}
	if runs[1].FixID == 0 || runs[1].State != RReverted {
		t.Fatalf("fix run: %+v", runs[1])
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	// The fix is undone; the app stays on 1.2.4.
	if h.files[hostCompose] != strings.Replace(testCompose, "1.2.3", "1.2.4", 1) || h.files["/opt/appdata/app/app.env"] != testEnv {
		t.Fatalf("files not restored:\n%s\n%s", h.files[hostCompose], h.files["/opt/appdata/app/app.env"])
	}
}

// The fix of an update that went back changes the version again. Without a copy
// of its own, the old version must not start on the data the new one migrated.
func TestComposeFixThatFailsWithoutACopyStays(t *testing.T) {
	m, h := setupHost(t, composeTarget("app", "acme/app:1.2.3"))
	h.needsCache = true
	bad := hostAnswer
	bad.Edits = []upd.FixEdit{{File: hostCompose, Find: "      MODE: prod", Replace: "      MODE: debug"}}
	m.Fixer = &fakeFixer{ans: bad}
	ctx := context.Background()
	m.Check(ctx)
	if r := runsOf(t, m, 1)[0]; r.State != RReverted || h.data != "1.2.3" {
		t.Fatalf("the update must go back with its data (%s): %+v", h.data, r)
	}
	f := waitFix(t, m, 1)
	h.mu.Lock()
	h.snapErr = errors.New("not enough room")
	h.ups = nil
	h.mu.Unlock()
	if _, err := m.OpenFixPR(ctx, f.ID, Actor{Name: "sam", Kind: "user"}, true); err != nil {
		t.Fatal(err)
	}
	r := runsOf(t, m, 2)[1]
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.FixID == 0 || r.From.Tag != "1.2.3" || r.To.Tag != "1.2.4" || r.Snapshot != nil {
		t.Fatalf("not the case under test: %+v", r)
	}
	if r.State != RFailed || !r.KeptNew || !strings.Contains(h.files[hostCompose], "acme/app:1.2.4") || fmt.Sprint(h.ups) != "[app 1.2.4 ]" {
		t.Fatalf("%s, kept %v, data of %s, ups %v\n%s", r.State, r.KeptNew, h.data, h.ups, h.files[hostCompose])
	}
}

func TestComposeSameTagPullsAndRevertRetags(t *testing.T) {
	web := composeTarget("web", "acme/web:latest")
	web.Digests = []string{"docker.io/acme/web@sha256:old"}
	m, h := setupHost(t, web)
	ctx := context.Background()
	m.Check(ctx)
	runs := runsOf(t, m, 1)
	if runs[0].Mode != "compose" || runs[0].State != RSucceeded {
		t.Fatalf("%+v", runs[0])
	}
	if _, err := m.Revert(ctx, runs[0].ID, Actor{Name: "sam", Kind: "user"}, true); err != nil {
		t.Fatal(err)
	}
	runs = runsOf(t, m, 2)
	if runs[1].State != RSucceeded {
		t.Fatalf("revert: %+v", runs[1])
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.files["/opt/appdata/web/compose.yaml"] != "services:\n  web:\n    image: acme/web:latest\n" {
		t.Fatal("a same-tag update must not touch the compose")
	}
	if fmt.Sprint(h.ups) != "[web latest  web latest acme/web@sha256:old]" {
		t.Fatalf("ups %v", h.ups)
	}
}

func TestNetworkProviderNeverUpdatesAlone(t *testing.T) {
	gl := composeTarget("app", "acme/app:1.2.3")
	gl.NetworkFor = []string{"qbittorrent"}
	m, _ := setupHost(t, gl)
	ctx := context.Background()
	m.Check(ctx)
	it, _, _ := m.Item(ctx, "1:app")
	if it.Strategy.Auto != "none" || it.State != StAvailable || it.Source != "compose" || !strings.Contains(it.Strategy.Reason, "qbittorrent") {
		t.Fatalf("%+v", it)
	}
}

func TestComposeFixBeyondVariablesWaitsForAPerson(t *testing.T) {
	m, h := setupHost(t, composeTarget("app", "acme/app:1.2.3"))
	h.needsCache = true
	risky := hostAnswer
	risky.Edits = []upd.FixEdit{{File: hostCompose, Find: "    env_file:", Replace: "    privileged: true\n    env_file:"}}
	m.Fixer = &fakeFixer{ans: risky}
	m.Check(context.Background())
	runsOf(t, m, 1)
	f := waitFix(t, m, 1)
	time.Sleep(50 * time.Millisecond)
	if f.State != FixProposed {
		t.Fatalf("fix: %+v", f)
	}
	if rs, _ := m.Runs(context.Background(), "", 50); len(rs) != 1 {
		t.Fatalf("a risky fix must not run alone: %d runs", len(rs))
	}
	found := false
	for _, n := range h.notices(2) {
		found = found || n.Kind == "update.fix"
	}
	if !found {
		t.Error("the person must be told")
	}
}

// Farranest restarted after writing the compose and before the new version ran
// (a long pull): the compose goes back, or the next docker compose up would
// bring 1.2.4 unverified while the run said «sigue en 1.2.4».
func TestComposeResumeBeforeTheNewVersionRanGoesBack(t *testing.T) {
	m, h := setupHost(t, composeTarget("app", "acme/app:1.2.3"))
	m.DefaultAuto = "none"
	ctx := context.Background()
	m.Check(ctx)
	hl, err := h.Locate(ctx, 1, "app", "/opt/appdata/app", []string{hostCompose}, "app", "acme/app:1.2.3")
	if err != nil {
		t.Fatal(err)
	}
	f, _ := h.ReadFile(ctx, 1, hostCompose)
	edited := strings.Replace(testCompose, "acme/app:1.2.3", "acme/app:1.2.4", 1)
	e, err := h.WriteFiles(ctx, 1, "run-1", []upd.RepoFile{{Path: hostCompose, Content: []byte(edited), SHA: f.SHA}})
	if err != nil {
		t.Fatal(err)
	}
	run := &Run{ContainerID: "1:app", Name: "app", From: Version{Tag: "1.2.3"}, To: Version{Tag: "1.2.4"}, Mode: "compose", Actor: "system",
		ActorKind: "system", State: RApplying, StartedAt: time.Now(), HostLoc: hl, HostEdit: &e,
		Steps: []Step{{Name: "compose", Status: "ok"}, {Name: "deploy", Status: "running"}, {Name: "verify", Status: "pending"}, {Name: "notify", Status: "pending"}}}
	if err := m.saveRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	m.enqueue(run.ID)
	got := waitRun(t, m, run.ID)
	if got.State != RReverted || got.KeptNew {
		t.Fatalf("%+v", got)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.files[hostCompose] != testCompose || h.restores != 1 {
		t.Fatalf("compose: %s", h.files[hostCompose])
	}
}

// The hub died after the copy and the compose write but before Up: the old
// version kept running and writing its data, which the copy must not undo.
func TestComposeResumeBeforeTheNewVersionRanKeepsTheData(t *testing.T) {
	m, h := setupHost(t, composeTarget("app", "acme/app:1.2.3"))
	m.DefaultAuto = "none"
	ctx := context.Background()
	m.Check(ctx)
	hl, err := h.Locate(ctx, 1, "app", "/opt/appdata/app", []string{hostCompose}, "app", "acme/app:1.2.3")
	if err != nil {
		t.Fatal(err)
	}
	snap, err := h.Snapshot(ctx, *hl, "run-1", maxSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	f, _ := h.ReadFile(ctx, 1, hostCompose)
	edited := strings.Replace(testCompose, "acme/app:1.2.3", "acme/app:1.3.0", 1)
	e, err := h.WriteFiles(ctx, 1, "run-1", []upd.RepoFile{{Path: hostCompose, Content: []byte(edited), SHA: f.SHA}})
	if err != nil {
		t.Fatal(err)
	}
	run := &Run{ContainerID: "1:app", Name: "app", From: Version{Tag: "1.2.3"}, To: Version{Tag: "1.3.0"}, Mode: "compose", Actor: "system",
		ActorKind: "system", ChangeKind: "minor", State: RApplying, StartedAt: time.Now(), HostLoc: hl, HostEdit: &e, Snapshot: &snap,
		Steps: []Step{{Name: "backup", Status: "ok"}, {Name: "compose", Status: "ok"}, {Name: "deploy", Status: "running"}, {Name: "verify", Status: "pending"}, {Name: "notify", Status: "pending"}}}
	if err := m.saveRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	m.enqueue(run.ID)
	got := waitRun(t, m, run.ID)
	if got.State != RReverted || got.Snapshot != nil {
		t.Fatalf("%+v", got)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if slices.ContainsFunc(h.snapLog, func(l string) bool { return strings.HasPrefix(l, "restore") }) || h.files[hostCompose] != testCompose {
		t.Fatalf("log %v compose %s", h.snapLog, h.files[hostCompose])
	}
}

// docker compose pull takes what the tag points to when it runs: if the tag
// moved since the check, that image was never assessed nor is old enough,
// so nothing changes.
func TestComposeDigestMovedSinceTheCheck(t *testing.T) {
	web := composeTarget("web", "acme/web:latest")
	web.Digests = []string{"docker.io/acme/web@sha256:old"}
	m, h := setupHost(t, web)
	m.DefaultAuto = "none" // only tells: the person applies below
	ctx := context.Background()
	m.Check(ctx)
	h.mu.Lock()
	assessed := h.digests["acme/web:latest"]
	h.digests["acme/web:latest"] = "sha256:pushed-at-0430"
	h.mu.Unlock()
	if _, err := m.Apply(ctx, "1:web", "", Actor{Name: "sam", Kind: "user"}, true); err != nil {
		t.Fatal(err)
	}
	runs := runsOf(t, m, 1)
	if !runs[0].Superseded || runs[0].Diagnosis == nil || !strings.Contains(*runs[0].Diagnosis, "another image") {
		t.Fatalf("%+v", runs[0])
	}
	for !m.Idle() {
		time.Sleep(3 * time.Millisecond)
	}
	h.mu.Lock()
	if len(h.ups) != 0 || len(h.notified) != 0 {
		t.Fatalf("ups %v, alerts %v", h.ups, h.notified)
	}
	// Quiet and not a failure of that image: if the tag points to it again,
	// it is offered again instead of «failed».
	h.digests["acme/web:latest"] = assessed
	h.mu.Unlock()
	m.Check(ctx)
	if it, _, _ := m.Item(ctx, "1:web"); it.State == StFailed || it.Available == nil || it.Available.Digest != assessed {
		t.Fatalf("%+v", it)
	}
}

// A compose Farranest can't change (the tag comes from a ${VARIABLE}) never falls
// back to an update "in place": the file would keep the old version and
// the next docker compose up would go back to it.
func TestUneditableComposeNeverGoesInPlace(t *testing.T) {
	m, h := setupHost(t, composeTarget("app", "acme/app:1.2.3"))
	h.files[hostCompose] = strings.Replace(testCompose, "acme/app:1.2.3", "acme/app:${APP_TAG}", 1)
	ctx := context.Background()
	m.Check(ctx)
	time.Sleep(20 * time.Millisecond)
	it, _, _ := m.Item(ctx, "1:app")
	if it.State != StError || it.Error == nil || !strings.Contains(*it.Error, "by hand") || it.Available == nil {
		t.Fatalf("%+v", it)
	}
	_, err := m.Apply(ctx, "1:app", "1.2.4", Actor{Name: "sam", Kind: "user"}, true)
	var ae *ApplyError
	if !errors.As(err, &ae) || ae.Code != "manual" {
		t.Fatalf("apply: %v", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if rs, _ := m.Runs(ctx, "", 50); len(rs) != 0 || len(h.inplace) != 0 {
		t.Fatalf("runs %d, in place %v", len(rs), h.inplace)
	}
}

// The agent not answering for a while is nobody's job: the update is not
// marked as an error nor goes "in place"; it just waits for the next
// pass, which finds the compose again.
func TestAgentOfflineSkipsThePass(t *testing.T) {
	m, h := setupHost(t, composeTarget("app", "acme/app:1.2.3"))
	h.offline = true
	ctx := context.Background()
	m.Check(ctx)
	time.Sleep(20 * time.Millisecond)
	it, _, _ := m.Item(ctx, "1:app")
	if it.State == StError || it.Available == nil {
		t.Fatalf("offline: %+v", it)
	}
	_, err := m.Apply(ctx, "1:app", "", Actor{Name: "sam", Kind: "user"}, true)
	var ae *ApplyError
	if !errors.As(err, &ae) || ae.Code != "unsure" {
		t.Fatalf("apply while offline: %v", err)
	}
	h.mu.Lock()
	if rs, _ := m.Runs(ctx, "", 50); len(rs) != 0 || len(h.inplace) != 0 {
		t.Fatalf("runs %d, in place %v", len(rs), h.inplace)
	}
	h.offline = false
	h.mu.Unlock()
	m.Check(ctx)
	if rs := runsOf(t, m, 1); len(rs) != 1 || rs[0].Mode != "compose" || rs[0].State != RSucceeded {
		t.Fatalf("back online: %+v", rs)
	}
}

// waitFix waits for the AI's proposal for a run (it is asked in the
// background once the run ends; under -race that can take seconds).
func waitFix(t *testing.T, m *Manager, runID int64) Fix {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if f, err := m.FixForRun(context.Background(), runID); err == nil {
			return f
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no fix proposed for run %d", runID)
	return Fix{}
}

// A new variable in the .env of the project folder changes what docker
// compose puts in ${UPLOAD_LOCATION} of a volume, without changing the
// compose: a person decides.
func TestComposeFixInProjectEnvWaitsForAPerson(t *testing.T) {
	m, h := setupHost(t, composeTarget("app", "acme/app:1.2.3"))
	h.needsCache = true
	h.files["/opt/appdata/app/.env"] = "TZ=Europe/Berlin\n"
	m.Fixer = &fakeFixer{ans: upd.FixAnswer{Explanation: "x", Confidence: "high",
		Env: []upd.FixEnv{{File: "/opt/appdata/app/.env", Key: "UPLOAD_LOCATION", Value: "/"}}}}
	m.Check(context.Background())
	runsOf(t, m, 1)
	f := waitFix(t, m, 1)
	time.Sleep(50 * time.Millisecond)
	if f.State != FixProposed {
		t.Fatalf("fix: %+v", f)
	}
	if rs, _ := m.Runs(context.Background(), "", 50); len(rs) != 1 {
		t.Fatalf("a fix of the project .env must not run alone: %d runs", len(rs))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.files["/opt/appdata/app/.env"] != "TZ=Europe/Berlin\n" {
		t.Fatalf(".env: %q", h.files["/opt/appdata/app/.env"])
	}
}

// FARRANEST_UPDATES_AUTO=none: a container without update labels only tells, as
// under WUD; one whose WUD labels list a trigger still updates alone.
func TestDefaultAutoNone(t *testing.T) {
	plain := composeTarget("app", "acme/app:1.2.3")
	m, _ := setupHost(t, plain)
	m.DefaultAuto = "none"
	ctx := context.Background()
	m.Check(ctx)
	it, _, _ := m.Item(ctx, "1:app")
	if it.Strategy.Auto != "none" || it.State != StAvailable {
		t.Fatalf("no labels: %+v", it)
	}
	labelled := composeTarget("app", "acme/app:1.2.3")
	labelled.Labels["wud.tag.include"] = `^1\.2\.\d+$`
	labelled.Labels["wud.trigger.include"] = "dockercompose.auto"
	m2, _ := setupHost(t, labelled)
	m2.DefaultAuto = "none"
	m2.Check(ctx)
	if rs := runsOf(t, m2, 1); len(rs) != 1 || rs[0].State != RSucceeded {
		t.Fatalf("labelled: %+v", rs)
	}
}

// Only new errors in the logs and the app is up: a person looks; the AI
// doesn't change a working app.
func TestComposeLogErrorsOnlyNoAutoFix(t *testing.T) {
	m, h := setupHost(t, composeTarget("app", "acme/app:1.2.3"))
	h.snapErr = errors.New("not enough room")
	for i := 0; i < 400; i++ {
		h.breakLogs = append(h.breakLogs, LogLine{Line: "ERROR slow migration"})
	}
	fx := &fakeFixer{ans: hostAnswer}
	m.Fixer = fx
	m.Check(context.Background())
	runs := runsOf(t, m, 1)
	time.Sleep(50 * time.Millisecond)
	if runs[0].State != RFailed || !runs[0].KeptNew {
		t.Fatalf("%+v", runs[0])
	}
	if rs, _ := m.Runs(context.Background(), "", 50); len(rs) != 1 || fx.got.Image != "" {
		t.Fatalf("no fix for a working app: %d runs, asked %q", len(rs), fx.got.Image)
	}
}

// docker compose couldn't bring the new version up: it never ran, so the
// compose goes back.
func TestComposeUpFailureGoesBack(t *testing.T) {
	m, h := setupHost(t, composeTarget("app", "acme/app:1.2.3"))
	h.upFails = true
	m.Check(context.Background())
	runs := runsOf(t, m, 1)
	if runs[0].State != RReverted || runs[0].KeptNew {
		t.Fatalf("%+v", runs[0])
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.files[hostCompose] != testCompose || h.restores != 1 {
		t.Fatalf("compose: %s", h.files[hostCompose])
	}
}

// The agent wrote the new tag but its answer was lost: the compose is put
// back, or the next docker compose up would bring an unverified version.
func TestComposeWriteLostReplyIsRestored(t *testing.T) {
	m, h := setupHost(t, composeTarget("app", "acme/app:1.2.3"))
	h.replyLost = true
	m.Check(context.Background())
	runs := runsOf(t, m, 1)
	if runs[0].State != RFailed || runs[0].HostEdit != nil {
		t.Fatalf("%+v", runs[0])
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.files[hostCompose] != testCompose || h.restores != 1 {
		t.Fatalf("restores %d compose: %s", h.restores, h.files[hostCompose])
	}
}

// A skipped version shows as skipped, with its tag, and never applies alone
// ("up to date" hid a newer Home Assistant). An empty skip offers
// it again.
func TestSkippedVersionStaysVisible(t *testing.T) {
	m, _ := setupHost(t, composeTarget("app", "acme/app:1.2.3"))
	m.DefaultAuto = "none" // only tells: nothing runs during the test
	ctx := context.Background()
	m.Check(ctx)
	if _, err := m.Skip(ctx, "1:app", "1.2.4", "alex"); err != nil {
		t.Fatal(err)
	}
	it, _, _ := m.Item(ctx, "1:app")
	if it.State != StSkipped || it.Available == nil || it.Available.Tag != "1.2.4" || it.SkippedTag != "1.2.4" {
		t.Fatalf("skipped: %+v", it)
	}
	if _, err := m.Skip(ctx, "1:app", "", "alex"); err != nil {
		t.Fatal(err)
	}
	if it, _, _ = m.Item(ctx, "1:app"); it.State != StAvailable || it.Available.Tag != "1.2.4" {
		t.Fatalf("unskipped: %+v", it)
	}
}

// ghcr's «retry-after» on docker compose pull blocked jellyfin's
// new version for good. A transient pull failure is tried again (and the AI
// fix isn't asked); a real failure stays failed.
func TestTransientPullFailureIsTriedAgain(t *testing.T) {
	m, h := setupHost(t, composeTarget("app", "acme/app:1.2.3"))
	h.upFails = true
	h.upErr = "Error response from daemon: error from registry: retry-after: 594.973µs, allowed: 44000/minute"
	fx := &fakeFixer{ans: hostAnswer}
	m.Fixer = fx
	ctx := context.Background()
	m.Check(ctx)
	runs := runsOf(t, m, 1)
	if len(runs) != 1 || runs[0].State != RReverted || !runs[0].Transient {
		t.Fatalf("%+v", runs)
	}
	if n := fx.calls.Load(); n != 0 {
		t.Errorf("the AI fix was asked %d times", n)
	}
	it, _, _ := m.Item(ctx, "1:app")
	if it.State == StFailed {
		t.Fatalf("a transient failure blocks the version: %s", it.State)
	}
	h.mu.Lock()
	h.upFails = false
	h.mu.Unlock()
	m.Check(ctx)
	runs = runsOf(t, m, 2)
	if len(runs) != 2 || runs[1].State != RSucceeded {
		t.Fatalf("not retried: %+v", runs)
	}
}

func TestRealPullFailureStaysFailed(t *testing.T) {
	m, h := setupHost(t, composeTarget("app", "acme/app:1.2.3"))
	h.upFails = true // «pull access denied»
	ctx := context.Background()
	m.Check(ctx)
	runsOf(t, m, 1)
	it, _, _ := m.Item(ctx, "1:app")
	if it.State != StFailed {
		t.Fatalf("state %s", it.State)
	}
}

func TestTransientPullRetriesAreCapped(t *testing.T) {
	m, h := setupHost(t, composeTarget("app", "acme/app:1.2.3"))
	h.upFails = true
	h.upErr = "net/http: TLS handshake timeout"
	ctx := context.Background()
	for i := 1; i <= maxTransientTries; i++ {
		it, _, _ := m.Item(ctx, "1:app")
		if i > 1 && it.State == StFailed {
			t.Fatalf("blocked after %d tries", i-1)
		}
		m.Check(ctx)
		runsOf(t, m, i)
	}
	it, _, _ := m.Item(ctx, "1:app")
	if it.State != StFailed {
		t.Fatalf("after %d tries: %s", maxTransientTries, it.State)
	}
}

// S44: after a restart in «verifying», the error baseline is the one saved
// before applying; measured again it would count the new version's own errors
// and let it raise its own threshold.
func TestResumeVerifyingKeepsTheSavedErrorBaseline(t *testing.T) {
	m, h := setupHost(t, composeTarget("app", "acme/app:1.2.4"))
	m.DefaultAuto = "none"
	ctx := context.Background()
	m.Check(ctx)
	h.mu.Lock()
	for i := 0; i < 400; i++ {
		h.logs["1:app"] = append(h.logs["1:app"], LogLine{Line: "ERROR broken by 1.2.4"})
	}
	h.mu.Unlock()
	now := time.Now()
	run := &Run{ContainerID: "1:app", Name: "app", From: Version{Tag: "1.2.3"}, To: Version{Tag: "1.2.4"}, Mode: "compose", Actor: "system",
		ActorKind: "system", State: RVerifying, StartedAt: now, ErrorBaseline: 0,
		Steps: []Step{{Name: "compose", Status: "ok", At: &now}, {Name: "deploy", Status: "ok", At: &now}, {Name: "verify", Status: "running"}, {Name: "notify", Status: "pending"}}}
	if err := m.saveRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	m.enqueue(run.ID)
	got := waitRun(t, m, run.ID)
	if got.State != RFailed && got.State != RReverted || got.Diagnosis == nil || !strings.Contains(*got.Diagnosis, "New errors in the logs") {
		t.Fatalf("the new version's errors raised its own threshold: %+v", got)
	}
}
