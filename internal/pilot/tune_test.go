package pilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/review"
)

// tuneDoer holds one monitor's threshold, so a person can change it by hand.
type tuneDoer struct {
	fakeDoer
	above   float64
	patches int
}

func (d *tuneDoer) Do(ctx context.Context, c caller.Caller, method, path string, body any, h map[string]string) (int, json.RawMessage, error) {
	switch method + " " + path {
	case "GET /api/v1/monitors/5":
		return 200, json.RawMessage(fmt.Sprintf(`{"id":5,"above":%g}`, d.above)), nil
	case "PATCH /api/v1/monitors/5":
		b, _ := json.Marshal(body)
		var in struct{ Above float64 }
		json.Unmarshal(b, &in)
		d.above, d.patches = in.Above, d.patches+1
		return 200, json.RawMessage(`{}`), nil
	}
	return d.fakeDoer.Do(ctx, c, method, path, body, h)
}

func tuneWorld(t *testing.T, mode string) (*world, *tuneDoer, pilotgate.Decision) {
	w := newWorld(t)
	d := &tuneDoer{fakeDoer: fakeDoer{fail: map[string]int{}}, above: 80}
	w.p.Doer = d
	w.set.Policies[pilotgate.ThresholdsTune] = mode
	b, _ := json.Marshal(tuneParams{MonitorID: 5, Name: "disk", Tune: Tune{Field: "above", From: 80, To: 85}})
	dec := w.p.Submit(context.Background(), pilotgate.Request{Action: pilotgate.ThresholdsTune, Target: "monitor:5", Title: "Tune", Reason: "noisy", Params: b})
	return w, d, dec
}

// Two false alarms make the pilot undo its change, but not over the value a
// person set since.
func TestTuneUndoLeavesAPersonsThreshold(t *testing.T) {
	for _, c := range []struct {
		name     string
		set      float64
		want     float64
		state    string
		resultIn string
	}{
		{"untouched", 85, 80, "undone", "false alarms"},
		{"changed by hand", 95, 95, "done", "the threshold is no longer the one I set (it is 95), so I left it as it is"},
		{"put back by hand", 80, 80, "done", "the threshold is no longer the one I set (it is 80), so I left it as it is"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, d, dec := tuneWorld(t, "auto")
			ctx := context.Background()
			if d.above != 85 {
				t.Fatalf("not applied: %g", d.above)
			}
			d.above = c.set
			alarm := func(at time.Time) string {
				return fmt.Sprintf(`{"monitorId":5,"startedAt":%q,"endedAt":%q}`, at.Format(time.RFC3339), at.Add(time.Minute).Format(time.RFC3339))
			}
			d.resp = map[string]string{"GET /api/v1/incidents?monitorId=5": "[" + alarm(w.now.Add(time.Hour)) + "," + alarm(w.now.Add(2*time.Hour)) + "]"}
			w.now = w.now.Add(25 * time.Hour)
			w.p.verifyOne(ctx, dec.ID)
			a, _ := w.p.get(ctx, dec.ID)
			result := ""
			if a.Result != nil {
				result = *a.Result
			}
			if d.above != c.want || a.State != c.state || !strings.Contains(result, c.resultIn) {
				t.Fatalf("threshold %g, state %s, result %q", d.above, a.State, result)
			}
		})
	}
}

// Undo by hand does not write over a later value either.
func TestTuneUndoByHand(t *testing.T) {
	w, d, dec := tuneWorld(t, "auto")
	d.above = 95
	err := w.p.undo(context.Background(), dec.ID, "sam", false)
	if err == nil || d.above != 95 {
		t.Fatalf("threshold %g, %v", d.above, err)
	}
}

// Approving late writes nothing over a threshold changed since the proposal.
func TestTuneApproveAfterAChange(t *testing.T) {
	w, d, dec := tuneWorld(t, "ask")
	ctx := context.Background()
	d.above = 95
	_, err := w.p.Review.Decide(ctx, *w.action(t, dec.ID).ReviewID, "approve", "sam")
	a, _ := w.p.get(ctx, dec.ID)
	if d.patches != 0 || d.above != 95 || a.State != "skipped" || a.Result == nil || *a.Result != ErrChanged.Error() || !errors.Is(err, review.ErrDecided) {
		t.Fatalf("threshold %g, state %s %v, %v", d.above, a.State, a.Result, err)
	}
}
