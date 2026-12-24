package pilot

import (
	"context"
	"testing"

	"github.com/farravid/farranest/internal/pilotgate"
)

// A "no" to a restart is for its incident or its finding only.
func TestANoIsForItsFindingOnly(t *testing.T) {
	w := incidentWorld(t)
	ctx := context.Background()
	w.set.Policies[pilotgate.RunbooksOnAlert] = "ask"
	w.finding(t, 1)
	first := w.p.Submit(ctx, onFinding(1, 5))
	if _, err := w.p.DB.Exec(`UPDATE pilot_actions SET state='rejected', note='Rejected by alex' WHERE id=? AND state='awaiting'`, first.ID); err != nil {
		t.Fatal(err)
	}
	if !pilotgate.Refused(ctx, w.p.DB, onFinding(1, 5)) {
		t.Fatalf("the no does not hold for its own finding: %+v", first)
	}
	w.p.DB.Exec(`UPDATE house_findings SET ended_at=1 WHERE id=1`)
	w.finding(t, 2)
	if pilotgate.Refused(ctx, w.p.DB, onFinding(2, 5)) {
		t.Error("another finding, another day: refused because of the first one")
	}
}
