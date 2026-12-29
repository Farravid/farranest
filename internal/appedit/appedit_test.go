package appedit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/maskedit"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/upd"
)

// machine is an app on a machine with an agent.
type machine struct {
	mu       sync.Mutex
	file     string
	kept     map[string]string
	running  string // the file the app started with
	starts   int
	up       func() // called as the app starts
	free     bool
	stuck    bool // the file can't be put back
	offline  bool
	cut      bool            // the answer to the write is lost
	breaks   map[string]bool // files the app does not run with
	restored int
	ended    []string
	state    string // of what the app is made of besides this file
	notBack  bool   // the write fails and so does putting the file back
}

// turns has web and db in one compose project.
type turns struct {
	mu   sync.Mutex
	held map[string]bool
}

func (s *turns) Turn(context.Context, string) (string, error) { return "1:home", nil }

func (s *turns) Hold(k string) (func(), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held[k] {
		return nil, false
	}
	s.held[k] = true
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.held, k)
	}, true
}

func (m *machine) Container(id string) (fleet.ContainerView, error) {
	return fleet.ContainerView{ID: "1:web", Name: "web", MachineID: 1, Self: id == "1:farranest"}, nil
}

func (m *machine) LookContainer(context.Context, string) (agentproto.LookContainer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.offline {
		return agentproto.LookContainer{}, fleet.ErrNotConnected
	}
	d := agentproto.LookContainer{ID: "x", Name: "web", State: "running", RestartCount: m.starts}
	if m.breaks[m.running] {
		d.State, d.ExitCode = "exited", 78
	}
	return d, nil
}

func (m *machine) LookFile(_ context.Context, _, path string) (agentproto.LookFile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return agentproto.LookFile{Path: path, Kind: "compose", Content: m.file, Version: m.file}, nil
}

func (m *machine) EditPreview(_ context.Context, _ string, q agentproto.EditArgs) (agentproto.EditPreview, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := agentproto.EditPreview{Path: q.Path, Kind: "compose", Service: "web", Version: m.file, Free: m.free, Keys: []string{"services.web.ports"}, State: m.file + q.New + m.state,
		Diff: maskedit.Diff(m.file, strings.Replace(m.file, q.Old, q.New, 1))}
	if !m.free {
		p.Why = []string{"it changes more than limits, restarts and health check times"}
	}
	if q.Version != m.file {
		return p, &fleet.LookError{Msg: "the file has changed since it was read: read it again"}
	}
	return p, nil
}

func (m *machine) EditApply(ctx context.Context, id string, q agentproto.EditArgs) (agentproto.EditPreview, error) {
	p, err := m.EditPreview(ctx, id, q)
	if err != nil {
		return p, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if q.State != p.State {
		return p, &fleet.LookError{Msg: "not what was approved"}
	}
	if !m.free && !q.Approved {
		return p, &fleet.LookError{Msg: "needs_person: ports"}
	}
	m.kept[q.ID], m.file = m.file, strings.Replace(m.file, q.Old, q.New, 1)
	if m.cut {
		return p, fleet.ErrNotConnected
	}
	if m.notBack {
		return p, &fleet.LookError{Msg: agentproto.NotBack + ": no space left on device"}
	}
	return p, nil
}

func (m *machine) EditUp(context.Context, int64, string) error {
	if m.up != nil {
		m.up()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.offline {
		return fleet.ErrNotConnected
	}
	m.running, m.starts = m.file, m.starts+1
	return nil
}

func (m *machine) EditRestore(_ context.Context, _ int64, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.offline {
		return fleet.ErrNotConnected
	}
	if m.stuck {
		return &fleet.LookError{Msg: "no space left on device"}
	}
	old, ok := m.kept[id]
	if !ok {
		return &fleet.LookError{Msg: agentproto.NoEdit + " " + id}
	}
	m.file, m.restored = old, m.restored+1
	return nil
}

func (m *machine) EditEnd(_ context.Context, _ int64, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ended = append(m.ended, id)
	return nil
}

func (m *machine) is(t *testing.T, file, running string) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.file != file || m.running != running {
		t.Errorf("file %q, running with %q; want %q and %q", m.file, m.running, file, running)
	}
}

type house struct {
	*Manager
	app      *machine
	failing  bool // its monitor
	notified []notify.Notification
	stop     context.CancelFunc
}

func newHouse(t *testing.T) *house {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	h := &house{app: &machine{file: "a", running: "a", kept: map[string]string{}, breaks: map[string]bool{}, free: true}}
	h.Manager = &Manager{DB: st.DB, Fleet: h.app, Turns: &turns{held: map[string]bool{}}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Monitors: func(string) []int64 { return []int64{7} },
		Probe:    func(context.Context, int64) (bool, string) { return !h.failing, "connection refused" },
		Notify:   func(n notify.Notification) { h.notified = append(h.notified, n) },
		Times:    Times{Poll: time.Millisecond, Settle: 5 * time.Millisecond, Start: 40 * time.Millisecond, Health: 40 * time.Millisecond, Monitor: 10 * time.Millisecond, Up: 40 * time.Millisecond}}
	h.start(t)
	return h
}

// start is the hub starting.
func (h *house) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h.stop = cancel
	t.Cleanup(cancel)
	h.Audit = audit.New(h.DB, events.NewHub())
	if err := h.Start(ctx); err != nil {
		t.Fatal(err)
	}
}

