package uptime

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

func pol() Policy {
	return Policy{Retries: 3, Interval: time.Minute, RetryInterval: 10 * time.Second, FlapThreshold: 6, FlapWindow: 30 * time.Minute, Notify: true}
}

func ok(at time.Time) Observation { return Observation{At: at, Outcome: OutcomeOK, Message: "200"} }
func fail(at time.Time) Observation {
	return Observation{At: at, Outcome: OutcomeFail, Message: "timeout"}
}

type run struct {
	t     *testing.T
	s     State
	p     Policy
	env   Env
	now   time.Time
	notes []NotifyKind
	effs  []Effect
	next  time.Duration
}

func newRun(t *testing.T) *run {
	r := &run{t: t, s: NewState(), p: pol(), now: t0}
	r.feed(OutcomeOK) // known-good starting point
	r.notes, r.effs = nil, nil
	return r
}

func (r *run) feed(out Outcome) *run {
	r.now = r.now.Add(10 * time.Second)
	var eff []Effect
	r.s, eff, r.next = Step(r.s, Observation{At: r.now, Outcome: out, Message: string(out)}, r.p, r.env)
	r.effs = append(r.effs, eff...)
	for _, e := range eff {
		if e.Kind == EffectNotify {
			r.notes = append(r.notes, e.Notify)
		}
	}
	return r
}

func (r *run) wantStatus(s Status) {
	r.t.Helper()
	if r.s.Status != s {
		r.t.Fatalf("status = %s, want %s", r.s.Status, s)
	}
}

func (r *run) wantNotes(want ...NotifyKind) {
	r.t.Helper()
	if len(r.notes) != len(want) {
		r.t.Fatalf("notifications = %v, want %v", r.notes, want)
	}
	for i := range want {
		if r.notes[i] != want[i] {
			r.t.Fatalf("notifications = %v, want %v", r.notes, want)
		}
	}
}

func TestSingleFailureDoesNotAlert(t *testing.T) {
	r := newRun(t)
	r.feed(OutcomeFail)
	r.wantStatus(StatusUp)
	r.wantNotes()
	if r.s.FailCount != 1 || r.next != 10*time.Second {
		t.Fatalf("failCount=%d next=%v", r.s.FailCount, r.next)
	}
}

func TestConfirmationNeedsRetriesConsecutiveFailures(t *testing.T) {
	r := newRun(t)
	r.feed(OutcomeFail)
	r.feed(OutcomeFail)
	if r.next != 20*time.Second {
		t.Fatalf("backoff after 2 failures = %v, want 20s", r.next)
	}
	r.wantStatus(StatusUp)
	r.feed(OutcomeFail)
	r.wantStatus(StatusDown)
	r.wantNotes(NotifyDown)
	if r.next != time.Minute {
		t.Fatalf("next after confirmation = %v", r.next)
	}
}

func TestSuccessResetsFailureCount(t *testing.T) {
	r := newRun(t)
	r.feed(OutcomeFail).feed(OutcomeFail).feed(OutcomeOK).feed(OutcomeFail).feed(OutcomeFail)
	r.wantStatus(StatusUp)
	r.wantNotes()
	r.feed(OutcomeFail)
	r.wantStatus(StatusDown)
}

func TestBackoffCappedAtInterval(t *testing.T) {
	p := pol()
	p.Retries = 10
	if d := backoff(p, 8); d != time.Minute {
		t.Fatalf("backoff = %v", d)
	}
}

func TestRecoveryNotifiesWithDuration(t *testing.T) {
	r := newRun(t)
	r.feed(OutcomeFail).feed(OutcomeFail).feed(OutcomeFail)
	down := r.now
	r.feed(OutcomeOK)
	r.wantStatus(StatusUp)
	r.wantNotes(NotifyDown, NotifyRecovered)
	var rec Effect
	for _, e := range r.effs {
		if e.Notify == NotifyRecovered {
			rec = e
		}
	}
	if rec.Duration != r.now.Sub(down) {
		t.Fatalf("recovery duration = %v", rec.Duration)
	}
}

