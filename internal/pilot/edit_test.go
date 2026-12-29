package pilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/appedit"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/pilotgate"
)

// app is an app whose file the pilot changes, through appedit.
type app struct {
	appedit.Fleet
	file, kept string
	breaks     string // the file it does not run with
}

func (a *app) Container(string) (fleet.ContainerView, error) {
	return fleet.ContainerView{ID: "1:app", Name: "app", MachineID: 1}, nil
}

func (a *app) LookContainer(context.Context, string) (agentproto.LookContainer, error) {
	if a.file == a.breaks {
		return agentproto.LookContainer{ID: "x", State: "exited", ExitCode: 78}, nil
	}
	return agentproto.LookContainer{ID: "x", State: "running"}, nil
}

func (a *app) EditPreview(_ context.Context, _ string, q agentproto.EditArgs) (agentproto.EditPreview, error) {
	return agentproto.EditPreview{Path: q.Path, Version: a.file, Free: true}, nil
}

func (a *app) EditApply(ctx context.Context, id string, q agentproto.EditArgs) (agentproto.EditPreview, error) {
	a.kept, a.file = a.file, strings.Replace(a.file, q.Old, q.New, 1)
	return a.EditPreview(ctx, id, q)
}

func (a *app) EditUp(context.Context, int64, string) error { return nil }

// The agent's rule: never over what someone changed later.
func (a *app) EditRestore(context.Context, int64, string) error {
	if a.file != "A=2" {
		return &fleet.LookError{Msg: "the file has changed since"}
	}
	a.file = a.kept
	return nil
}

func (a *app) EditEnd(context.Context, int64, string) error { return nil }

type turns struct{}

func (turns) Turn(context.Context, string) (string, error) { return "1:app", nil }
func (turns) Hold(string) (func(), bool)                   { return func() {}, true }

// editDoer answers the change of a file as the API does.
type editDoer struct {
	*fakeDoer
	edits *appedit.Manager
}

func (d editDoer) Do(ctx context.Context, c caller.Caller, method, path string, body any, h map[string]string) (int, json.RawMessage, error) {
	if path != "/api/v1/containers/1:app/files/content" {
		return d.fakeDoer.Do(ctx, c, method, path, body, h)
	}
	e, err := d.edits.Apply(ctx, "1:app", body.(appedit.Input), appedit.System, true)
	if err != nil {
		b, _ := json.Marshal(map[string]string{"error": e.Status, "message": err.Error()})
		return 409, b, nil
	}
	b, _ := json.Marshal(e)
	return 200, b, nil
}