func (h *house) change(person bool) (Edit, error) {
	in := Input{Path: "/srv/web/compose.yaml", Old: "a", New: "b", Version: "a"}
	if person {
		in = h.seen(in)
	}
	return h.Apply(context.Background(), "1:web", in, "sam", person)
}

// seen is a change whose preview a person has read.
func (h *house) seen(in Input) Input {
	p, _ := h.Preview(context.Background(), "1:web", in)
	in.State = p.State
	return in
}

func (h *house) row(t *testing.T) *Edit {
	t.Helper()
	l, err := h.query(context.Background(), "1=1")
	if err != nil || len(l) != 1 {
		t.Fatal(l, err)
	}
	return l[0]
}

func (h *house) wait(t *testing.T, status string) *Edit {
	t.Helper()
	for range 2000 {
		if e := h.row(t); e.Status == status {
			return e
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("still %+v, want %s", h.row(t), status)
	return nil
}

func TestApplyAndUndo(t *testing.T) {
	h := newHouse(t)
	e, err := h.change(false)
	if err != nil || e.Status != Done || e.AuditID == 0 {
		t.Fatalf("%+v %v", e, err)
	}
	h.app.is(t, "b", "b")
	if err := h.Audit.Undo(context.Background(), e.AuditID, "sam"); err != nil {
		t.Fatal(err)
	}
	h.app.is(t, "a", "a")
	if e := h.row(t); e.Status != Reverted {
		t.Errorf("%+v", e)
	}
	if err := h.Audit.Undo(context.Background(), e.AuditID, "sam"); err == nil {
		t.Error("undone twice")
	}
}

func TestWhatDoesNotGetWritten(t *testing.T) {
	h := newHouse(t)
	h.app.free = false
	var ask *ApprovalError
	if _, err := h.change(false); !errors.As(err, &ask) || !strings.Contains(err.Error(), "services.web.ports") {
		t.Errorf("without a person: %v", err)
	}
	if _, err := h.Apply(context.Background(), "1:web", Input{Path: "/x", Old: "a", New: "b", Version: "older"}, "sam", true); err == nil || !strings.Contains(err.Error(), "has changed") {
		t.Errorf("over a newer file: %v", err)
	}
	if _, err := h.Apply(context.Background(), "1:farranest", Input{}, "sam", true); err != ErrOwn {
		t.Errorf("its own: %v", err)
	}
	h.Updating = func(context.Context, string) bool { return true }
	if _, err := h.change(true); err != ErrBusy {
		t.Errorf("during an update: %v", err)
	}
	h.Updating, h.ReadOnly = nil, true
	if _, err := h.change(true); err != ErrOnly {
		t.Errorf("read only: %v", err)
	}
	h.app.is(t, "a", "a")
	h.ReadOnly = false
	if e, err := h.change(true); err != nil || e.Status != Done {
		t.Errorf("with a person: %+v %v", e, err)
	}
}

// Between the yes and the change, a file it extends has become another.
func TestWhatWasApprovedIsWhatIsDone(t *testing.T) {
	h := newHouse(t)
	h.app.free = false
	in := h.seen(Input{Path: "/srv/web/compose.yaml", Old: "a", New: "b", Version: "a"})
	h.app.state = "privileged"
	if _, err := h.Apply(context.Background(), "1:web", in, "sam", true); err != ErrMoved {
		t.Errorf("%v", err)
	}
	in.State = ""
	var ask *ApprovalError
	if _, err := h.Apply(context.Background(), "1:web", in, "sam", true); !errors.As(err, &ask) {
		t.Errorf("approved without having seen it: %v", err)
	}
	h.app.is(t, "a", "a")
}

func TestOneChangeAtATimeInAProject(t *testing.T) {
	h := newHouse(t)
	h.Times.Settle, h.Times.Start = 100*time.Millisecond, time.Second
	first := make(chan Edit, 1)
	go func() {
		e, _ := h.change(false)
		first <- e
	}()
	for l := []*Edit(nil); len(l) == 0; time.Sleep(time.Millisecond) {
		l, _ = h.query(context.Background(), "status=?", Checking)
	}
	db := Input{Path: "/srv/web/compose.yaml", Old: "b", New: "c", Version: "b"}
	if _, err := h.Apply(context.Background(), "1:db", db, "kim", false); err != ErrBusy {
		t.Errorf("the same file while the other is checked: %v", err)
	}
	e := <-first
	if err := h.Audit.Undo(context.Background(), e.AuditID, "sam"); e.Status != Done || err != nil {
		t.Errorf("%+v %v", e, err)
	}
	h.app.is(t, "a", "a")
}

// Written, wrong and not put back: a person hears of it, and can try again.
func TestNotPutBackIsNotNothing(t *testing.T) {
	h := newHouse(t)
	h.app.notBack = true
	e, err := h.change(false)
	if err == nil || e.Status != RevertFailed || e.AuditID == 0 || len(h.notified) != 1 {
		t.Fatalf("%+v %v %v", e, err, h.notified)
	}
	h.app.is(t, "b", "a")
	if err := h.Audit.Undo(context.Background(), e.AuditID, "sam"); err != nil {
		t.Fatal(err)
	}
	h.app.is(t, "a", "a")
}

func TestGoesBackWhenItDoesNotWork(t *testing.T) {
	for name, spoil := range map[string]func(*house){
		"the container does not start": func(h *house) { h.app.breaks["b"] = true },
		"its monitor fails":            func(h *house) { h.failing = true },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHouse(t)
			spoil(h)
			e, err := h.change(false)
			if err == nil || e.Status != Reverted || !strings.Contains(e.Message, "back as it was") {
				t.Fatalf("%+v %v", e, err)
			}
			h.app.is(t, "a", "a")
			if err := h.Audit.Undo(context.Background(), e.AuditID, "sam"); err == nil {
				t.Error("something left to undo")
			}
			if len(h.notified) != 0 {
				t.Errorf("%+v", h.notified)
			}
		})
	}
}