func TestInconclusiveDoesNotCount(t *testing.T) {
	r := newRun(t)
	r.feed(OutcomeFail).feed(OutcomeFail)
	for i := 0; i < 5; i++ {
		r.feed(OutcomeInconclusive)
	}
	r.wantStatus(StatusUp)
	if r.s.FailCount != 2 {
		t.Fatalf("failCount = %d, inconclusive results must not change it", r.s.FailCount)
	}
	r.wantNotes()
}

func TestDegradedIsSeparateFromDown(t *testing.T) {
	r := newRun(t)
	r.feed(OutcomeDegraded).feed(OutcomeDegraded).feed(OutcomeDegraded)
	r.wantStatus(StatusDegraded)
	r.wantNotes(NotifyDegraded)
}

func TestFirstCheckFailureNeedsConfirmation(t *testing.T) {
	s := NewState()
	s, eff, _ := Step(s, fail(t0), pol(), Env{})
	if s.Status != StatusUnknown || len(eff) != 0 {
		t.Fatalf("first failure: status=%s effects=%v", s.Status, eff)
	}
}

func TestDependencySuppressesChildAndGroupsOnParentRecovery(t *testing.T) {
	child := newRun(t)
	child.env = Env{DownParent: 7}
	child.feed(OutcomeFail).feed(OutcomeFail).feed(OutcomeFail)
	child.wantStatus(StatusDown)
	child.wantNotes()
	if child.s.SuppressedBy != 7 {
		t.Fatalf("suppressedBy = %d", child.s.SuppressedBy)
	}
	var dep bool
	for _, e := range child.effs {
		dep = dep || (e.Kind == EffectOpenIncident && e.Cause == "dependency" && !e.Notified)
	}
	if !dep {
		t.Fatal("expected a silent dependency incident")
	}

	// The parent is back: the child's failure is announced by the engine, not
	// by its own checks, once one of them has failed since.
	child.s = Release(child.s, child.now, Env{})
	child.env = Env{}
	if child.s.SuppressedBy != 7 || child.s.ReleasedAt.IsZero() || child.s.StillBad {
		t.Fatalf("child after release: %+v", child.s)
	}
	child.feed(OutcomeFail)
	child.wantNotes()
	if !child.s.StillBad {
		t.Fatalf("a failed check after the release: %+v", child.s)
	}
	// Going from down to degraded meanwhile is still the same silence.
	child.feed(OutcomeDegraded).feed(OutcomeDegraded).feed(OutcomeDegraded)
	child.wantStatus(StatusDegraded)
	child.wantNotes()
	child.feed(OutcomeOK)
	child.wantNotes()
	if child.s.SuppressedBy != 0 || !child.s.ReleasedAt.IsZero() || child.s.StillBad {
		t.Fatalf("child back up: %+v", child.s)
	}
}

// A state saved before ReleasedAt existed: its parent is no longer down, so
// the next check that fails tells of it.
func TestSuppressedStateFromBefore(t *testing.T) {
	r := newRun(t)
	r.s = State{Status: StatusDown, SuppressedBy: 7, IncidentStart: t0}
	r.feed(OutcomeInconclusive)
	r.wantNotes()
	r.feed(OutcomeFail).feed(OutcomeFail)
	r.wantNotes(NotifyDown)
}

func TestChildRecoveringWithParentIsQuiet(t *testing.T) {
	child := newRun(t)
	child.env = Env{DownParent: 7}
	child.feed(OutcomeFail).feed(OutcomeFail).feed(OutcomeFail)
	child.env = Env{}
	child.feed(OutcomeOK)
	child.wantStatus(StatusUp)
	child.wantNotes() // the person never heard of this outage, so no recovery notice
}

func TestParentSuspectDelaysChildConfirmation(t *testing.T) {
	r := newRun(t)
	r.env = Env{ParentSuspect: true}
	r.feed(OutcomeFail).feed(OutcomeFail).feed(OutcomeFail).feed(OutcomeFail)
	r.wantStatus(StatusUp)
	r.env = Env{DownParent: 9}
	r.feed(OutcomeFail)
	r.wantStatus(StatusDown)
	r.wantNotes()
}

