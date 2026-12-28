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

func TestSameState(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	date := func() *time.Time { d := at; return &d }
	base := func() State {
		return State{Status: "down", Since: at, FailCount: 1, CertExpiresAt: date(), CertIssuedAt: date(), DomainExpires: date()}
	}
	later := at.Add(time.Hour)
	for name, c := range map[string]struct {
		change func(*State)
		same   bool
	}{
		"nothing":         {func(*State) {}, true},
		"another failure": {func(s *State) { s.FailCount = 2 }, true},
		"latest check":    {func(s *State) { s.LastCheck, s.LastMessage, s.LatencyMs = later, "x", new(float64) }, true},
		"status":          {func(s *State) { s.Status = "up" }, false},
		"since":           {func(s *State) { s.Since = later }, false},
		"no failures":     {func(s *State) { s.FailCount = 0 }, false},
		"flapping":        {func(s *State) { s.Flapping = true }, false},
		"suppressed":      {func(s *State) { s.SuppressedBy = 7 }, false},
		"maintenance":     {func(s *State) { s.InMaintenance = true }, false},
		"cert expiry":     {func(s *State) { s.CertExpiresAt = &later }, false},
		"cert issue":      {func(s *State) { s.CertIssuedAt = &later }, false},
		"domain":          {func(s *State) { s.DomainExpires = &later }, false},
		"no domain date":  {func(s *State) { s.DomainExpires = nil }, false},
	} {
		b := base()
		c.change(&b)
		if got := sameState(base(), b); got != c.same {
			t.Errorf("%s: same = %v, want %v", name, got, c.same)
		}
	}
}