// The file back or not, and the app with it or not, are told apart, once.
func TestSaysHowItWentBack(t *testing.T) {
	for name, c := range map[string]struct {
		spoil                func(*house)
		status, message      string
		title, file, running string
	}{
		"back and working": {func(h *house) {}, Reverted, "The file is back as it was and the app runs with it", "", "a", "a"},
		// It runs now, and will not start again with either.
		"back and failing": {func(h *house) { h.app.breaks["a"], h.app.running = true, "" }, Reverted, "The file is back as it was, but the app still fails", "A change of web was undone, but the app still fails", "a", "a"},
		"not back":         {func(h *house) { h.app.stuck = true }, RevertFailed, "It could not be undone", "A change of web could not be undone", "b", "b"},
	} {
		for _, actor := range []string{"sam", System} {
			t.Run(name+", asked by "+actor, func(t *testing.T) {
				h := newHouse(t)
				h.app.breaks["b"] = true
				c.spoil(h)
				e, err := h.Apply(context.Background(), "1:web", Input{Path: "/srv/web/compose.yaml", Old: "a", New: "b", Version: "a"}, actor, false)
				if err == nil || e.Status != c.status || !strings.Contains(e.Message, c.message) {
					t.Fatalf("%+v %v", e, err)
				}
				h.app.is(t, c.file, c.running)
				var titles []string
				for _, n := range h.notified {
					titles = append(titles, n.Title)
				}
				want := c.title
				if actor == System {
					want = "" // the pilot tells it
				}
				if strings.Join(titles, "|") != want {
					t.Errorf("notices %q, want %q", titles, want)
				}
			})
		}
	}
}

