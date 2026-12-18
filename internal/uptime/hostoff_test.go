package uptime

import (
	"context"
	"strings"
	"testing"
	"time"
)

// newMachinePair is a machine monitor and the HTTP check of a service the
// proxy sends to that machine (llm → orion), both up since 6 h ago. power is
// what HostPower answers for the machine.
func newMachinePair(t *testing.T, te *testEngine, power *string) (machine, web int64) {
	t.Helper()
	ctx := context.Background()
	m, err := te.Create(ctx, Config{Name: "orion", Type: "machine", Target: "3", MachineID: 3, Retries: 3, Notify: true, System: true})
	if err != nil {
		t.Fatal(err)
	}
	w, err := te.Create(ctx, Config{Name: "Llm", Type: "http", Target: "https://llm.home.arpa", Retries: 3, Notify: true, ParentIDs: []int64{m.ID}})
	if err != nil {
		t.Fatal(err)
	}
	te.HostPower = func(id int64) string {
		if id == 3 {
			return *power
		}
		return ""
	}
	ok := Observation{At: time.Now().Add(-6 * time.Hour), Outcome: OutcomeOK, Message: "200"}
	te.Apply(m.ID, ok)
	te.Apply(w.ID, ok)
	return m.ID, w.ID
}

func badGateway() Observation {
	return Observation{At: time.Now(), Outcome: OutcomeFail, Message: "Responde 502 (Bad Gateway); se esperaba 200-499"}
}

// orion shuts down: llama-server stops before the agent's silence makes the
// machine off. The check waits for the machine, then is off with it: no
// notice, no incident, no downtime. Switched on again, it is checked as usual.
func TestServiceOnSwitchedOffMachineIsOff(t *testing.T) {
	te := newTestEngine(t)
	power := ""
	machine, web := newMachinePair(t, te, &power)

	power = "quiet"
	for i := 0; i < 5; i++ {
		te.Apply(web, badGateway())
	}
	if v, _ := te.View(web); v.Status != StatusUp {
		t.Fatalf("while the agent is late, the check waits for the machine: %+v", v)
	}

	power = "off"
	te.Apply(web, badGateway())
	v, _ := te.View(web)
	if v.Status != StatusOff || !strings.Contains(v.LastMessage, "'orion' is switched off") {
		t.Fatalf("off with its machine: %+v", v)
	}
	if n := len(te.sent.about(web)) + len(te.sent.about(machine)); n != 0 {
		t.Fatalf("nothing to tell anyone: %+v", te.sent.about(web))
	}
	if n := te.count(t, `SELECT count(*) FROM incidents WHERE monitor_id=?`, web); n != 0 {
		t.Fatalf("no incident: %d", n)
	}
	if s := te.Summary(context.Background()); s.Off != 1 || s.Down != 0 {
		t.Fatalf("summary: %+v", s)
	}
	// Off time is not downtime (only up/degraded/down heartbeats count; the
	// retries while it waited are stored as failures, like any retry).
	if n := te.count(t, `SELECT count(*) FROM heartbeats WHERE monitor_id=? AND status='off'`, web); n != 1 {
		t.Fatalf("the check while off is stored as off: %d", n)
	}

	power = ""
	te.Apply(web, Observation{At: time.Now(), Outcome: OutcomeOK, Message: "200"})
	if v, _ := te.View(web); v.Status != StatusUp || len(te.sent.about(web)) != 0 {
		t.Fatalf("back on: up, without a recovery notice: %+v %+v", v, te.sent.about(web))
	}
	for i := 0; i < 3; i++ {
		te.Apply(web, badGateway())
	}
	if v, _ := te.View(web); v.Status != StatusDown || len(te.sent.about(web)) != 1 {
		t.Fatalf("on and failing is an outage: %+v %+v", v, te.sent.about(web))
	}
}

// Confirmed down before the machine counted as off (as with versions without
// this rule): the first check once it is off closes the incident quietly.
func TestDownServiceTurnsOffWithItsMachine(t *testing.T) {
	te := newTestEngine(t)
	power := ""
	_, web := newMachinePair(t, te, &power)
	for i := 0; i < 3; i++ {
		te.Apply(web, badGateway())
	}
	before := len(te.sent.about(web))

	power = "off"
	te.Apply(web, badGateway())
	if v, _ := te.View(web); v.Status != StatusOff {
		t.Fatalf("off: %+v", v)
	}
	if n := te.count(t, `SELECT count(*) FROM incidents WHERE monitor_id=? AND ended_at IS NULL`, web); n != 0 {
		t.Fatalf("its incident is closed: %d", n)
	}
	if len(te.sent.about(web)) != before {
		t.Fatalf("without a notice: %+v", te.sent.about(web))
	}
}
