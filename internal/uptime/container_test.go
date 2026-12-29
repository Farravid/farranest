package uptime

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/dockerapi"
)

func inspect(status string, running bool, mod func(*dockerapi.Inspect)) *dockerapi.Inspect {
	in := &dockerapi.Inspect{}
	in.State.Status, in.State.Running = status, running
	if mod != nil {
		mod(in)
	}
	return in
}

func TestContainerExitedWithoutHealthcheckIsDown(t *testing.T) {
	o := ContainerObservation(inspect("exited", false, func(i *dockerapi.Inspect) { i.State.ExitCode = 137 }), nil, 1, time.Now())
	if o.Outcome != OutcomeFail || o.Kind != "container_stopped" {
		t.Fatalf("%+v", o)
	}
}

func TestContainerOOMKilled(t *testing.T) {
	o := ContainerObservation(inspect("exited", false, func(i *dockerapi.Inspect) { i.State.OOMKilled = true }), nil, 1, time.Now())
	if o.Outcome != OutcomeFail || o.Kind != "oom" {
		t.Fatalf("%+v", o)
	}
}

func TestContainerRestartingIsLoop(t *testing.T) {
	o := ContainerObservation(inspect("restarting", false, func(i *dockerapi.Inspect) { i.State.Restarting = true }), nil, 1, time.Now())
	if o.Outcome != OutcomeFail || o.Kind != "restart_loop" {
		t.Fatalf("%+v", o)
	}
}

func TestRestartLoopCaughtBetweenChecks(t *testing.T) {
	var tr RestartTracker
	now := time.Now()
	running := func(count int) *dockerapi.Inspect {
		return inspect("running", true, func(i *dockerapi.Inspect) { i.RestartCount = count })
	}
	if o := ContainerObservation(running(5), &tr, 7, now); o.Outcome != OutcomeOK {
		t.Fatalf("first sight is a baseline, not a loop: %+v", o)
	}
	ContainerObservation(running(6), &tr, 7, now.Add(time.Minute))
	ContainerObservation(running(7), &tr, 7, now.Add(2*time.Minute))
	o := ContainerObservation(running(8), &tr, 7, now.Add(3*time.Minute))
	if o.Outcome != OutcomeFail || o.Kind != "restart_loop" {
		t.Fatalf("3 restarts in 10 min: %+v", o)
	}
	// Restarts older than the window stop counting.
	if o := ContainerObservation(running(8), &tr, 7, now.Add(20*time.Minute)); o.Outcome != OutcomeOK {
		t.Fatalf("calm again: %+v", o)
	}
	// Another monitor is tracked separately.
	if o := ContainerObservation(running(8), &tr, 8, now.Add(3*time.Minute)); o.Outcome != OutcomeOK {
		t.Fatalf("other monitor: %+v", o)
	}
}

func TestRestartsBeforeAFixDoNotCount(t *testing.T) {
	var tr RestartTracker
	now := time.Now()
	look := func(count int, after time.Duration) Outcome {
		return ContainerObservation(inspect("running", true, func(i *dockerapi.Inspect) { i.RestartCount = count }), &tr, 7, now.Add(after)).Outcome
	}
	look(0, 0)
	if got := look(4, time.Minute); got != OutcomeFail {
		t.Fatalf("looping: %s", got)
	}
	if got := look(0, 2*time.Minute); got != OutcomeFail {
		t.Errorf("restarted by someone else: %s", got)
	}
	tr.Forget(7)
	if got := look(0, 2*time.Minute); got != OutcomeOK {
		t.Errorf("just fixed: %s", got)
	}
	if got := look(3, 3*time.Minute); got != OutcomeFail {
		t.Errorf("looping again: %s", got)
	}
}

// Something else restarts the app now and then, and Docker counts from zero.
func TestRestartLoopWithAnOutsideRestarter(t *testing.T) {
	var tr RestartTracker
	now := time.Now()
	for i := range 60 {
		o := ContainerObservation(inspect("running", true, func(in *dockerapi.Inspect) { in.RestartCount = i % 3 }), &tr, 7, now.Add(time.Duration(i)*time.Minute))
		if o.Kind == "restart_loop" {
			return
		}
	}
	t.Error("40 crashes in an hour and no alert")
}

func TestContainerHealthOnTop(t *testing.T) {
	health := func(s string) *dockerapi.Inspect {
		return inspect("running", true, func(i *dockerapi.Inspect) {
			i.State.Health = &struct {
				Status string `json:"Status"`
			}{s}
		})
	}
	if o := ContainerObservation(health("unhealthy"), nil, 1, time.Now()); o.Outcome != OutcomeFail {
		t.Fatalf("unhealthy: %+v", o)
	}
	if o := ContainerObservation(health("starting"), nil, 1, time.Now()); o.Outcome != OutcomeDegraded {
		t.Fatalf("starting: %+v", o)
	}
	if o := ContainerObservation(inspect("running", true, nil), nil, 1, time.Now()); o.Outcome != OutcomeOK {
		t.Fatalf("no healthcheck, running: %+v", o)
	}
}

// A missing push is one failure that goes through the normal confirmation.
func TestPushGraceGoesThroughConfirmation(t *testing.T) {
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	interval, grace := 5*time.Minute, 2*time.Minute
	last := created.Add(time.Minute)
	if _, due := PushObservation(last, created, interval, grace, last.Add(interval+grace-time.Second)); due {
		t.Fatal("inside the grace period nothing is recorded")
	}
	p := Policy{Retries: 3, Interval: interval, RetryInterval: 30 * time.Second, Notify: true}
	s := State{Status: StatusUp, Notified: StatusUp}
	now := last.Add(interval + grace)
	var effs []Effect
	for i := 0; i < 3; i++ {
		o, due := PushObservation(last, created, interval, grace, now)
		if !due || o.Kind != "push_missing" {
			t.Fatalf("due=%v %+v", due, o)
		}
		var next time.Duration
		s, effs, next = Step(s, o, p, Env{})
		if i < 2 && (s.Status != StatusUp || len(effs) != 0) {
			t.Fatalf("failure %d must not alert yet: %+v %+v", i+1, s, effs)
		}
		now = now.Add(next)
	}
	if s.Status != StatusDown {
		t.Fatalf("after 3 misses: %+v", s)
	}
	var kind string
	for _, e := range effs {
		if e.Kind == EffectOpenIncident {
			kind = e.IncidentKind
		}
	}
	if kind != "push_missing" {
		t.Fatalf("incident kind: %q", kind)
	}
}

type scanRow []any

func (r scanRow) Scan(dst ...any) error {
	for i, v := range r {
		switch d := dst[i].(type) {
		case *int64:
			*d = v.(int64)
		case *string:
			*d = v.(string)
		}
	}
	return nil
}

// A daily push monitor that was up before a restart waits from its last push,
// not from when it was created.
func TestPushKeepsLastPushAcrossRestart(t *testing.T) {
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	last := time.Date(2026, 6, 1, 3, 40, 0, 0, time.UTC)
	state, _ := json.Marshal(State{Status: StatusUp, LastCheck: last})
	r, err := scanRunner(scanRow{int64(1), `{"type":"push","interval":86400,"grace":3600}`, string(state), "tok", created.UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	if !r.state.LastPush.Equal(last) {
		t.Fatalf("lastPush %v", r.state.LastPush)
	}
	if _, due := PushObservation(r.state.LastPush, r.state.PushFrom, 24*time.Hour, time.Hour, last.Add(2*time.Hour)); due {
		t.Fatal("two hours after a daily push nothing is due")
	}
}
