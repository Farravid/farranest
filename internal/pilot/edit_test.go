package pilot

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/appedit"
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
