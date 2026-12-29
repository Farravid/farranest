package pilot

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/review"
)

// A prepared approval applies what the person was told, once; if its resource
// changed meanwhile it expires and says so.
func TestPreparedApproval(t *testing.T) {
	const (
		cts   = "GET /api/v1/containers"
		units = "GET /api/v1/machines/1/units"
		task  = "GET /api/v1/tasks/7"
		pve   = "GET /api/v1/proxmox"
		app   = `[{"id":"1:app","image":"app:1","state":"running","startedAt":"T1","restartCount":2}]`
	)
	restart := onIncident(pilotgate.RunbooksOnAlert, 3, "incident:3", runbookParams{RunbookID: "restart", Target: "1:app"})
	unit := onIncident(pilotgate.RunbooksOnAlert, 3, "incident:3", runbookParams{MachineID: 1, Unit: "app.service"})
	remedy := onIncident(pilotgate.RunbooksOnAlert, 3, "incident:3", runbookParams{TaskID: 7})
	guest := onIncident(pilotgate.GuestsStart, 3, "incident:3", runbookParams{Guest: "qemu/101"})
	update := pilotgate.Request{Action: pilotgate.UpdatesPatch, Target: "update:1:app", Title: "Update app", Params: []byte(`{"containerId":"1:app","tag":"2"}`)}
	const (
		doRestart = "POST /api/v1/runbooks/restart/run"
		doUnit    = "POST /api/v1/machines/1/units/app.service/restart"
		doTask    = "POST /api/v1/tasks/7/run"
		doGuest   = "POST /api/v1/proxmox/guests/qemu/101/start"
		doUpdate  = "POST /api/v1/updates/1:app/apply"
	)
	for name, c := range map[string]struct {
		r            pilotgate.Request
		path, before string
		after, call  string
		applied      bool
	}{
		"as it was":            {restart, cts, app, app, doRestart, true},
		"still crashing":       {restart, cts, app, `[{"id":"1:app","image":"app:1","state":"restarting","startedAt":"T2","restartCount":5}]`, doRestart, true},
		"restarted by someone": {restart, cts, app, `[{"id":"1:app","image":"app:1","state":"running","startedAt":"T2","restartCount":0}]`, doRestart, false},
		"another image":        {restart, cts, app, `[{"id":"1:app","image":"app:2","state":"running","startedAt":"T1","restartCount":2}]`, doRestart, false},
		"stopped":              {restart, cts, app, `[{"id":"1:app","image":"app:1","state":"exited","startedAt":"T1","restartCount":2}]`, doRestart, false},
		"gone":                 {restart, cts, app, `[]`, doRestart, false},
		"update":               {update, cts, app, app, doUpdate, true},
		"update, restarted":    {update, cts, app, `[{"id":"1:app","image":"app:1","state":"running","startedAt":"T2","restartCount":0}]`, doUpdate, true},
		"update, stopped":      {update, cts, app, `[{"id":"1:app","image":"app:1","state":"exited","startedAt":"T1","restartCount":2}]`, doUpdate, false},
		"updated by hand":      {update, cts, app, `[{"id":"1:app","image":"app:3","state":"running","startedAt":"T1","restartCount":2}]`, doUpdate, false},
		"unit":                 {unit, units, `[{"name":"app.service","activeState":"failed","since":"T1"}]`, `[{"name":"app.service","activeState":"failed","since":"T1"}]`, doUnit, true},
		"unit started":         {unit, units, `[{"name":"app.service","activeState":"failed","since":"T1"}]`, `[{"name":"app.service","activeState":"active","since":"T2"}]`, doUnit, false},
		"task":                 {remedy, task, `{"version":4,"enabled":true}`, `{"version":4,"enabled":true}`, doTask, true},
		"task edited":          {remedy, task, `{"version":4,"enabled":true}`, `{"version":5,"enabled":true}`, doTask, false},
		"guest":                {guest, pve, `{"guests":[{"ref":"qemu/101","node":"pve","status":"stopped"}]}`, `{"guests":[{"ref":"qemu/101","node":"pve","status":"stopped"}]}`, doGuest, true},
		"guest started":        {guest, pve, `{"guests":[{"ref":"qemu/101","node":"pve","status":"stopped"}]}`, `{"guests":[{"ref":"qemu/101","node":"pve","status":"running"}]}`, doGuest, false},
	} {
		w := incidentWorld(t)
		ctx := context.Background()
		w.set.Policies[c.r.Action] = "ask"
		w.doer.resp[c.path] = c.before
		d := w.p.Decide(ctx, c.r)
		w.doer.resp[c.path] = c.after
		rid := *w.action(t, d.ID).ReviewID
		// Two taps at once.
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i := range errs {
			wg.Go(func() { _, errs[i] = w.p.Review.Decide(ctx, rid, "approve", "sam") })
		}
		wg.Wait()
		calls := 0
		for _, x := range w.doer.calls {
			if x == c.call {
				calls++
			}
		}
		a := w.action(t, d.ID)
		if c.applied {
			if calls != 1 || (errs[0] == nil) == (errs[1] == nil) {
				t.Errorf("%s: applied %d times, %v, %v", name, calls, errs, w.doer.calls)
			}
			continue
		}
		if calls != 0 || a.State != "skipped" || a.Result == nil || *a.Result != ErrChanged.Error() || !errors.Is(errs[0], review.ErrDecided) || !errors.Is(errs[1], review.ErrDecided) {
			t.Errorf("%s: %d calls, %+v, %v", name, calls, a, errs)
		}
	}
}

