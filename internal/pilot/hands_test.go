package pilot

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/pilotgate"
)

const beats = "GET /api/v1/monitors/5/heartbeats?limit=100"

// incidentWorld: incident 3 of monitor 5 (http), everything on automatic.
func incidentWorld(t *testing.T) *world {
	w := newWorld(t)
	w.doer.resp = map[string]string{"GET /api/v1/monitors/5": `{"type":"http"}`, "GET /api/v1/incidents?monitorId=5": `[{"id":3}]`}
	w.set.MaxPerHour = 50
	for _, a := range []string{pilotgate.RunbooksOnAlert, pilotgate.GuestsStart, pilotgate.UpdatesRevert, pilotgate.MonitorsFix} {
		w.set.Policies[a] = "auto"
	}
	return w
}

func onIncident(action string, id int64, target string, p runbookParams) pilotgate.Request {
	p.IncidentID, p.MonitorID = id, 5
	b, _ := json.Marshal(p)
	return pilotgate.Request{Action: action, Target: target, Title: "Fix it", Source: "agent:watchdog", Params: b, Escalate: true}
}

// beat records the monitor's checks since start: "u" up, "d" down, "m"
// maintenance, every 30 s.
func (w *world) beat(start time.Time, seq string) {
	var out []string
	for i, c := range seq {
		st := map[rune]string{'u': "up", 'd': "down", 'm': "maintenance"}[c]
		out = append(out, fmt.Sprintf(`{"t":%d,"status":%q}`, start.Add(time.Duration(i+1)*30*time.Second).UnixMilli(), st))
	}
	w.doer.resp[beats] = "[" + strings.Join(out, ",") + "]"
	w.now = start.Add(time.Duration(len(seq)) * 30 * time.Second)
}

func (w *world) action(t *testing.T, id int64) *Action {
	t.Helper()
	a, ok := w.p.get(context.Background(), id)
	if !ok {
		t.Fatalf("no action %d", id)
	}
	return a
}

// An action is the fix only when the app keeps answering: three checks and
// two minutes, with the incident closed. One that answers for a minute and
// falls again did not work.
func TestFixedOnlyIfItHolds(t *testing.T) {
	w := incidentWorld(t)
	ctx := context.Background()
	restart := runbookParams{RunbookID: "restart", Target: "1:app", ContainerID: "1:app"}
	d := w.p.Submit(ctx, onIncident(pilotgate.RunbooksOnAlert, 3, "incident:3", restart))
	start := w.now
	closed := `[{"id":3,"endedAt":"2026-11-28T10:01:00Z"}]`
	w.doer.resp["GET /api/v1/incidents?monitorId=5"] = closed
	for _, seq := range []string{"u", "uuu", "uuuu"} {
		w.beat(start, seq)
		if w.p.verifyDue(ctx); w.action(t, d.ID).State != "verifying" {
			t.Fatalf("%s: %+v", seq, w.action(t, d.ID))
		}
	}
	if !w.doer.called("POST /api/v1/monitors/5/check") {
		t.Fatal("the monitor is run again, not waited for")
	}
	// It fell again: a new incident, still open 5 minutes after the action.
	w.doer.resp["GET /api/v1/incidents?monitorId=5"] = `[{"id":4},{"id":3,"endedAt":"2026-11-28T10:01:00Z"}]`
	w.beat(start, "uudddddddd")
	w.p.verifyDue(ctx)
	if a := w.action(t, d.ID); a.State != "failed" || !strings.Contains(*a.Result, "failed again") {
		t.Fatalf("answered a minute: %s %v", a.State, a.Result)
	}

	d = w.p.Submit(ctx, onIncident(pilotgate.RunbooksOnAlert, 5, "incident:5", restart))
	start = w.now
	w.doer.resp["GET /api/v1/incidents?monitorId=5"] = strings.Replace(closed, "3", "5", 1)
	w.beat(start, "duuuuu")
	w.p.verifyDue(ctx)
	if a := w.action(t, d.ID); a.State != "done" {
		t.Fatalf("two and a half minutes answering: %s %v", a.State, a.Result)
	}
}

