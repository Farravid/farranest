package pilot

import (
	"context"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/pilotgate"
)

// mark marks the container 1:app, on machine 1, as hands off.
func (w *world) mark(t *testing.T) {
	t.Helper()
	w.p.HandsOff = &handsoff.Marks{DB: w.p.DB, Containers: func() []handsoff.Container {
		return []handsoff.Container{{ID: "1:app", MachineID: 1, Name: "app", ServiceID: 1}, {ID: "1:free", MachineID: 1, Name: "free"}}
	}}
	if err := w.p.HandsOff.Set(context.Background(), "container", "1:app", "sam"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.DB.Exec(`INSERT INTO tasks(id,machine_id,name,def,version,updated_by,updated_at) VALUES(7,1,'clean','{}',1,'sam',0)`); err != nil {
		t.Fatal(err)
	}
}

// On automatic, whatever would change a marked resource waits for a person:
// the watchdog's restart, a remedy task and an automatic update alike.
func TestHandsOffAsks(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		r    pilotgate.Request
		want pilotgate.Mode
	}{
		"watchdog": {onIncident(pilotgate.RunbooksOnAlert, 3, "incident:3", runbookParams{RunbookID: "restart", Target: "1:app"}), pilotgate.Ask},
		"remedy":   {onIncident(pilotgate.RunbooksOnAlert, 3, "incident:3", runbookParams{TaskID: 7}), pilotgate.Ask},
		"unit":     {onIncident(pilotgate.RunbooksOnAlert, 3, "incident:3", runbookParams{MachineID: 1, Unit: "app.service"}), pilotgate.Ask},
		"update":   {pilotgate.Request{Action: pilotgate.UpdatesPatch, Target: "update:1:app", Title: "Update app"}, pilotgate.Ask},
		"another":  {pilotgate.Request{Action: pilotgate.UpdatesPatch, Target: "update:1:free", Title: "Update free"}, pilotgate.Auto},
	} {
		w := incidentWorld(t)
		w.set.Policies[pilotgate.UpdatesPatch] = "auto"
		w.mark(t)
		d := w.p.Decide(ctx, c.r)
		if d.Mode != c.want {
			t.Errorf("%s: %+v", name, d)
			continue
		}
		if a := w.action(t, d.ID); c.want == pilotgate.Ask && (a.Note == nil || !strings.Contains(*a.Note, "hands off")) {
			t.Errorf("%s does not say why it asks: %+v", name, a)
		}
	}
}

// Marked between deciding and acting, it waits too, and a person's yes does it.
func TestHandsOffBetweenDecidingAndActing(t *testing.T) {
	w := incidentWorld(t)
	ctx := context.Background()
	w.doer.resp["GET /api/v1/containers"] = `[{"id":"1:app","image":"app:1","state":"running"}]`
	d := w.p.Decide(ctx, onIncident(pilotgate.RunbooksOnAlert, 3, "incident:3", runbookParams{RunbookID: "restart", Target: "1:app"}))
	w.mark(t)
	run := "POST /api/v1/runbooks/restart/run"
	if err := w.p.run(ctx, d.ID); err != nil || w.action(t, d.ID).State != "awaiting" || w.doer.called(run) {
		t.Fatalf("%v %v", w.action(t, d.ID), w.doer.calls)
	}
	if err := w.p.approve(ctx, d.ID, "sam"); err != nil || !w.doer.called(run) {
		t.Fatalf("approved: %v %v", err, w.doer.calls)
	}
}

func TestHandsOffIsNotPurgedNorRestored(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.archivedService(t, 1, "media/app")
	w.doer.resp = map[string]string{"GET " + allMonitors: `[]`, "GET /api/v1/containers": `[{"id":"1:app","name":"app","composeProject":"media","composeService":"app"}]`}
	w.p.DB.Exec(`UPDATE pilot_actions SET params=? WHERE target='service:1'`, `{"serviceId":1,"name":"App","ref":"media/app"}`)
	w.set.Policies[pilotgate.MonitorsArchive] = "auto"
	w.p.HandsOff = &handsoff.Marks{DB: w.p.DB}
	if err := w.p.HandsOff.Set(ctx, "service", "1", "sam"); err != nil {
		t.Fatal(err)
	}
	w.p.purgeArchived(ctx)
	w.p.RestoreReturned(ctx)
	if w.doer.called("DELETE /api/v1/services/1") || w.doer.called("POST /api/v1/services/1/unarchive") {
		t.Fatal(w.doer.calls)
	}
	w.p.HandsOff.Remove(ctx, "service", "1")
	w.p.RestoreReturned(ctx)
	if !w.doer.called("POST /api/v1/services/1/unarchive") {
		t.Fatalf("without the mark it comes back: %v", w.doer.calls)
	}
}
