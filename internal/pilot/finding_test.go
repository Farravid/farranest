package pilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/review"
)

func (w *world) finding(t *testing.T, id int64) {
	t.Helper()
	if _, err := w.p.DB.Exec(`INSERT INTO house_findings(id,kind,resource,name,level,title,detail,first_seen,last_seen) VALUES(?,'restarts',?,'app',1,'x','x',0,0)`,
		id, fmt.Sprintf("container:%d", id)); err != nil {
		t.Fatal(err)
	}
}

func onFinding(id, monitor int64) pilotgate.Request {
	in := restartApp
	in.FindingID, in.MonitorID = id, monitor
	b, _ := json.Marshal(in)
	return pilotgate.Request{Action: pilotgate.RunbooksOnAlert, Target: fmt.Sprintf("finding:%d", id), Title: "Restart app", Source: "agent:review", Params: b, Escalate: true}
}

// What the house review asks for has no alert to close: the app's monitor must
// keep passing, and without one the next review says.
func TestActionOnAFinding(t *testing.T) {
	for _, c := range []struct {
		name, beats   string
		monitor       int64
		state, result string
	}{
		{"it answers", "uuuuuu", 5, "done", "keeps answering"},
		{"it broke", "uudddddddddd", 5, "failed", "does not pass since"},
		{"no monitor", "", 0, "done", "next house review"},
	} {
		w := incidentWorld(t)
		ctx := context.Background()
		w.finding(t, 1)
		d := w.p.Submit(ctx, onFinding(1, c.monitor))
		if d.Mode != pilotgate.Auto || !w.doer.called(restarted) {
			t.Fatalf("%s: not done: %+v", c.name, d)
		}
		w.beat(w.now, c.beats)
		w.now = w.now.Add(time.Minute)
		w.p.verifyDue(ctx)
		if a := w.action(t, d.ID); a.State != c.state || a.Result == nil || !strings.Contains(*a.Result, c.result) {
			t.Fatalf("%s: %+v", c.name, a)
		}
	}
}

// A proposal ends with its finding, whether it went away or a person said they
// know, and one that comes late is not done.
func TestAProposalEndsWithItsFinding(t *testing.T) {
	for _, over := range []string{"ended_at", "known_at"} {
		w := incidentWorld(t)
		ctx := context.Background()
		w.set.Policies[pilotgate.RunbooksOnAlert] = "ask"
		w.finding(t, 1)
		w.finding(t, 2)
		dead, alive := w.p.Submit(ctx, onFinding(1, 5)), onFinding(2, 5)
		alive.Params = json.RawMessage(strings.ReplaceAll(string(alive.Params), "1:app", "1:db"))
		kept := w.p.Submit(ctx, alive)
		w.p.DB.Exec(`UPDATE house_findings SET ` + over + `=1 WHERE id=1`)
		w.p.settle(ctx)
		if a := w.action(t, dead.ID); a.State != "skipped" || w.item(t, a) != "acked" {
			t.Fatalf("%s: %s, its item %s", over, a.State, w.item(t, a))
		}
		if a := w.action(t, kept.ID); a.State != "awaiting" {
			t.Fatalf("%s: the other one: %s", over, a.State)
		}
		var late review.AlreadyDecided
		if err := w.p.approve(ctx, dead.ID, "alex"); !errors.As(err, &late) {
			t.Fatalf("%s: approved late: %v", over, err)
		}
		w.set.Policies[pilotgate.RunbooksOnAlert] = "auto"
		w.p.Submit(ctx, onFinding(1, 5))
		if w.doer.called(restarted) {
			t.Fatalf("%s: restarted for a finding that is over", over)
		}
	}
}