func fixWorld(t *testing.T) (*world, int64) {
	w := incidentWorld(t)
	w.doer.resp["GET /api/v1/monitors/5"] = `{"type":"http","target":"http://app.home.arpa","expectedStatus":"200"}`
	w.doer.resp["POST /api/v1/monitors/5/check"] = `{"status":"up"}`
	d := w.p.Submit(context.Background(), onIncident(pilotgate.MonitorsFix, 3, "incident:3", runbookParams{Fix: &Fix{Target: "http://app.home.arpa", From: "200", To: "200,401"}}))
	return w, d.ID
}

const patched = `{"type":"http","target":"http://app.home.arpa","expectedStatus":"200,401"}`

// A correction that does not hold goes back by itself, and one that can't go
// back says so instead of passing for undone.
func TestCorrectionIsUndone(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name        string
		status      int
		state, says string
	}{
		{"undone", 0, "undone", "still open"},
		{"undoing fails", 500, "failed", "could not be undone"},
	} {
		w, id := fixWorld(t)
		if a := w.action(t, id); a.State != "verifying" || !w.doer.called("PATCH /api/v1/monitors/5") {
			t.Fatalf("%s: %+v", c.name, a)
		}
		w.doer.resp["GET /api/v1/monitors/5"] = patched
		w.doer.fail["PATCH /api/v1/monitors/5"] = c.status
		w.beat(w.now, "dddddddddd")
		w.p.verifyDue(ctx)
		if a := w.action(t, id); a.State != c.state || !strings.Contains(*a.Result, c.says) {
			t.Fatalf("%s: %s %v", c.name, a.State, *a.Result)
		}
	}
	// Somebody edited the monitor meanwhile: theirs stays.
	w, id := fixWorld(t)
	w.doer.resp["GET /api/v1/monitors/5"] = strings.Replace(patched, "200,401", "204", 1)
	if err := w.p.undo(ctx, id, "x", true); err == nil || !strings.Contains(err.Error(), "a person changed") {
		t.Fatal(err)
	}
}

// The monitor changed since the proposal: nothing is written.
func TestCorrectionChecksTheMonitorAgain(t *testing.T) {
	for _, now := range []string{
		`{"type":"http","target":"http://other.home.arpa","expectedStatus":"200"}`,
		`{"type":"http","target":"http://app.home.arpa","expectedStatus":"204"}`,
	} {
		w := incidentWorld(t)
		w.doer.resp["GET /api/v1/monitors/5"] = now
		d := w.p.Submit(context.Background(), onIncident(pilotgate.MonitorsFix, 3, "incident:3", runbookParams{Fix: &Fix{Target: "http://app.home.arpa", From: "200", To: "200,401"}}))
		if a := w.action(t, d.ID); a.State != "failed" || w.doer.called("PATCH /api/v1/monitors/5") {
			t.Fatalf("%s: %+v", now, a)
		}
	}
}

// Going back follows the run that goes back before looking at the monitor, and
// only starts from the last update.
func TestGoesBackFromAnUpdate(t *testing.T) {
	w := incidentWorld(t)
	ctx := context.Background()
	in := runbookParams{RunID: 7, ContainerID: "1:app"}
	w.doer.resp["GET /api/v1/updates/1:app"] = `{"history":[{"id":8},{"id":7}]}`
	d := w.p.Submit(ctx, onIncident(pilotgate.UpdatesRevert, 3, "incident:3", in))
	if a := w.action(t, d.ID); a.State != "failed" || w.doer.called("POST /api/v1/updates/runs/7/revert") {
		t.Fatalf("not the last one: %+v", a)
	}
	w.doer.resp["GET /api/v1/updates/1:app"] = `{"history":[{"id":7}]}`
	w.doer.resp["POST /api/v1/updates/runs/7/revert"] = `{"id":9}`
	d = w.p.Submit(ctx, onIncident(pilotgate.UpdatesRevert, 3, "incident:3/follow-up", in))
	w.doer.resp["GET /api/v1/updates/runs/9"] = `{"state":"verifying"}`
	w.now = w.now.Add(10 * time.Minute)
	if w.p.verifyDue(ctx); w.action(t, d.ID).State != "verifying" {
		t.Fatal("the run has not ended")
	}
	w.doer.resp["GET /api/v1/updates/runs/9"] = fmt.Sprintf(`{"state":"revert_failed","endedAt":%q}`, w.now.Format(time.RFC3339))
	w.now = w.now.Add(time.Minute)
	w.p.verifyDue(ctx)
	if a := w.action(t, d.ID); a.State != "failed" || !strings.Contains(*a.Result, "could not go back") {
		t.Fatalf("%s %v", a.State, a.Result)
	}
}