// A parent that failed once and then only gives inconclusive results stays
// «suspect» forever: its children must not wait for it forever.
func TestParentSuspectWaitIsBounded(t *testing.T) {
	r := newRun(t)
	r.env = Env{ParentSuspect: true}
	for i := 0; i < 61; i++ { // 10 s apart: just over parentSuspectWait
		r.feed(OutcomeFail)
	}
	r.wantStatus(StatusDown)
	r.wantNotes(NotifyDown)
}

// A state saved before FailSince existed, with failures already counted,
// must still wait for a suspect parent instead of confirming at once.
func TestParentSuspectWaitWithStateFromBefore(t *testing.T) {
	r := newRun(t)
	r.env = Env{ParentSuspect: true}
	r.s.FailCount, r.s.Suspect, r.s.FailSince = 2, StatusDown, time.Time{}
	r.feed(OutcomeFail)
	r.wantStatus(StatusUp)
}

func TestFlappingSendsOneNoticeThenFinalState(t *testing.T) {
	r := newRun(t)
	r.p.Retries = 1
	for i := 0; i < 8; i++ {
		r.feed(OutcomeFail)
		r.feed(OutcomeOK)
	}
	flaps := 0
	for _, n := range r.notes {
		if n == NotifyFlapping {
			flaps++
		}
	}
	if flaps != 1 {
		t.Fatalf("flapping notices = %d (%v)", flaps, r.notes)
	}
	if !r.s.Flapping {
		t.Fatal("monitor should be flapping")
	}
	before := len(r.notes)
	r.feed(OutcomeFail) // lands down and stays there
	for i := 0; i < 5; i++ {
		r.now = r.now.Add(8 * time.Minute)
		r.feed(OutcomeFail)
	}
	if r.s.Flapping {
		t.Fatal("flapping should end after a quiet window")
	}
	tail := r.notes[before:]
	if len(tail) != 1 || tail[0] != NotifyStable || r.s.Status != StatusDown {
		t.Fatalf("after settling: notes=%v status=%s", tail, r.s.Status)
	}
}

func TestMaintenanceSilencesAndAlertsAtEndIfStillDown(t *testing.T) {
	r := newRun(t)
	r.env = Env{InMaintenance: true}
	r.feed(OutcomeFail).feed(OutcomeFail).feed(OutcomeFail)
	r.wantStatus(StatusDown)
	r.wantNotes()
	if r.s.Visible(false) != StatusMaintenance {
		t.Fatalf("visible = %s", r.s.Visible(false))
	}
	r.env = Env{}
	r.feed(OutcomeFail)
	r.wantNotes(NotifyDown)
	r.feed(OutcomeFail)
	r.wantNotes(NotifyDown) // only once
}

func TestMaintenanceEndingHealthyIsQuiet(t *testing.T) {
	r := newRun(t)
	r.env = Env{InMaintenance: true}
	r.feed(OutcomeFail).feed(OutcomeFail).feed(OutcomeFail).feed(OutcomeOK)
	r.env = Env{}
	r.feed(OutcomeOK)
	r.wantNotes()
}

// It failed inside the window and answers on the first check after it: nothing
// is wrong, so neither an outage nor a recovery is news.
func TestMaintenanceEndingAsItRecoversIsQuiet(t *testing.T) {
	r := newRun(t)
	r.env = Env{InMaintenance: true}
	r.feed(OutcomeFail).feed(OutcomeFail).feed(OutcomeFail)
	r.wantStatus(StatusDown)
	r.env = Env{}
	r.feed(OutcomeOK)
	r.wantStatus(StatusUp)
	r.wantNotes()
}

// A check that could not tell says nothing about the outage: the notice waits
// for one that can.
func TestMaintenanceEndingInconclusiveWaits(t *testing.T) {
	for _, c := range []struct {
		then Outcome
		want []NotifyKind
	}{{OutcomeFail, []NotifyKind{NotifyDown}}, {OutcomeOK, nil}} {
		r := newRun(t)
		r.env = Env{InMaintenance: true}
		r.feed(OutcomeFail).feed(OutcomeFail).feed(OutcomeFail)
		r.env = Env{}
		r.feed(OutcomeInconclusive).feed(OutcomeInconclusive)
		r.wantNotes()
		r.feed(c.then).feed(c.then)
		r.wantNotes(c.want...)
		if r.s.InMaintenance {
			t.Errorf("still in maintenance after a check that could tell")
		}
	}
}