// Nobody hears that an app recovered while its change may still go back: its
// monitors are recorded, and its restarts forgotten, once it holds.
func TestNothingRecoversHalfway(t *testing.T) {
	for name, c := range map[string]struct {
		spoil               func(*house)
		forgotten, recorded int
	}{
		"it holds":            {func(*house) {}, 1, 2},
		"it does not stay up": {func(h *house) { h.app.breaks["b"] = true }, 1, 0}, // with the file back
		"another monitor of it fails": {func(h *house) {
			h.Probe = func(_ context.Context, id int64) (bool, string) { return id == 7, "connection refused" }
		}, 2, 0},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHouse(t)
			forgotten, recorded := 0, 0
			h.Monitors = func(string) []int64 { return []int64{7, 8} }
			h.Forget = func(string) {
				forgotten++
				if h.app.breaks[h.app.running] {
					t.Error("its restarts are forgotten while it falls")
				}
			}
			h.Recheck = func(context.Context, int64) { recorded++ }
			c.spoil(h)
			h.change(false)
			if forgotten != c.forgotten || recorded != c.recorded {
				t.Errorf("forgotten %d times, %d monitors recorded", forgotten, recorded)
			}
		})
	}
}

// Undone from the audit log with the app still failing: undone all the same.
func TestUndoneAndStillFailing(t *testing.T) {
	h := newHouse(t)
	e, err := h.change(false)
	if err != nil {
		t.Fatal(err)
	}
	h.app.breaks["a"] = true
	err = h.Audit.Undo(context.Background(), e.AuditID, "sam")
	if !errors.As(err, new(*audit.Undone)) || !strings.Contains(err.Error(), "but the app still fails") {
		t.Fatal(err)
	}
	h.app.is(t, "a", "a")
	if by := h.Audit.WhoUndid(context.Background(), e.AuditID); by != "sam" || h.row(t).Status != Reverted {
		t.Errorf("undone by %q, %+v", by, h.row(t))
	}
}

// An app that was already down has nothing to go back to: the file does.
func TestAppThatWasDown(t *testing.T) {
	h := newHouse(t)
	h.app.breaks["a"], h.app.breaks["b"] = true, true
	if e, err := h.change(false); err == nil || e.Status != Reverted || len(h.notified) != 0 || strings.Contains(e.Message, "runs with it") {
		t.Fatalf("%+v %v %v", e, err, h.notified)
	}
	h.app.is(t, "a", "a")
}

// The machine is told when a change has ended, and not while its copy is needed.
func TestTellsWhenItEnds(t *testing.T) {
	ended := func(h *house) int {
		h.app.mu.Lock()
		defer h.app.mu.Unlock()
		return len(h.app.ended)
	}
	h := newHouse(t)
	if _, err := h.change(false); err != nil {
		t.Fatal(err)
	}
	for i := 0; ended(h) == 0; i++ {
		if i > 200 {
			t.Fatal("not told")
		}
		time.Sleep(10 * time.Millisecond)
	}
	h = newHouse(t)
	h.app.breaks["b"], h.app.stuck = true, true
	if e, _ := h.change(false); e.Status != RevertFailed {
		t.Fatalf("%+v", e)
	}
	time.Sleep(50 * time.Millisecond)
	if ended(h) != 0 {
		t.Error("told that a change ended that could not be put back")
	}
}

