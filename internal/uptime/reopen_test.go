package uptime

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestLoadThresholdReopensRecentIncidentWithoutNotice(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	if _, err := te.DB.Exec(`INSERT INTO machines(id,name,status_since,created_at) VALUES(1,'pve',0,0)`); err != nil {
		t.Fatal(err)
	}
	v, err := te.Create(ctx, Config{Name: "pve · temperatura", Type: "threshold", Target: "cpuTemp", MachineID: 1, Metric: "cpuTemp", Above: 90, Window: 3, Severity: "critical", Retries: 2, Notify: true})
	if err != nil {
		t.Fatal(err)
	}
	hot := func(at time.Time) Observation { return Observation{At: at, Outcome: OutcomeFail, Message: "95 °C"} }
	cool := func(at time.Time) Observation { return Observation{At: at, Outcome: OutcomeOK, Message: "70 °C"} }
	at := time.Now().Add(-3 * time.Hour)
	te.Apply(v.ID, cool(at))
	// A spell: 16 minutes over the threshold, one check a minute.
	spell := func() {
		for i := 0; i <= 16; i++ {
			at = at.Add(time.Minute)
			te.Apply(v.ID, hot(at))
		}
	}
	spell()
	if n := len(te.sent.about(v.ID)); n != 1 {
		t.Fatalf("first spell: %d notices, want 1", n)
	}
	at = at.Add(time.Minute)
	te.Apply(v.ID, cool(at))
	if n := len(te.sent.about(v.ID)); n != 2 {
		t.Fatalf("after recovery: %d notices, want 2", n)
	}

	at = at.Add(10 * time.Minute) // back within the window
	te.Apply(v.ID, cool(at))
	spell()
	var open, total int
	te.DB.QueryRow(`SELECT count(*), sum(ended_at IS NULL) FROM incidents WHERE monitor_id=?`, v.ID).Scan(&total, &open)
	if total != 1 || open != 1 || len(te.sent.about(v.ID)) != 2 {
		t.Fatalf("incidents=%d open=%d notices=%d, want the first one reopened and no new notice", total, open, len(te.sent.about(v.ID)))
	}

	// Much later it is a new incident again.
	at = at.Add(time.Minute)
	te.Apply(v.ID, cool(at))
	at = at.Add(time.Hour)
	te.Apply(v.ID, cool(at))
	spell()
	te.DB.QueryRow(`SELECT count(*) FROM incidents WHERE monitor_id=?`, v.ID).Scan(&total)
	if total != 2 || len(te.sent.about(v.ID)) != 3 {
		t.Fatalf("incidents=%d notices=%d, want 2 and 3", total, len(te.sent.about(v.ID)))
	}
}

// loadSpell drives a cpuTemp monitor: spells of heat of `hot` minutes.
type loadSpell struct {
	t  *testing.T
	te *testEngine
	id int64
	at time.Time
}

func newLoadSpell(t *testing.T) *loadSpell {
	te := newTestEngine(t)
	if _, err := te.DB.Exec(`INSERT INTO machines(id,name,status_since,created_at) VALUES(1,'pve',0,0)`); err != nil {
		t.Fatal(err)
	}
	v, err := te.Create(context.Background(), Config{Name: "pve · temperatura", Type: "threshold", Target: "cpuTemp", MachineID: 1, Metric: "cpuTemp", Above: 90, Window: 3, Severity: "critical", Retries: 2, Notify: true})
	if err != nil {
		t.Fatal(err)
	}
	l := &loadSpell{t: t, te: te, id: v.ID, at: time.Now().Add(-12 * time.Hour)}
	l.cool(1)
	return l
}

func (l *loadSpell) hot(minutes int) {
	for i := 0; i < minutes; i++ {
		l.at = l.at.Add(time.Minute)
		l.te.Apply(l.id, Observation{At: l.at, Outcome: OutcomeFail, Message: "95 °C"})
	}
}

func (l *loadSpell) cool(minutes int) {
	for i := 0; i < minutes; i++ {
		l.at = l.at.Add(time.Minute)
		l.te.Apply(l.id, Observation{At: l.at, Outcome: OutcomeOK, Message: "70 °C"})
	}
}

func (l *loadSpell) notices() []string {
	var out []string
	for _, n := range l.te.sent.about(l.id) {
		out = append(out, n.Title)
	}
	return out
}

func TestReopenedLoadIncidentThatLastsIsAnnouncedAgain(t *testing.T) {
	l := newLoadSpell(t)
	l.hot(17)
	l.cool(1)
	l.cool(10)
	l.hot(6 * 60)
	got := l.notices()
	if len(got) != 3 || !strings.HasPrefix(got[2], "Critical threshold") {
		t.Fatalf("a 6 h outage after a short silent reopen must be announced: %v", got)
	}
	l.cool(1)
	if got = l.notices(); len(got) != 4 || !strings.HasPrefix(got[3], "Back to normal") {
		t.Fatalf("and its recovery: %v", got)
	}
}

func TestIncidentNobodyWasToldOfIsNotReopened(t *testing.T) {
	for name, set := range map[string]string{"unnotified": "notified=0", "suppressed": "suppressed_by=99"} {
		t.Run(name, func(t *testing.T) {
			l := newLoadSpell(t)
			l.hot(17)
			l.cool(1)
			if _, err := l.te.DB.Exec(`UPDATE incidents SET `+set+` WHERE monitor_id=?`, l.id); err != nil {
				t.Fatal(err)
			}
			n := len(l.notices())
			l.cool(10)
			l.hot(17)
			var total int
			l.te.DB.QueryRow(`SELECT count(*) FROM incidents WHERE monitor_id=?`, l.id).Scan(&total)
			if total != 2 || len(l.notices()) != n+1 {
				t.Fatalf("incidents=%d notices=%v: a new incident with its own notice", total, l.notices())
			}
		})
	}
}

func TestOpenIncidentFollowsTheLatestReason(t *testing.T) {
	l := newLoadSpell(t)
	l.at = l.at.Add(time.Minute)
	for i := 0; i <= 16; i++ {
		l.at = l.at.Add(time.Minute)
		l.te.Apply(l.id, Observation{At: l.at, Outcome: OutcomeFail, Message: "95 °C"})
	}
	l.at = l.at.Add(time.Minute)
	l.te.Apply(l.id, Observation{At: l.at, Outcome: OutcomeFail, Message: "98 °C"})
	var msg string
	var open int
	l.te.DB.QueryRow(`SELECT count(*), max(message) FROM incidents WHERE monitor_id=? AND ended_at IS NULL`, l.id).Scan(&open, &msg)
	if open != 1 || !strings.HasPrefix(msg, "98 °C") {
		t.Fatalf("open=%d message=%q, want one open incident saying 98 °C", open, msg)
	}
}

// The metrics whose spells are confirmed slowly and reopen the last incident.
func TestLoadMetrics(t *testing.T) {
	for metric, want := range map[string]bool{"cpu": true, "mem": true, "swap": true, "memPressure": true, "cpuTemp": true, "gpuTemp": true, "disk": false, "gpuMem": false} {
		if got := (Config{Type: "threshold", Metric: metric}).loadMetric(); got != want {
			t.Errorf("%s: %v", metric, got)
		}
	}
}