func editWorld(t *testing.T) (*world, *app) {
	w := incidentWorld(t)
	w.doer.resp["GET /api/v1/containers"] = `[{"id":"1:app","image":"app:1","state":"running"}]`
	a := &app{file: "A=1"}
	m := &appedit.Manager{DB: w.p.DB, Fleet: a, Audit: w.p.Audit, Turns: turns{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Monitors: func(string) []int64 { return nil }, Notify: w.p.Notify,
		Times: appedit.Times{Poll: time.Millisecond, Settle: 2 * time.Millisecond, Start: 20 * time.Millisecond, Health: 20 * time.Millisecond, Monitor: 10 * time.Millisecond, Up: 20 * time.Millisecond}}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w.p.Doer = editDoer{w.doer, m}
	return w, a
}

func editOn(incident int64, target string) pilotgate.Request {
	r := onIncident(pilotgate.ConfigEdit, incident, target, runbookParams{ContainerID: "1:app"})
	var in editParams
	json.Unmarshal(r.Params, &in)
	in.Edit = appedit.Input{Path: "/srv/app/.env", Old: "A=1", New: "A=2", Version: "A=1"}
	r.Params, _ = json.Marshal(in)
	return r
}

// fails has the alert still open when the change is looked at later.
func (w *world) fails(t *testing.T, id int64) *Action {
	t.Helper()
	w.beat(w.now, strings.Repeat("d", 14))
	w.p.verifyOne(context.Background(), id)
	return w.action(t, id)
}

func (w *world) kinds() (out []string) {
	for _, n := range w.notified {
		out = append(out, n.Kind)
	}
	return out
}

// The app runs with the change, so its own check passes, and the alert is still
// open minutes later: the file goes back, with one notice, and the same change
// is not made again for a week.
func TestConfigurationGoesBackWhenTheAlertStays(t *testing.T) {
	w, a := editWorld(t)
	ctx := context.Background()
	d := w.p.Submit(ctx, editOn(3, "incident:3"))
	if err := w.p.approve(ctx, d.ID, "sam"); err != nil {
		t.Fatal(err)
	}
	if x := w.action(t, d.ID); a.file != "A=2" || x.State != "verifying" || !x.Undoable {
		t.Fatalf("%q %+v", a.file, x)
	}
	w.notified = nil
	x := w.fails(t, d.ID)
	if a.file != "A=1" || x.State != "undone" || x.Note == nil || *x.Note != pilotgate.UndoneByPilot {
		t.Fatalf("%q %+v", a.file, x)
	}
	if k := w.kinds(); len(k) != 1 || k[0] != "pilot.undone" {
		t.Errorf("notices %v", w.notified)
	}
	if d := w.p.Submit(ctx, editOn(4, "incident:4")); d.Mode != pilotgate.Never || d.ID != 0 {
		t.Errorf("the same change in the next incident: %+v", d)
	}
	w.now = w.now.Add(8 * 24 * time.Hour)
	if d := w.p.Submit(ctx, editOn(5, "incident:5")); d.Mode != pilotgate.Ask {
		t.Errorf("a week later: %+v", d)
	}
}

func TestConfigurationSomeoneChangedLaterStays(t *testing.T) {
	w, a := editWorld(t)
	ctx := context.Background()
	d := w.p.Submit(ctx, editOn(3, "incident:3"))
	if err := w.p.approve(ctx, d.ID, "sam"); err != nil {
		t.Fatal(err)
	}
	a.file, w.notified = "A=2 B=3", nil
	x := w.fails(t, d.ID)
	if a.file != "A=2 B=3" || x.State != "failed" || !strings.Contains(*x.Result, "the file has changed since") {
		t.Fatalf("%q %+v", a.file, x)
	}
	if k := w.kinds(); len(k) != 1 || k[0] != "pilot.failed" || !strings.Contains(w.notified[0].Message, "the change is still there") {
		t.Errorf("notices %v", w.notified)
	}
}

func TestConfigurationBackAndStillFailing(t *testing.T) {
	w, a := editWorld(t)
	ctx := context.Background()
	d := w.p.Submit(ctx, editOn(3, "incident:3"))
	if err := w.p.approve(ctx, d.ID, "sam"); err != nil {
		t.Fatal(err)
	}
	a.breaks, w.notified = "A=1", nil
	x := w.fails(t, d.ID)
	if a.file != "A=1" || x.State != "undone" {
		t.Fatalf("%q %+v", a.file, x)
	}
	if len(w.notified) != 1 || !strings.Contains(w.notified[0].Message, "I undid it. The file is back as it was, but the app still fails") {
		t.Errorf("notices %v", w.notified)
	}
}

// Put back at once by the check that follows the change: not made again either.
func TestConfigurationPutBackAtOnceIsNotRepeated(t *testing.T) {
	w, a := editWorld(t)
	a.breaks = "A=2"
	ctx := context.Background()
	d := w.p.Submit(ctx, editOn(3, "incident:3"))
	w.notified = nil
	if err := w.p.approve(ctx, d.ID, "sam"); err != nil {
		t.Fatal(err)
	}
	if len(w.notified) != 1 || !strings.Contains(w.notified[0].Message, "but it failed: The container does not stay running (exited, exit code 78). The file is back as it was and the app runs with it") {
		t.Errorf("notices %v", w.notified)
	}
	if x := w.action(t, d.ID); a.file != "A=1" || x.State != "failed" {
		t.Fatalf("%q %+v", a.file, x)
	}
	if d := w.p.Submit(ctx, editOn(4, "incident:4")); d.Mode != pilotgate.Never {
		t.Errorf("%+v", d)
	}
}

// approved is the world with the change applied and its later check pending.
func approved(t *testing.T) (*world, *app, int64) {
	t.Helper()
	w, a := editWorld(t)
	d := w.p.Submit(context.Background(), editOn(3, "incident:3"))
	if err := w.p.approve(context.Background(), d.ID, "sam"); err != nil {
		t.Fatal(err)
	}
	w.notified = nil
	return w, a, d.ID
}

func (w *world) incidents(s string) { w.doer.resp["GET /api/v1/incidents?monitorId=5"] = s }

const ended = `"endedAt":"2026-11-28T10:01:00Z"`

func kept(t *testing.T, w *world, a *app, id int64) {
	t.Helper()
	if x := w.action(t, id); a.file != "A=2" || x.State != "verifying" {
		t.Errorf("a change that works was undone: file %q, state %s, notices %+v", a.file, x.State, w.notified)
	}
}

// The hub is off for 20 minutes right after the change. The app works: its
// first check when the hub is back passes and the alert is closed.
func TestTimeWithTheHubOffDoesNotCount(t *testing.T) {
	w, a, id := approved(t)
	w.incidents(`[{"id":3,` + ended + `}]`)
	back := w.now.Add(20 * time.Minute)
	w.doer.resp[beats] = fmt.Sprintf(`[{"t":%d,"status":"up"}]`, back.UnixMilli())
	w.now = back
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.p.Start(ctx)
	w.now = back.Add(15 * time.Second)
	w.p.verifyOne(ctx, id)
	kept(t, w, a, id)
}

// The change fixed the app; then what it hangs from (the router, its
// machine) goes down, and its new incident is silenced by that one.
func TestTimeWithTheParentDownDoesNotCount(t *testing.T) {
	w, a, id := approved(t)
	w.incidents(`[{"id":4,"suppressedBy":9},{"id":3,` + ended + `}]`)
	start := w.now
	w.doer.resp["GET /api/v1/monitors/5"] = `{"type":"http","suppressedBy":9}`
	w.beat(start, "uuudddddddd")
	w.p.verifyOne(context.Background(), id)
	kept(t, w, a, id)
	// Back an hour later: it has its time to answer again.
	w.beat(start, "uuu"+strings.Repeat("d", 120))
	w.p.verifyOne(context.Background(), id)
	w.doer.resp["GET /api/v1/monitors/5"] = `{"type":"http"}`
	w.incidents(`[{"id":4,"suppressedBy":9,` + ended + `},{"id":3,` + ended + `}]`)
	w.beat(start, "uuu"+strings.Repeat("d", 120)+"u")
	w.p.verifyOne(context.Background(), id)
	kept(t, w, a, id)
	w.beat(start, "uuu"+strings.Repeat("d", 120)+"uuuuuu")
	w.p.verifyOne(context.Background(), id)
	if x := w.action(t, id); a.file != "A=2" || x.State != "done" {
		t.Errorf("file %q, state %s", a.file, x.State)
	}
}

// Farranest itself has no network: its checks do not count.
func TestChecksWithoutNetworkDoNotCount(t *testing.T) {
	w, a, id := approved(t)
	w.beat(w.now, "dddddddddddd")
	w.doer.resp[beats] = strings.ReplaceAll(w.doer.resp[beats], `"down"`, `"unknown"`)
	w.p.verifyOne(context.Background(), id)
	kept(t, w, a, id)
}

// slowApp has a healthcheck that takes longer than the API's answer.
type slowApp struct {
	*app
	ready chan struct{}
	stuck bool
}

func (a *slowApp) LookContainer(ctx context.Context, id string) (agentproto.LookContainer, error) {
	if a.file == "A=1" {
		return a.app.LookContainer(ctx, id)
	}
	select {
	case <-a.ready:
		return agentproto.LookContainer{ID: "x", State: "running", Health: &agentproto.LookHealth{Status: "unhealthy"}}, nil
	default:
		return agentproto.LookContainer{ID: "x", State: "running", Health: &agentproto.LookHealth{Status: "starting"}}, nil
	}
}

func (a *slowApp) EditRestore(ctx context.Context, m int64, id string) error {
	if a.stuck {
		return &fleet.LookError{Msg: "no space left on device"}
	}
	return a.app.EditRestore(ctx, m, id)
}

type shortDoer struct{ editDoer }

func (d shortDoer) Do(ctx context.Context, c caller.Caller, method, path string, body any, h map[string]string) (int, json.RawMessage, error) {
	if strings.HasSuffix(path, "/files/content") { // editAnswer
		var cancel func()
		ctx, cancel = context.WithTimeout(ctx, 10*time.Millisecond)
		defer cancel()
	}
	return d.editDoer.Do(ctx, c, method, path, body, h)
}

func slow(t *testing.T, stuck bool) (*world, *slowApp, *appedit.Manager, int64) {
	t.Helper()
	w, a := editWorld(t)
	s := &slowApp{app: a, ready: make(chan struct{}), stuck: stuck}
	d := w.p.Doer.(editDoer)
	d.edits.Fleet, d.edits.Times.Health = s, 5*time.Second
	w.p.Doer = shortDoer{d}
	r := w.p.Submit(context.Background(), editOn(3, "incident:3"))
	if err := w.p.approve(context.Background(), r.ID, "sam"); err != nil {
		t.Fatal(err)
	}
	if x := w.action(t, r.ID); x.State != "verifying" {
		t.Fatalf("%+v", x)
	}
	w.notified = nil
	return w, s, d.edits, r.ID
}

func editStatus(t *testing.T, w *world, want string) {
	t.Helper()
	var st string
	for range 500 {
		w.p.DB.QueryRow(`SELECT status FROM app_edits`).Scan(&st)
		if st == want {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("the edit is %s, not %s", st, want)
}

// The API answers after 150 s with the check still going (a healthcheck may
// take 3 minutes). The check fails later and the file goes back, or cannot; the
// alert closed meanwhile. The pilot must not call it a success, in silence.
func TestOwnCheckThatFailsAfterTheAnswerIsNoSuccess(t *testing.T) {
	for name, c := range map[string]struct {
		stuck       bool
		edit, state string
	}{"goes back": {false, appedit.Reverted, "undone"}, "cannot go back": {true, appedit.RevertFailed, "failed"}} {
		t.Run(name, func(t *testing.T) {
			w, s, _, id := slow(t, c.stuck)
			close(s.ready)
			editStatus(t, w, c.edit)
			w.incidents(`[{"id":3,` + ended + `}]`)
			w.beat(w.now, "uuuuuuu")
			w.p.verifyOne(context.Background(), id)
			if x := w.action(t, id); x.State != c.state || len(w.notified) != 1 {
				t.Errorf("file %q, edit %s; the pilot says %s (%v), notices %+v", s.file, c.edit, x.State, deref(x.Result), w.notified)
			}
		})
	}
}

// The later check comes while the change is still being checked.
func TestLaterCheckWaitsForTheFirst(t *testing.T) {
	w, s, m, id := slow(t, false)
	m.Turns = busy{}
	w.fails(t, id)
	if x := w.action(t, id); x.State != "verifying" || len(w.notified) != 0 {
		t.Errorf("%s (%v), notices %+v", x.State, deref(x.Result), w.notified)
	}
	close(s.ready)
	editStatus(t, w, appedit.Reverted)
}

type busy struct{ turns }

func (busy) Hold(string) (func(), bool) { return nil, false }

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// heldApp keeps the machine's answer to the restore until told, and it is a no.
type heldApp struct {
	*app
	asked, answer chan struct{}
}

func (a *heldApp) EditRestore(context.Context, int64, string) error {
	a.asked <- struct{}{}
	<-a.answer
	return fleet.ErrNotConnected
}

// A person presses Undo while the pilot is undoing, and the machine does not
// answer: the file stays changed, and somebody has to hear it.
func TestUndoWaitsForAnotherUnderWay(t *testing.T) {
	w, a := editWorld(t)
	h := &heldApp{a, make(chan struct{}, 2), make(chan struct{})}
	w.p.Doer.(editDoer).edits.Fleet = h
	id := w.p.Submit(context.Background(), editOn(3, "incident:3")).ID
	if err := w.p.approve(context.Background(), id, "sam"); err != nil {
		t.Fatal(err)
	}
	w.notified = nil
	w.beat(w.now, strings.Repeat("d", 14))
	auto, person := make(chan struct{}), make(chan error, 1)
	go func() { w.p.verifyOne(context.Background(), id); close(auto) }()
	<-h.asked
	go func() { person <- w.p.UndoAction(context.Background(), id, "sam") }()
	time.Sleep(50 * time.Millisecond)
	close(h.answer)
	<-auto
	err := <-person
	if x := w.action(t, id); a.file == "A=2" && (x.State == "undone" || err == nil || len(w.notified) == 0) {
		t.Errorf("the file is still changed, and the action is %s (%s), the person got %v, notices %+v", x.State, deref(x.Note), err, w.notified)
	}
}

// noticer sees that the parent is down only when its check runs.
type noticer struct{ editDoer }

func (d noticer) Do(ctx context.Context, c caller.Caller, method, path string, body any, h map[string]string) (int, json.RawMessage, error) {
	if path == "/api/v1/monitors/5/check" {
		d.resp["GET /api/v1/monitors/5"] = `{"type":"http","suppressedBy":9}`
	}
	return d.editDoer.Do(ctx, c, method, path, body, h)
}

// The later check itself is the first to find that the parent is down.
func TestLaterCheckFindsTheParentDown(t *testing.T) {
	w, a, id := approved(t)
	w.p.Doer = noticer{w.p.Doer.(editDoer)}
	w.incidents(`[{"id":4,"suppressedBy":9},{"id":3,` + ended + `}]`)
	w.beat(w.now, "uuudddddddd")
	w.p.verifyOne(context.Background(), id)
	kept(t, w, a, id)
}

// An undo takes the audit entry a moment before the status of the change says
// so, and frees it a moment after: in between, the file is not back.
func TestUndoTakenByAnotherIsNotCalledDone(t *testing.T) {
	w, a, id := approved(t)
	if _, err := w.p.DB.Exec(`UPDATE audit SET undone_at=1, undone_by=? WHERE id=(SELECT audit_id FROM app_edits)`, Actor); err != nil {
		t.Fatal(err)
	}
	x := w.action(t, id)
	freed := make(chan struct{})
	go func() {
		defer close(freed)
		time.Sleep(50 * time.Millisecond)
		w.p.DB.Exec(`UPDATE audit SET undone_at=NULL, undone_by=NULL`)
	}()
	if err := undoEdit(context.Background(), w.p, x); err != nil || a.file != "A=1" {
		t.Errorf("once free it is undone: file %q, %v", a.file, err)
	}
	<-freed

	w, a, id = approved(t)
	w.p.DB.Exec(`UPDATE audit SET undone_at=1, undone_by=? WHERE id=(SELECT audit_id FROM app_edits)`, Actor)
	if err := undoEdit(context.Background(), w.p, w.action(t, id)); err == nil || errors.Is(err, errBack) || errors.Is(err, audit.ErrNotUndoable) {
		t.Errorf("never freed: file %q, %v", a.file, err)
	}
}