// A machine that does not know the change says nothing of how the file is.
func TestUnknownChangeIsNotAsItWas(t *testing.T) {
	h := newHouse(t)
	h.app.cut, h.app.offline = true, true
	if _, err := h.change(false); err == nil {
		t.Fatal("no error")
	}
	h.app.mu.Lock()
	clear(h.app.kept)
	h.app.offline = false
	h.app.mu.Unlock()
	if e := h.wait(t, Failed); strings.Contains(e.Message, "as it was") || !strings.Contains(e.Message, "look at the file") {
		t.Errorf("%q", e.Message)
	}
}

func TestMachineLostWhileWriting(t *testing.T) {
	h := newHouse(t)
	h.app.cut, h.app.offline = true, true
	if _, err := h.change(false); err == nil {
		t.Fatal("no error")
	}
	if _, err := h.change(false); err != ErrBusy {
		t.Errorf("another at once: %v", err)
	}
	h.app.mu.Lock()
	h.app.offline = false
	h.app.mu.Unlock()
	h.wait(t, Failed)
	h.app.is(t, "a", "a")
}

// The hub stops at each step, and starts again.
func TestHubStopsHalfway(t *testing.T) {
	for _, c := range []struct {
		status, file, running string
		breaks                bool
		want, endFile         string
	}{
		{Writing, "a", "a", false, Failed, "a"},     // it did not get to write
		{Writing, "b", "a", false, Failed, "a"},     // it did, and nobody was told
		{Restarting, "b", "a", false, Done, "b"},    //
		{Restarting, "b", "a", true, Reverted, "a"}, //
		{Checking, "b", "b", false, Done, "b"},      //
		{Checking, "b", "b", true, Reverted, "a"},   //
		{Reverting, "b", "b", true, Reverted, "a"},  // the file not yet back
		{Reverting, "a", "b", true, Reverted, "a"},  // back, but the app not
	} {
		t.Run(c.status+" "+c.file+" "+c.want, func(t *testing.T) {
			h := newHouse(t)
			h.stop()
			h.app.file, h.app.running, h.app.breaks["b"] = c.file, c.running, c.breaks
			if c.file == "b" || c.status != Writing {
				h.app.kept["e1"] = "a"
			}
			e := &Edit{ID: "e1", Container: "1:web", Path: "/srv/web/compose.yaml", Status: c.status, At: time.Now(), machine: 1, data: data{Service: "web", Worked: true}}
			if err := h.insert(context.Background(), e, "sam"); err != nil {
				t.Fatal(err)
			}
			h.start(t)
			h.wait(t, c.want)
			want := c.endFile
			if c.status == Writing {
				want = "a"
			}
			h.app.is(t, c.endFile, want)
		})
	}
}

// Whoever asked leaves: the check goes on by itself.
func TestAskerLeaves(t *testing.T) {
	h := newHouse(t)
	h.app.breaks["b"] = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// They leave once the file is written, and the app starts again when they are gone.
	left := make(chan struct{})
	h.app.up = func() {
		cancel()
		<-left
	}
	e, err := h.Apply(ctx, "1:web", Input{Path: "/x", Old: "a", New: "b", Version: "a"}, "sam", false)
	close(left)
	if err != nil || e.Status != Restarting {
		t.Fatalf("%+v %v", e, err)
	}
	h.wait(t, Reverted)
	h.app.is(t, "a", "a")
}

type repo struct {
	Git      // what this package does not call
	content  string
	proposed []upd.RepoFile
	status   upd.ChangeStatus
	restored bool
	leave    func() // called once the pull request is open
}