func TestStartsAGuest(t *testing.T) {
	w := incidentWorld(t)
	d := w.p.Submit(context.Background(), onIncident(pilotgate.GuestsStart, 3, "incident:3", runbookParams{Guest: "qemu/101"}))
	if a := w.action(t, d.ID); a.State != "verifying" || !w.doer.called("POST /api/v1/proxmox/guests/qemu/101/start") {
		t.Fatalf("%+v", a)
	}
}

// Two incidents of one container: only one of them acts on it at a time.
func TestTwoIncidentsOfOneResource(t *testing.T) {
	w := incidentWorld(t)
	ctx := context.Background()
	in := runbookParams{RunbookID: "restart", Target: "1:db", ContainerID: "1:db"}
	one := w.p.Submit(ctx, onIncident(pilotgate.RunbooksOnAlert, 3, "incident:3", in))
	two := w.p.Submit(ctx, onIncident(pilotgate.RunbooksOnAlert, 4, "incident:4", in))
	if one.Mode != pilotgate.Auto || two.Mode != pilotgate.Never || two.ID != one.ID {
		t.Fatalf("%+v %+v", one, two)
	}
	other := w.p.Submit(ctx, onIncident(pilotgate.RunbooksOnAlert, 4, "incident:4", runbookParams{RunbookID: "restart", Target: "1:app", ContainerID: "1:app"}))
	if other.Mode != pilotgate.Auto {
		t.Fatalf("another container: %+v", other)
	}
}

// The pilot is paused between deciding an action and making it: nothing
// happens until a person approves it.
func TestPausedBetweenDecidingAndActing(t *testing.T) {
	w := incidentWorld(t)
	ctx := context.Background()
	d := w.p.Decide(ctx, onIncident(pilotgate.GuestsStart, 3, "incident:3", runbookParams{Guest: "qemu/101"}))
	if d.Mode != pilotgate.Auto {
		t.Fatalf("%+v", d)
	}
	w.set.Paused = true
	if err := w.p.run(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	start := "POST /api/v1/proxmox/guests/qemu/101/start"
	a := w.action(t, d.ID)
	if a.State != "awaiting" || a.Mode != "ask" || a.ReviewID == nil || w.doer.called(start) {
		t.Fatalf("%+v", a)
	}
	if err := w.p.approve(ctx, d.ID, "alex"); err != nil || !w.doer.called(start) {
		t.Fatalf("approved while paused: %v", err)
	}
	// What a flow applies itself (an update) asks the same before starting.
	w.set.Paused = false
	d = w.p.Decide(ctx, pilotgate.Request{Action: pilotgate.UpdatesPatch, Target: "update:1:app", Title: "Update app"})
	w.set.Policies[pilotgate.UpdatesPatch] = "auto"
	if d.Mode == pilotgate.Auto && w.p.Held(ctx, d.ID) {
		t.Fatal("not paused")
	}
	w.set.Paused = true
	if d.Mode == pilotgate.Auto && !w.p.Held(ctx, d.ID) {
		t.Fatal("an update does not start with the pilot paused")
	}
}

// Nobody watching: a change of configuration waits for a person whatever the
// policy, and while it waits it holds nothing else back.
func TestConfigurationAlwaysAsks(t *testing.T) {
	w := incidentWorld(t)
	ctx := context.Background()
	w.set.Policies = map[string]string{pilotgate.ConfigEdit: "auto", pilotgate.RunbooksOnAlert: "auto"}
	r := onIncident(pilotgate.ConfigEdit, 3, "incident:3", runbookParams{ContainerID: "1:app"})
	r.Source = "agent:watchdog"
	d := w.p.Submit(ctx, r)
	w.p.verifyDue(ctx)
	if a := w.action(t, d.ID); d.Mode != pilotgate.Ask || a.State != "awaiting" || w.doer.called("POST /api/v1/containers/1:app/files/content") {
		t.Fatalf("%+v %+v", d, a)
	}
	restart := onIncident(pilotgate.RunbooksOnAlert, 4, "incident:4", runbookParams{RunbookID: "restart", ContainerID: "1:app", Target: "1:app"})
	if d := w.p.Submit(ctx, restart); d.Mode != pilotgate.Auto {
		t.Fatalf("a proposal holds the restart back: %+v", d)
	}
}
