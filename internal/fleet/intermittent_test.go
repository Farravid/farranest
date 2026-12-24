package fleet

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/notify"
)

type sent struct{ titles []string }

func (s *sent) Send(n notify.Notification) { s.titles = append(s.titles, n.Title) }

// Deciding that a silent machine is off now and then is not the machine answering.
func TestMarkingADownMachineIntermittentSaysNothing(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	told := &sent{}
	f.Engine.Notifier = told
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "nas", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "a", LastSeen: c.now().Add(-10 * time.Minute)})
	mon := f.ms[id].monitorID
	check := func() {
		cfg, _, _ := f.Engine.Snapshot(mon)
		f.Engine.Apply(mon, f.probeMachine(cfg))
	}
	for range 10 {
		check()
		c.add(time.Minute)
	}
	if !slices.Equal(told.titles, []string{"Not responding: nas"}) {
		t.Fatalf("setup: %v", told.titles)
	}
	power := "intermittent"
	if _, _, err := f.Patch(ctx, id, nil, &power); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		check()
		c.add(time.Minute)
	}
	v, _ := f.Engine.View(mon)
	var open int
	f.DB.QueryRow(`SELECT count(*) FROM incidents WHERE monitor_id=? AND ended_at IS NULL`, mon).Scan(&open)
	if len(told.titles) != 1 || v.Status.Bad() || open != 0 {
		t.Errorf("status %s, %d incidents open, told %v", v.Status, open, told.titles)
	}
}
