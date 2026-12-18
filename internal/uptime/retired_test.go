package uptime

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/dockerapi"
)

// newContainerPair is a container monitor and the HTTP check of its service,
// which depends on it, both up since 6 h ago.
func newContainerPair(t *testing.T, te *testEngine) (ctr, web int64) {
	t.Helper()
	ctx := context.Background()
	c, err := te.Create(ctx, Config{Name: "shop-web (container)", Type: "docker", Target: "shop-web", Retries: 3, Notify: true})
	if err != nil {
		t.Fatal(err)
	}
	w, err := te.Create(ctx, Config{Name: "Shop", Type: "http", Target: "http://host.docker.internal:8080", Retries: 3, Notify: true, ParentIDs: []int64{c.ID}})
	if err != nil {
		t.Fatal(err)
	}
	ok := Observation{At: time.Now().Add(-6 * time.Hour), Outcome: OutcomeOK, Message: "200"}
	te.Apply(c.ID, ok)
	te.Apply(w.ID, ok)
	return c.ID, w.ID
}

func refused() Observation {
	return Observation{At: time.Now(), Outcome: OutcomeFail, NetError: true, Message: "Connection refused"}
}

func TestStoppedContainerAlertsButRemovedOneRetires(t *testing.T) {
	te := newTestEngine(t)
	stopped, _ := newContainerPair(t, te)
	removed, web := newContainerPair(t, te)
	exited := ContainerObservation(inspect("exited", false, func(i *dockerapi.Inspect) { i.State.ExitCode = 137 }), nil, stopped, time.Now())

	for i := 0; i < 3; i++ {
		te.Apply(stopped, exited)
	}
	if v, _ := te.View(stopped); v.Status != StatusDown || len(te.sent.about(stopped)) != 1 {
		t.Fatalf("a stopped container is an outage and alerts: %s %+v", v.Status, te.sent.about(stopped))
	}

	// docker compose down: the HTTP check fails first, which has the
	// container checked at once; Docker no longer knows it.
	wake := make(chan struct{}, 1) // the test engine's own loop already exited
	te.Engine.mu.Lock()
	te.mons[removed].wake = wake
	te.Engine.mu.Unlock()
	te.Apply(web, refused())
	if len(wake) != 1 {
		t.Fatal("a failing check must have its container checked right away")
	}
	te.Apply(removed, ContainerGone(time.Now(), "in Docker"))
	for i := 0; i < 5; i++ {
		te.Apply(web, refused())
	}
	v, _ := te.View(removed)
	if v.Status != StatusRetired || !strings.Contains(v.LastMessage, "no longer exists") {
		t.Fatalf("a removed container is retired: %+v", v)
	}
	w, _ := te.View(web)
	if w.Status != StatusRetired || !strings.Contains(w.LastMessage, "shop-web (container)") {
		t.Fatalf("its HTTP check is retired with it: %+v", w)
	}
	if n := len(te.sent.about(removed)) + len(te.sent.about(web)); n != 0 {
		t.Fatalf("nothing to tell anyone: %+v %+v", te.sent.about(removed), te.sent.about(web))
	}
	if n := te.count(t, `SELECT count(*) FROM incidents WHERE monitor_id=?`, web) + te.count(t, `SELECT count(*) FROM incidents WHERE monitor_id=?`, removed); n != 0 {
		t.Fatalf("no incident either: %d", n)
	}
	if s := te.Summary(context.Background()); s.Retired != 2 || s.Down != 1 {
		t.Fatalf("summary: %+v", s)
	}
	if u := te.uptimes([]int64{removed})[removed].d1; u == nil || *u != 100 {
		t.Fatalf("retired time is not downtime: %v", u)
	}
}