func (g *repo) Locate(context.Context, string, []string, string, string) (*upd.Location, error) {
	return &upd.Location{Repo: "alex/homelab", Branch: "main", Path: "web/compose.yaml"}, nil
}
func (g *repo) ReadFile(context.Context, string, string, string) (*upd.RepoFile, error) {
	return &upd.RepoFile{Path: "web/compose.yaml", Content: []byte(g.content), SHA: "1"}, nil
}
func (g *repo) ProposeFiles(_ context.Context, _, _, _ string, f []upd.RepoFile, _, _ string) (upd.Change, error) {
	g.proposed = f
	if g.leave != nil {
		g.leave()
	}
	return upd.Change{Mode: "pr", PRNumber: 3, PRURL: "https://git.home.arpa/3"}, nil
}
func (g *repo) Status(context.Context, upd.Change) (upd.ChangeStatus, error) { return g.status, nil }
func (g *repo) RestoreFiles(_ context.Context, _ upd.Change, expect map[string]string, _ string) (upd.Change, error) {
	g.restored = len(expect) == 1
	return upd.Change{}, nil
}

func TestFileInGit(t *testing.T) {
	h := newHouse(t)
	g := &repo{content: "services:\n  web:\n    mem_limit: 24m\n"}
	h.app.file, h.app.running = g.content, g.content
	h.Git = func() Git { return g }
	in := Input{Path: "/srv/web/compose.yaml", Old: "24m", New: "96m", Version: g.content}
	var ask *ApprovalError
	if _, err := h.Apply(context.Background(), "1:web", in, "sam", false); !errors.As(err, &ask) || ask.Preview.Repo != "alex/homelab" {
		t.Fatalf("a pull request without a person: %v", err)
	}
	e, err := h.Apply(context.Background(), "1:web", h.seen(in), "sam", true)
	if err != nil || e.Status != Proposed || e.PRURL == "" || len(g.proposed) != 1 || !strings.Contains(string(g.proposed[0].Content), "96m") {
		t.Fatalf("%+v %v %+v", e, err, g.proposed)
	}
	h.app.is(t, g.content, g.content) // the machine is not touched
	raw, _ := json.Marshal(undoData{e.ID})
	if err := h.undo(context.Background(), raw); err == nil {
		t.Error("undone while it is open")
	}
	g.status.Merged = true
	if err := h.undo(context.Background(), raw); err != nil || !g.restored || h.row(t).Status != Reverted {
		t.Errorf("%v %+v", err, h.row(t))
	}
}

// The pull request changes what was approved on the machine's file, or there is
// none.
func TestGitChangesTheSamePlace(t *testing.T) {
	const (
		tail = "    image: app:1\n    init: true\n    tty: true\n    read_only: true\n"
		onA  = "services:\n  a:\n" + tail + "    restart: always\n  b:\n    image: db:1\n"
	)
	for name, c := range map[string]struct {
		git  string
		same bool
	}{
		"as on the machine": {onA, true},
		"other changes far": {"# Home\nname: home\n" + onA + "  c:\n    image: c:1\nvolumes:\n  data:\n", true},
		"only in b":         {"services:\n  a:\n    image: app:1\n    restart: no\n  b:\n    image: db:1\n    restart: always\n", false},
		// Three lines around it do not tell one app from the other.
		"only in b, alike": {"services:\n  a:\n    image: app:1\n  c:\n" + tail + "    restart: always\n  b:\n    image: db:1\n", false},
	} {
		h := newHouse(t)
		g := &repo{content: c.git}
		h.app.file = onA
		h.Git = func() Git { return g }
		in := h.seen(Input{Path: "/srv/web/compose.yaml", Old: "restart: always", New: "restart: unless-stopped", Version: onA})
		e, err := h.Apply(context.Background(), "1:web", in, "sam", true)
		if c.same && (err != nil || e.Status != Proposed || len(g.proposed) != 1) {
			t.Errorf("%s: %+v %v", name, e, err)
		}
		if !c.same && (err == nil || len(g.proposed) != 0) {
			t.Errorf("%s: opened, %v", name, err)
		}
	}
}

// Whoever asked closes the page as the pull request opens: it is known anyway.
func TestAskerLeavesAsThePullRequestOpens(t *testing.T) {
	h := newHouse(t)
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	h.Git = func() Git { return &repo{content: "a", leave: leave} }
	in := h.seen(Input{Path: "/srv/web/compose.yaml", Old: "a", New: "b", Version: "a"})
	if _, err := h.Apply(ctx, "1:web", in, "sam", true); err != nil {
		t.Fatal(err)
	}
	if e := h.row(t); e.Status != Proposed || e.PRURL == "" || e.AuditID == 0 {
		t.Errorf("%+v", e)
	}
}