// If it can't be read when somebody approves, nothing is done and it waits.
func TestPreparedApprovalThatCannotBeChecked(t *testing.T) {
	w := incidentWorld(t)
	ctx := context.Background()
	w.set.Policies[pilotgate.RunbooksOnAlert] = "ask"
	w.doer.resp["GET /api/v1/containers"] = `[{"id":"1:app","image":"app:1","state":"running"}]`
	d := w.p.Decide(ctx, onIncident(pilotgate.RunbooksOnAlert, 3, "incident:3", runbookParams{RunbookID: "restart", Target: "1:app"}))
	rid := *w.action(t, d.ID).ReviewID
	w.doer.fail["GET /api/v1/containers"] = 503
	if _, err := w.p.Review.Decide(ctx, rid, "approve", "sam"); err == nil || !strings.Contains(err.Error(), "could not check") || w.action(t, d.ID).State != "awaiting" {
		t.Fatalf("%v %+v", err, w.action(t, d.ID))
	}
	delete(w.doer.fail, "GET /api/v1/containers")
	if _, err := w.p.Review.Decide(ctx, rid, "approve", "sam"); err != nil || w.action(t, d.ID).State != "verifying" {
		t.Fatalf("%v %+v", err, w.action(t, d.ID))
	}
}

// If it could not be read when it was prepared, nobody knows what the person was
// told: the first yes reads it and asks again, and the second is for that.
func TestPreparedApprovalThatWasNotRead(t *testing.T) {
	const (
		cts  = "GET /api/v1/containers"
		app  = `[{"id":"1:app","image":"app:1","state":"running","startedAt":"T1"}]`
		call = "POST /api/v1/runbooks/restart/run"
	)
	for _, held := range []bool{false, true} { // by Decide, or by a window that made it wait
		for after, state := range map[string]string{
			app: "verifying",
			`[{"id":"1:app","image":"app:1","state":"running","startedAt":"T2"}]`: "skipped",
		} {
			w := incidentWorld(t)
			ctx := context.Background()
			w.doer.resp[cts] = app
			r := onIncident(pilotgate.RunbooksOnAlert, 3, "incident:3", runbookParams{RunbookID: "restart", Target: "1:app"})
			w.set.Policies[r.Action] = "ask"
			if held {
				w.set.Policies[r.Action] = "auto"
			}
			w.doer.fail[cts] = 503
			id := w.p.Decide(ctx, r).ID
			if held {
				a, _ := w.p.get(ctx, id)
				w.p.wait(ctx, a, "")
			}
			rid := *w.action(t, id).ReviewID
			approve := func() error { _, err := w.p.Review.Decide(ctx, rid, "approve", "sam"); return err }

			if err := approve(); err == nil || w.action(t, id).State != "awaiting" {
				t.Fatalf("still unread: %v %+v", err, w.action(t, id))
			}
			delete(w.doer.fail, cts)
			if err := approve(); !errors.As(err, new(NotNow)) || w.action(t, id).State != "awaiting" || w.doer.called(call) {
				t.Fatalf("first yes: %v %+v", err, w.action(t, id))
			}
			w.doer.resp[cts] = after
			approve()
			if a := w.action(t, id); a.State != state || w.doer.called(call) != (state == "verifying") {
				t.Errorf("second yes: %+v, want %s", a, state)
			}
		}
	}
}