// docker compose up -d after a pull: the container is removed and created
// again with the same name. Nothing to tell.
func TestRecreatedContainerComesBackQuietly(t *testing.T) {
	te := newTestEngine(t)
	ctr, web := newContainerPair(t, te)
	te.Apply(ctr, ContainerGone(time.Now(), "in Docker"))
	te.Apply(web, refused())
	ok := Observation{At: time.Now(), Outcome: OutcomeOK, Message: "200"}
	te.Apply(ctr, ok)
	te.Apply(web, ok)
	for _, id := range []int64{ctr, web} {
		if v, _ := te.View(id); v.Status != StatusUp {
			t.Fatalf("back up: %+v", v)
		}
	}
	if n := len(te.sent.about(ctr)) + len(te.sent.about(web)); n != 0 {
		t.Fatalf("no notice, not even a recovery: %+v %+v", te.sent.about(ctr), te.sent.about(web))
	}
	// Back, but broken: that is an outage again.
	for i := 0; i < 3; i++ {
		te.Apply(ctr, ContainerObservation(inspect("exited", false, nil), nil, ctr, time.Now()))
	}
	if v, _ := te.View(ctr); v.Status != StatusDown || len(te.sent.about(ctr)) != 1 {
		t.Fatalf("a container that comes back stopped alerts: %+v %+v", v, te.sent.about(ctr))
	}
}

// After an upgrade: a container removed hours ago was down, with an open
// incident and its children silenced. The first check retires it quietly and
// dates it from the first time it was seen missing.
func TestRemovedHoursAgoBeforeUpgrade(t *testing.T) {
	te := newTestEngine(t)
	ctr, web := newContainerPair(t, te)
	removedAt := time.Now().Add(-5 * time.Hour)
	for i := 0; i < 3; i++ { // what versions before StatusRetired made of a 404
		te.Apply(ctr, Observation{At: removedAt.Add(time.Duration(i) * 20 * time.Second), Outcome: OutcomeFail, Kind: "container_stopped", Message: "El contenedor no existe"}) // spanish:ok heartbeat text stored by older versions
	}
	for i := 0; i < 3; i++ {
		te.Apply(web, refused())
	}
	if v, _ := te.View(web); v.Status != StatusDown || v.SuppressedBy == nil {
		t.Fatalf("setup: the old version had it down under its container: %+v", v)
	}
	before := len(te.sent.about(ctr)) + len(te.sent.about(web))

	te.Apply(ctr, ContainerGone(time.Now(), "in Docker"))
	te.Apply(web, refused())

	v, _ := te.View(ctr)
	if v.Status != StatusRetired || v.StatusSince == nil || v.StatusSince.Sub(removedAt).Abs() > time.Second {
		t.Fatalf("retired since it was first seen missing (%s): %+v", removedAt, v)
	}
	if w, _ := te.View(web); w.Status != StatusRetired || w.SuppressedBy != nil {
		t.Fatalf("its child too: %+v", w)
	}
	if n := te.count(t, `SELECT count(*) FROM incidents WHERE monitor_id=? AND ended_at IS NULL`, ctr) + te.count(t, `SELECT count(*) FROM incidents WHERE monitor_id=? AND ended_at IS NULL`, web); n != 0 {
		t.Fatalf("the open incidents are closed: %d", n)
	}
	if after := len(te.sent.about(ctr)) + len(te.sent.about(web)); after != before {
		t.Fatalf("without a notice: %+v %+v", te.sent.about(ctr), te.sent.about(web))
	}

	// Never seen missing before: retired from now.
	fresh, _ := newContainerPair(t, te)
	now := time.Now()
	te.Apply(fresh, ContainerGone(now, "in Docker"))
	if v, _ := te.View(fresh); v.StatusSince == nil || !v.StatusSince.Equal(now) {
		t.Fatalf("since now: %+v", v.StatusSince)
	}
}

func TestStepGoneIsQuiet(t *testing.T) {
	p := Policy{Retries: 3, Interval: time.Minute, Notify: true}
	now := time.Now()
	s := State{Status: StatusDown, Notified: StatusDown, IncidentStart: now.Add(-time.Hour), Flapping: true, Transitions: []time.Time{now}}
	s, eff, next := Step(s, Observation{At: now, Outcome: OutcomeGone, Message: "The container no longer exists in Docker"}, p, Env{})
	if s.Status != StatusRetired || s.Flapping || next != time.Minute {
		t.Fatalf("%+v", s)
	}
	if len(eff) != 1 || eff[0].Kind != EffectCloseIncident {
		t.Fatalf("closes the incident and nothing else: %+v", eff)
	}
	s, eff, _ = Step(s, Observation{At: now.Add(time.Minute), Outcome: OutcomeGone}, p, Env{})
	if len(eff) != 0 || !s.Since.Equal(now) {
		t.Fatalf("still retired, same since: %+v %+v", s, eff)
	}
}