// deaf is a machine that is away when a change ends.
type deaf struct {
	*machine
	calls atomic.Int32
	hears atomic.Bool
}

func (d *deaf) EditEnd(ctx context.Context, machine int64, id string) error {
	d.calls.Add(1)
	if !d.hears.Load() {
		return fleet.ErrNotConnected
	}
	return d.machine.EditEnd(ctx, machine, id)
}

func (d *deaf) told(n int) bool {
	for range 1000 {
		d.mu.Lock()
		l := len(d.ended)
		d.mu.Unlock()
		if l >= n {
			return true
		}
		time.Sleep(time.Millisecond)
	}
	return false
}

// It is told that the change ended when it comes back, and after the hub stops.
func TestTellsLaterThatItEnded(t *testing.T) {
	h := newHouse(t)
	d := &deaf{machine: h.app}
	h.Fleet = d
	if _, err := h.change(false); err != nil {
		t.Fatal(err)
	}
	for d.calls.Load() < 2 {
		time.Sleep(time.Millisecond)
	}
	d.hears.Store(true)
	if !d.told(1) {
		t.Fatal("not told when it came back")
	}
	h.stop()
	h.start(t)
	if !d.told(2) {
		t.Error("not told when the hub started")
	}
}

// slowLook is a machine that takes its time to look at a change.
type slowLook struct {
	*machine
	looking chan agentproto.EditArgs
	resume  chan struct{}
}

func (m *slowLook) EditPreview(ctx context.Context, id string, q agentproto.EditArgs) (agentproto.EditPreview, error) {
	m.looking <- q
	<-m.resume
	return m.machine.EditPreview(ctx, id, q)
}

func TestLookingDoesNotKeepTheTurn(t *testing.T) {
	h := newHouse(t)
	s := &slowLook{h.app, make(chan agentproto.EditArgs, 1), make(chan struct{})}
	h.Fleet = s
	in := Input{Path: "/srv/web/compose.yaml", Old: "a", New: "b", Version: "a", State: "ab"}
	for _, person := range []bool{false, true} {
		h.app.file = "a"
		end := make(chan error, 1)
		go func() {
			_, err := h.Apply(context.Background(), "1:web", in, "sam", person)
			end <- err
		}()
		if q := <-s.looking; q.Approved != person || q.State != in.State {
			t.Errorf("%+v", q)
		}
		release, ok := h.Turns.Hold("1:home")
		if !ok {
			t.Fatal("the turn is kept while looking")
		}
		// Taken meanwhile by another, it is busy.
		s.resume <- struct{}{}
		if err := <-end; err != ErrBusy {
			t.Errorf("%v", err)
		}
		release()
	}
}

// The machine stops answering while the pilot's change is being written. The
// pilot tells «Farranest leaves it as it was as soon as it answers» and ends; when
// the machine answers, the file can not go back. Nobody else will tell.
func TestWriteCutShortThatCannotGoBackIsToldOnce(t *testing.T) {
	for _, actor := range []string{"sam", System} {
		h := newHouse(t)
		told := make(chan notify.Notification, 9)
		h.Notify = func(n notify.Notification) { told <- n }
		h.app.cut, h.app.stuck = true, true
		if _, err := h.Apply(context.Background(), "1:web", Input{Path: "/srv/web/compose.yaml", Old: "a", New: "b", Version: "a"}, actor, false); err == nil {
			t.Fatal("no error")
		}
		for range 500 {
			if h.row(t).Status == RevertFailed {
				break
			}
			time.Sleep(time.Millisecond)
		}
		time.Sleep(20 * time.Millisecond)
		if e := h.row(t); e.Status != RevertFailed || len(told) != 1 {
			t.Errorf("asked by %s: %s, %d notices", actor, e.Status, len(told))
		}
	}
}
