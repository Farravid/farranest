package uptime

import (
	"encoding/json"
	"testing"
	"time"
)

// The web UI refetches its lists after a check unless the event says the check changed nothing.
func TestCheckSaysWhetherItChangedAnything(t *testing.T) {
	te := newTestEngine(t)
	id := te.create(t, "x")
	ch, cancel := te.Hub.Subscribe()
	defer cancel()
	at := time.Now()
	check := func(o Outcome) bool {
		t.Helper()
		at = at.Add(time.Minute)
		te.Apply(id, Observation{At: at, Outcome: o})
		for {
			select {
			case ev := <-ch:
				var v struct{ Same bool }
				if ev.Type == "monitor" {
					if err := json.Unmarshal(ev.Data, &v); err != nil {
						t.Fatal(err)
					}
					return v.Same
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the check published nothing")
			}
		}
	}
	for i, c := range []struct {
		outcome Outcome
		same    bool
	}{{OutcomeOK, false}, {OutcomeOK, true}, {OutcomeFail, false}, {OutcomeOK, false}, {OutcomeOK, true}} {
		if got := check(c.outcome); got != c.same {
			t.Fatalf("check %d (%v): same = %v, want %v", i, c.outcome, got, c.same)
		}
	}
	te.mu.Lock()
	te.mons[id].cfg.Type = "push"
	te.mu.Unlock()
	if check(OutcomeOK) {
		t.Fatal("a push monitor's check has to refresh the jobs that report to it")
	}
}
