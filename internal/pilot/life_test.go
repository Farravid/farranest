package pilot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/review"
)

var restartApp = runbookParams{RunbookID: "restart", Target: "1:app", ContainerID: "1:app"}

const restarted = "POST /api/v1/runbooks/restart/run"

func (w *world) open(t *testing.T, id int64) {
	t.Helper()
	w.p.DB.Exec(`INSERT OR IGNORE INTO monitors(id,config,created_at) VALUES(5,'{}',0)`)
	if _, err := w.p.DB.Exec(`INSERT INTO incidents(id,monitor_id,status,started_at,cause) VALUES(?,5,'down',?,'x')`, id, w.now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
}

func (w *world) close(id int64) {
	w.p.DB.Exec(`UPDATE incidents SET ended_at=? WHERE id=?`, w.now.UnixMilli(), id)
}

func (w *world) item(t *testing.T, a *Action) (state string) {
	t.Helper()
	if a.ReviewID == nil {
		t.Fatalf("no review item: %+v", a)
	}
	w.p.DB.QueryRow(`SELECT state FROM review_items WHERE id=?`, *a.ReviewID).Scan(&state)
	return state
}

// Nobody answered the proposal of an incident that closed: it ends with it, and
// the next incident of the app is decided anew.
func TestAProposalEndsWithItsIncident(t *testing.T) {
	for _, mode := range []string{"ask", "auto"} {
		w := incidentWorld(t)
		ctx := context.Background()
		w.set.Policies[pilotgate.RunbooksOnAlert] = "ask"
		w.open(t, 3)
		old := w.p.Submit(ctx, onIncident(pilotgate.RunbooksOnAlert, 3, "incident:3", restartApp))
		w.close(3)
		w.set.Policies[pilotgate.RunbooksOnAlert] = mode
		w.now = w.now.Add(7 * 24 * time.Hour)
		w.open(t, 9)
		asked := len(w.notified)
		d := w.p.Submit(ctx, onIncident(pilotgate.RunbooksOnAlert, 9, "incident:9", restartApp))
		if string(d.Mode) != mode || d.ID == old.ID || w.doer.called(restarted) != (mode == "auto") || mode == "ask" && len(w.notified) != asked+1 {
			t.Fatalf("%s: %+v, %d notices", mode, d, len(w.notified)-asked)
		}
		a := w.action(t, old.ID)
		if a.State != "skipped" || w.item(t, a) != "acked" {
			t.Fatalf("%s: the old one: %s, its item %s", mode, a.State, w.item(t, a))
		}
		var late review.AlreadyDecided
		if err := w.p.approve(ctx, old.ID, "alex"); !errors.As(err, &late) {
			t.Fatalf("approved late: %v", err)
		}
	}
}

// Proposals of incidents that closed before Farranest started.
func TestStartEndsDeadProposals(t *testing.T) {
	w := incidentWorld(t)
	ctx := context.Background()
	w.set.Policies[pilotgate.RunbooksOnAlert] = "ask"
	w.open(t, 3)
	w.open(t, 4)
	dead := w.p.Submit(ctx, onIncident(pilotgate.RunbooksOnAlert, 3, "incident:3", restartApp))
	alive := w.p.Submit(ctx, onIncident(pilotgate.RunbooksOnAlert, 4, "incident:4", runbookParams{RunbookID: "restart", Target: "1:db", ContainerID: "1:db"}))
	w.close(3)
	w.p.recoverInterrupted(ctx)
	if a := w.action(t, dead.ID); a.State != "skipped" || w.item(t, a) != "acked" {
		t.Fatalf("%s, its item %s", a.State, w.item(t, a))
	}
	if a := w.action(t, alive.ID); a.State != "awaiting" || w.item(t, a) != "open" {
		t.Fatalf("%s, its item %s", a.State, w.item(t, a))
	}
}

// The app recovered while the model was thinking, or between deciding and
// applying: nothing is done, whatever the action.
func TestAClosedIncidentIsLeftAlone(t *testing.T) {
	for action, in := range map[string]runbookParams{
		pilotgate.RunbooksOnAlert: restartApp,
		pilotgate.GuestsStart:     {Guest: "qemu/101"},
		pilotgate.UpdatesRevert:   {RunID: 7, ContainerID: "1:app"},
		pilotgate.MonitorsFix:     {Fix: &Fix{Target: "http://app.home.arpa", From: "200", To: "200,401"}},
	} {
		w := incidentWorld(t)
		ctx := context.Background()
		w.doer.resp["GET /api/v1/updates/1:app"] = `{"history":[{"id":7}]}`
		w.open(t, 3)
		d := w.p.Decide(ctx, onIncident(action, 3, "incident:3", in))
		w.close(3)
		w.p.run(ctx, d.ID)
		if a := w.action(t, d.ID); a.State != "skipped" {
			t.Fatalf("%s: %s", action, a.State)
		}
		if d := w.p.Submit(ctx, onIncident(action, 3, "incident:3/follow-up", in)); d.Mode != pilotgate.Never {
			t.Fatalf("%s: %+v", action, d)
		}
		for _, c := range w.doer.calls {
			if !strings.HasPrefix(c, "GET ") {
				t.Fatalf("%s: %s", action, c)
			}
		}
	}
}

// Somebody opened a window over the app, its container or its guest: the
// action waits, and goes on by itself when the window ends.
func TestAnActionWaitsForTheMaintenanceWindow(t *testing.T) {
	const started = "POST /api/v1/proxmox/guests/qemu/101/start"
	guest := runbookParams{Guest: "qemu/101"}
	db := runbookParams{RunbookID: "restart", Target: "1:db", ContainerID: "1:db"}
	for _, c := range []struct {
		name, action string
		in           runbookParams
		path, body   string // what says "maintenance"
		call         string
	}{
		{"the monitor", pilotgate.GuestsStart, guest, "GET /api/v1/monitors/5", `{"type":"pve","target":"qemu/101","status":"maintenance"}`, started},
		{"the guest", pilotgate.GuestsStart, guest, "GET /api/v1/monitors", `[{"id":8,"type":"pve","target":"qemu/101","status":"maintenance"}]`, started},
		{"the guest's machine", pilotgate.GuestsStart, guest, "GET /api/v1/monitors", `[{"id":8,"type":"machine","machineId":4,"status":"maintenance"}]`, started},
		{"the guest's node", pilotgate.GuestsStart, guest, "GET /api/v1/monitors", `[{"id":8,"type":"pve","target":"node/pve1","status":"maintenance"}]`, started},
		{"the container's machine", pilotgate.RunbooksOnAlert, db, "GET /api/v1/monitors", `[{"id":8,"type":"machine","machineId":1,"status":"maintenance"}]`, restarted},
		{"the container", pilotgate.RunbooksOnAlert, db, "GET /api/v1/monitors/6", `{"type":"docker","status":"maintenance"}`, restarted},
	} {
		for _, then := range []string{"goes on", "closed", "paused", "ask", "braked", "approved", "still on"} {
			w := incidentWorld(t)
			ctx := context.Background()
			w.doer.resp["GET /api/v1/containers"] = `[{"id":"1:db","machineId":1,"monitorId":6}]`
			w.doer.resp["GET /api/v1/proxmox"] = `{"guests":[{"ref":"qemu/101","node":"pve1","machineId":4}]}`
			w.doer.resp["GET /api/v1/monitors"] = `[]`
			w.doer.resp[c.path] = c.body
			w.open(t, 3)
			d := w.p.Submit(ctx, onIncident(c.action, 3, "incident:3", c.in))
			a := w.action(t, d.ID)
			if d.Mode != pilotgate.Ask || d.Note != maintenanceNote || a.State != "awaiting" || w.doer.called(c.call) {
				t.Fatalf("%s: %+v %s", c.name, d, a.State)
			}
			if then != "still on" && then != "approved" {
				w.doer.resp[c.path] = strings.Replace(c.body, "maintenance", "down", 1)
			}
			switch then {
			case "closed":
				w.close(3)
			case "paused":
				w.set.Paused = true
			case "ask":
				w.set.Policies[c.action] = "ask"
			case "braked":
				w.p.putState(ctx, "brake:agent:watchdog", w.now.Format(time.RFC3339))
			case "approved":
				if err := w.p.approve(ctx, d.ID, "alex"); err != nil {
					t.Fatal(err)
				}
			}
			w.p.settle(ctx)
			w.p.resume(ctx)
			acts := then == "goes on" || then == "approved"
			if w.doer.called(c.call) != acts {
				t.Fatalf("%s, %s: acted %v", c.name, then, !acts)
			}
			if a := w.action(t, d.ID); then == "goes on" && (a.State != "verifying" || a.Mode != "auto" || w.item(t, a) == "open") {
				t.Fatalf("%s, %s: %s %s, its item %s", c.name, then, a.State, a.Mode, w.item(t, a))
			}
		}
	}
}

// Inside a window every check is kept as "maintenance", the good ones too: it
// is not a failure of what was done.
func TestMaintenanceIsNotAFailure(t *testing.T) {
	const closed = `[{"id":3,"endedAt":"2026-11-28T10:01:00Z"}]`
	for _, c := range []struct{ name, seq, incidents, state string }{
		{"it closed inside", "mmmmmmmmmmmm", closed, "done"},
		{"still open inside", "mmmmmmmmmmmm", `[{"id":3}]`, "verifying"},
		{"it answers after", "mmmmmmmmmmmmuuuuuu", closed, "done"},
		{"the window has just ended", "mmmmmmmmmmmmd", `[{"id":3}]`, "verifying"},
		{"it fails after", "mmmmmmmmmmmmdddddddddddd", `[{"id":3}]`, "failed"},
	} {
		w := incidentWorld(t)
		ctx := context.Background()
		d := w.p.Submit(ctx, onIncident(pilotgate.RunbooksOnAlert, 3, "incident:3", restartApp))
		w.doer.resp["GET /api/v1/incidents?monitorId=5"] = c.incidents
		w.beat(w.now, c.seq)
		if strings.HasSuffix(c.seq, "m") {
			w.doer.resp["GET /api/v1/monitors/5"] = `{"type":"http","status":"maintenance"}`
		}
		w.p.verifyDue(ctx)
		if a := w.action(t, d.ID); a.State != c.state {
			t.Errorf("%s: %s, want %s", c.name, a.State, c.state)
		}
	}
	// Nor does it undo a correction right after making it.
	w := incidentWorld(t)
	w.doer.resp["GET /api/v1/monitors/5"] = `{"type":"http","target":"http://app.home.arpa","expectedStatus":"200"}`
	w.doer.resp["POST /api/v1/monitors/5/check"] = `{"status":"maintenance"}`
	d := w.p.Submit(context.Background(), onIncident(pilotgate.MonitorsFix, 3, "incident:3", runbookParams{Fix: &Fix{Target: "http://app.home.arpa", From: "200", To: "200,401"}}))
	if a := w.action(t, d.ID); a.State != "verifying" {
		t.Fatalf("the correction: %s %v", a.State, a.Result)
	}
}

// Farranest stops between the change of the monitor and its check.
func TestACorrectionCutShortCanBeUndone(t *testing.T) {
	w := incidentWorld(t)
	ctx := context.Background()
	d := w.p.Decide(ctx, onIncident(pilotgate.MonitorsFix, 3, "incident:3", runbookParams{Fix: &Fix{Target: "http://app.home.arpa", From: "200", To: "200,401"}}))
	w.doer.resp["GET /api/v1/monitors/5"] = patched
	w.p.recoverInterrupted(ctx)
	if a := w.action(t, d.ID); a.State != "failed" || !a.Undoable {
		t.Fatalf("%s, undoable %v", a.State, a.Undoable)
	}
	if err := w.p.undo(ctx, d.ID, "alex", false); err != nil || !w.doer.called("PATCH /api/v1/monitors/5") || w.action(t, d.ID).State != "undone" {
		t.Fatalf("undo: %v", err)
	}
}

// The version was changed by hand after the update: going back would go from a
// version nobody looked at.
func TestGoesBackOnlyFromWhatTheUpdateLeft(t *testing.T) {
	for now, ok := range map[string]bool{
		`"currentTag":"1.4.3","currentDigest":"sha256:b"`: true,
		`"currentTag":"1.4.3","currentDigest":""`:         true,
		`"currentTag":"1.5.0","currentDigest":"sha256:c"`: false,
		`"currentTag":"1.4.3","currentDigest":"sha256:c"`: false,
	} {
		w := incidentWorld(t)
		w.doer.resp["GET /api/v1/updates/1:app"] = `{` + now + `,"history":[{"id":7,"to":{"tag":"1.4.3","digest":"sha256:b"}}]}`
		w.doer.resp["POST /api/v1/updates/runs/7/revert"] = `{"id":9}`
		w.p.Submit(context.Background(), onIncident(pilotgate.UpdatesRevert, 3, "incident:3", runbookParams{RunID: 7, ContainerID: "1:app"}))
		if w.doer.called("POST /api/v1/updates/runs/7/revert") != ok {
			t.Errorf("%s: went back %v", now, !ok)
		}
	}
}

// What waited for a window goes on under the rules of any other: the hourly
// limit, by when it was done, and one action at a time on each thing.
func TestTheEndOfAWindowKeepsTheRules(t *testing.T) {
	const closed, ended = `{"type":"http","status":"maintenance"}`, `{"type":"http","status":"down"}`
	w := incidentWorld(t)
	ctx := context.Background()
	w.set.MaxPerHour = 2
	w.doer.resp["GET /api/v1/monitors/5"] = closed
	for id := int64(3); id < 8; id++ {
		w.open(t, id)
		c := fmt.Sprintf("1:app%d", id)
		w.p.Submit(ctx, onIncident(pilotgate.RunbooksOnAlert, id, fmt.Sprintf("incident:%d", id), runbookParams{RunbookID: "restart", Target: c, ContainerID: c}))
	}
	w.now = w.now.Add(2 * time.Hour)
	w.doer.resp["GET /api/v1/monitors/5"] = ended
	for hour, want := range []int{2, 4, 5} {
		w.p.resume(ctx)
		w.p.resume(ctx)
		done := 0
		for _, c := range w.doer.calls {
			if c == restarted {
				done++
			}
		}
		if done != want {
			t.Fatalf("hour %d: %d restarts, want %d", hour, done, want)
		}
		w.now = w.now.Add(61 * time.Minute)
	}

	w = incidentWorld(t)
	const back = "POST /api/v1/updates/runs/7/revert"
	w.doer.resp["GET /api/v1/updates/1:app"] = `{"history":[{"id":7}]}`
	w.doer.resp[back] = `{"id":9}`
	w.doer.resp["GET /api/v1/monitors/5"] = closed
	w.open(t, 3)
	w.open(t, 4)
	first := w.p.Submit(ctx, onIncident(pilotgate.RunbooksOnAlert, 3, "incident:3", restartApp))
	w.p.Submit(ctx, onIncident(pilotgate.UpdatesRevert, 4, "incident:4", runbookParams{RunID: 7, ContainerID: "1:app"}))
	w.doer.resp["GET /api/v1/monitors/5"] = ended
	w.p.resume(ctx)
	if !w.doer.called(restarted) || w.doer.called(back) {
		t.Fatal("both at once on one container")
	}
	w.p.DB.Exec(`UPDATE pilot_actions SET state='failed' WHERE id=?`, first.ID)
	if w.p.resume(ctx); !w.doer.called(back) {
		t.Fatal("the second one never went on")
	}
}

// A proposal two incidents asked for outlives the first that closes, and is
// about the other from then on; a correction is only of its own monitor.
func TestASharedProposalPassesOn(t *testing.T) {
	for _, c := range []struct {
		action string
		in     runbookParams
		state  string
	}{
		{pilotgate.RunbooksOnAlert, restartApp, "awaiting"},
		{pilotgate.MonitorsFix, runbookParams{Fix: &Fix{Target: "http://app.home.arpa", From: "200", To: "200,401"}}, "skipped"},
	} {
		w := incidentWorld(t)
		ctx := context.Background()
		w.set.Policies[c.action] = "ask"
		w.open(t, 3)
		w.p.DB.Exec(`INSERT INTO monitors(id,config,created_at) VALUES(6,'{}',0)`)
		w.p.DB.Exec(`INSERT INTO incidents(id,monitor_id,status,started_at,cause) VALUES(4,6,'down',0,'x')`)
		d := w.p.Submit(ctx, onIncident(c.action, 3, "incident:3", c.in))
		w.p.DB.Exec(`INSERT INTO incident_diagnoses(incident_id,kind,state,at,action_id) VALUES(3,'diagnosis','done',0,?),(4,'diagnosis','done',0,?)`, d.ID, d.ID)
		w.close(3)
		w.p.settle(ctx)
		a := w.action(t, d.ID)
		var in runbookParams
		if a.param(&in); a.State != c.state || c.state == "awaiting" && (in.IncidentID != 4 || in.MonitorID != 6 || in.ContainerID != "1:app") {
			t.Fatalf("%s: %s %+v", c.action, a.State, in)
		}
		w.close(4)
		w.p.settle(ctx)
		if a := w.action(t, d.ID); a.State != "skipped" {
			t.Fatalf("%s: both closed, and it is %s", c.action, a.State)
		}
	}
}

// A monitor that can't be run by hand has its time to answer after the window
// too.
func TestAPushMonitorAnswersAfterTheWindow(t *testing.T) {
	w := incidentWorld(t)
	ctx := context.Background()
	w.doer.resp["GET /api/v1/monitors/5"] = `{"type":"push","status":"down"}`
	d := w.p.Submit(ctx, onIncident(pilotgate.RunbooksOnAlert, 3, "incident:3", restartApp))
	for _, c := range []struct{ after, state string }{{"dd", "verifying"}, {"dddddddddddd", "failed"}} {
		w.beat(w.action(t, d.ID).CreatedAt, strings.Repeat("m", 40)+c.after)
		w.p.verifyDue(ctx)
		if a := w.action(t, d.ID); a.State != c.state {
			t.Fatalf("%s: %s", c.after, a.State)
		}
	}
}
