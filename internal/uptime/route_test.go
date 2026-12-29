package uptime

import (
	"testing"
	"time"

	"github.com/farravid/farranest/internal/notify"
)

// A channel that only takes critical notices gets the outage and its
// recovery, even when the monitor was degraded just before it recovered.
func TestRecoveryFollowsTheSeverityNotified(t *testing.T) {
	te := newTestEngine(t)
	id := te.create(t, "db")
	at := time.Now().Add(-time.Hour)
	apply := func(o Outcome) {
		at = at.Add(time.Minute)
		te.Apply(id, Observation{At: at, Outcome: o, Message: "x"})
	}
	apply(OutcomeOK)
	for range 3 {
		apply(OutcomeFail)
	}
	for range 3 {
		apply(OutcomeDegraded)
	}
	apply(OutcomeOK)
	var critical []string
	for _, n := range te.sent.about(id) {
		if n.Passes("critical") {
			critical = append(critical, n.Kind)
		}
	}
	if len(critical) != 2 || critical[0] != "down" || critical[1] != "recovered" {
		t.Fatalf("a critical-only channel got %v (all: %v)", critical, kinds(te.sent.about(id)))
	}
}

// A child that stayed down after its parent came back is announced in the
// grouped "still down" notice; its recovery follows it to the same channels.
func TestRecoveryAfterStillDownNotice(t *testing.T) {
	te := newTestEngine(t)
	parent := te.create(t, "router")
	child := te.create(t, "web", parent)
	at := time.Now().Add(-time.Hour)
	apply := func(id int64, o Outcome) {
		at = at.Add(time.Minute)
		te.Apply(id, Observation{At: at, Outcome: o, Message: "x"})
	}
	apply(parent, OutcomeOK)
	apply(child, OutcomeOK)
	for range 3 {
		apply(parent, OutcomeFail)
	}
	for range 3 {
		apply(child, OutcomeFail)
	}
	apply(parent, OutcomeOK)
	apply(child, OutcomeFail)
	te.announceReleased(at.Add(releaseWait))
	apply(child, OutcomeOK)
	var rec *notify.Notification
	for _, n := range te.sent.about(child) {
		if n.Kind == "recovered" {
			rec = &n
		}
	}
	if rec == nil || !rec.Passes("critical") {
		t.Fatalf("child recovery %+v; all parent notices %v, child %v", rec, kinds(te.sent.about(parent)), kinds(te.sent.about(child)))
	}
}

func kinds(ns []notify.Notification) []string {
	var out []string
	for _, n := range ns {
		out = append(out, n.Kind+"/"+string(n.Severity)+"/"+string(n.RouteSeverity))
	}
	return out
}

// "Stayed down" is critical: it reaches a critical-only channel, while
// "Stable again" goes to the warning channels that heard of the flapping.
func TestStableNoticeRoutes(t *testing.T) {
	te := newTestEngine(t)
	r := &runner{cfg: Config{ID: 1, Name: "db", Type: "http"}}
	if n := te.message(r, Effect{Notify: NotifyStable, Status: StatusDown}); !n.Passes("critical") {
		t.Errorf("stayed down does not reach a critical-only channel: %+v", n)
	}
	n := te.message(r, Effect{Notify: NotifyStable, Status: StatusUp})
	if n.Passes("critical") || !n.Passes("warning") {
		t.Errorf("stable again routes as %q", n.Effective())
	}
}