func TestNotifyDisabled(t *testing.T) {
	r := newRun(t)
	r.p.Notify = false
	r.feed(OutcomeFail).feed(OutcomeFail).feed(OutcomeFail).feed(OutcomeOK)
	r.wantNotes()
}

func TestPushTimeout(t *testing.T) {
	created := t0
	if _, due := PushObservation(time.Time{}, created, time.Hour, 30*time.Minute, t0.Add(80*time.Minute)); due {
		t.Fatal("not due before interval+grace")
	}
	o, due := PushObservation(time.Time{}, created, time.Hour, 30*time.Minute, t0.Add(91*time.Minute))
	if !due || o.Outcome != OutcomeFail {
		t.Fatalf("missing push: due=%v %+v", due, o)
	}
	last := t0.Add(2 * time.Hour)
	if _, due := PushObservation(last, created, time.Hour, 30*time.Minute, last.Add(time.Hour)); due {
		t.Fatal("recent push must not be due")
	}
	o, due = PushObservation(last, created, time.Hour, 30*time.Minute, last.Add(2*time.Hour))
	if !due || o.Message == "" {
		t.Fatalf("late push: %+v", o)
	}
}

func TestWindowRecurrence(t *testing.T) {
	w := Window{StartsAt: t0, EndsAt: t0.Add(time.Hour), Recurrence: "daily"}
	cases := map[time.Duration]bool{-time.Minute: false, 30 * time.Minute: true, 2 * time.Hour: false, 24*time.Hour + 10*time.Minute: true, 7*24*time.Hour + 59*time.Minute: true}
	for d, want := range cases {
		if got := w.ActiveAt(t0.Add(d)); got != want {
			t.Errorf("daily at +%v = %v, want %v", d, got, want)
		}
	}
	once := Window{StartsAt: t0, EndsAt: t0.Add(time.Hour)}
	if once.ActiveAt(t0.Add(25 * time.Hour)) {
		t.Error("one-off window must not repeat")
	}
	if !(Window{MonitorIDs: []int64{}}).Covers(5) || (Window{MonitorIDs: []int64{1}}).Covers(5) {
		t.Error("Covers")
	}
}

// A window created in winter at 04:00 Berlin time must still cover 04:00
// after the change to summer time, not 05:00.
func TestWindowRecurrenceKeepsLocalTimeAcrossDST(t *testing.T) {
	ber, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip("no tzdata:", err)
	}
	start := time.Date(2026, 3, 25, 4, 0, 0, 0, ber) // Wednesday, CET
	for _, rec := range []string{"daily", "weekly"} {
		w := Window{StartsAt: start.UTC(), EndsAt: start.Add(30 * time.Minute).UTC(), Recurrence: rec}
		summer := time.Date(2026, 4, 1, 4, 10, 0, 0, ber) // Wednesday, CEST
		if !w.ActiveAt(summer) {
			t.Errorf("%s: 04:10 CEST must be inside the 04:00 window", rec)
		}
		if w.ActiveAt(summer.Add(time.Hour)) {
			t.Errorf("%s: 05:10 CEST must be outside", rec)
		}
	}
}

// The maintenance list shows the run that covers now or the next one, not the first date of a repeat.
func TestWindowOccurrence(t *testing.T) {
	t0 := time.Date(2026, 12, 13, 2, 0, 0, 0, time.UTC) // Sunday
	weekly := Window{StartsAt: t0, EndsAt: t0.Add(2 * time.Hour), Recurrence: "weekly"}
	cases := []struct {
		now       time.Time
		wantStart time.Time
	}{
		{t0.Add(-time.Hour), t0}, // before the first run
		{t0.Add(time.Hour), t0},  // inside the first run
		{time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC), t0.AddDate(0, 0, 7)}, // between runs
		{t0.AddDate(0, 0, 14).Add(time.Hour), t0.AddDate(0, 0, 14)},           // inside a later run
	}
	for _, c := range cases {
		s, e, ok := weekly.Occurrence(c.now)
		if !ok || !s.Equal(c.wantStart) || !e.Equal(c.wantStart.Add(2*time.Hour)) {
			t.Errorf("weekly at %v = %v–%v %v, want start %v", c.now, s, e, ok, c.wantStart)
		}
	}
	once := Window{StartsAt: t0, EndsAt: t0.Add(time.Hour), Recurrence: "none"}
	if s, _, ok := once.Occurrence(t0.Add(-time.Hour)); !ok || !s.Equal(t0) {
		t.Error("a one-off window that has not started is its own next run")
	}
	if _, _, ok := once.Occurrence(t0.Add(2 * time.Hour)); ok {
		t.Error("a one-off window that ended has no next run")
	}
}

func TestHumanDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{45 * time.Second: "45 s", 12 * time.Minute: "12 min", 90 * time.Minute: "1 h 30 min", 3 * 24 * time.Hour: "3 days"} {
		if got := HumanDuration(d); got != want {
			t.Errorf("%v = %q, want %q", d, got, want)
		}
	}
}

func TestConfirmForNeedsTheFailuresToSpanThatLong(t *testing.T) {
	r := newRun(t)
	r.p.Retries, r.p.ConfirmFor = 2, 5*time.Minute
	for i := 0; i < 20; i++ { // 20 failures in 200 s: many, but short
		r.feed(OutcomeFail)
	}
	r.wantStatus(StatusUp)
	r.wantNotes()
	for i := 0; i < 20; i++ {
		r.feed(OutcomeFail)
	}
	r.wantStatus(StatusDown)
	r.wantNotes(NotifyDown)
}

func TestReopenedIncidentIsSilent(t *testing.T) {
	r := newRun(t)
	r.env.ReopenID = 7
	r.feed(OutcomeFail).feed(OutcomeFail).feed(OutcomeFail)
	r.wantStatus(StatusDown)
	r.wantNotes()
	if len(r.effs) != 1 || r.effs[0].ReopenID != 7 {
		t.Fatalf("effects = %+v, want one reopen of incident 7", r.effs)
	}
	r.env.ReopenID = 0
	r.feed(OutcomeOK)
	r.wantNotes() // nobody heard of this outage, so no recovery either
}

func TestReopenedIncidentThatLastsIsAnnounced(t *testing.T) {
	r := newRun(t)
	r.p.ConfirmFor = time.Minute
	r.env.ReopenID = 7
	for i := 0; i < 20; i++ {
		r.feed(OutcomeFail)
	}
	r.wantStatus(StatusDown)
	r.wantNotes()
	r.env.ReopenID = 0
	r.now = r.now.Add(loadReopenIn)
	r.feed(OutcomeFail)
	r.wantNotes(NotifyDown)
	r.now = r.now.Add(6 * time.Hour)
	r.feed(OutcomeFail)
	r.wantNotes(NotifyDown) // once
	r.feed(OutcomeOK)
	r.wantNotes(NotifyDown, NotifyRecovered)
}

// A flapping service that settles down inside a maintenance window: nobody was
// told, so it is news when the window closes, also if "down" was the last
// notice before it began to flap.
func TestFlappingThatSettlesDownInMaintenanceAlertsAtEnd(t *testing.T) {
	for _, toldBefore := range []bool{false, true} {
		r := newRun(t)
		r.p.Retries = 1
		if toldBefore {
			r.feed(OutcomeFail)
			r.wantNotes(NotifyDown)
		}
		r.env.InMaintenance = true
		for !r.s.Flapping || r.s.Status != StatusDown {
			r.feed(OutcomeOK).feed(OutcomeFail)
		}
		r.notes = nil
		r.now = r.now.Add(r.p.FlapWindow)
		r.feed(OutcomeFail)
		if r.s.Flapping {
			t.Fatal("still flapping")
		}
		r.wantNotes()
		r.env.InMaintenance = false
		r.feed(OutcomeFail).feed(OutcomeFail)
		r.wantNotes(NotifyDown)
		r.feed(OutcomeOK)
		r.wantNotes(NotifyDown, NotifyRecovered)
	}
}
