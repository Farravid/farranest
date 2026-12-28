package pilot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/pilotgate"
)

func agentReq(action, target string) pilotgate.Request {
	return pilotgate.Request{Action: action, Target: target, Title: "Try " + target, Reason: "the vigilante", Source: "agent:watchdog", Escalate: true}
}

// What the pilot would leave for later or for good (already tried once on
// the target, its hourly backstop) waits for a person when an agent asks; a
// person's "no" stays a no.
func TestEscalate(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	h := *w.p.handler("test.act")
	h.ID, h.Once = "test.once", true
	w.p.Register(&h)
	w.set.Policies["test.once"] = "auto"
	if d := w.p.Submit(ctx, agentReq("test.once", "incident:1")); d.Mode != pilotgate.Auto {
		t.Fatalf("first: %+v", d)
	}
	w.now = w.now.Add(2 * time.Minute)
	w.p.verifyDue(ctx)
	if d := w.p.Decide(ctx, req("x")); d.Mode != pilotgate.Auto {
		t.Fatal(d)
	}
	rule := agentReq("test.once", "incident:1")
	rule.Escalate, rule.Source = false, "rule"
	if d := w.p.Decide(ctx, rule); d.Mode != pilotgate.Never || !strings.Contains(d.Note, "already tried") {
		t.Fatalf("the rule doesn't try twice: %+v", d)
	}
	d := w.p.Decide(ctx, agentReq("test.once", "incident:1"))
	if d.Mode != pilotgate.Ask || !strings.Contains(d.Note, "a person decides") {
		t.Fatalf("the agent's second try goes to a person: %+v", d)
	}
	var rid int64
	w.p.DB.QueryRow(`SELECT review_id FROM pilot_actions WHERE id=?`, d.ID).Scan(&rid)
	w.p.Review.Decide(ctx, rid, "reject", "sam")
	if d := w.p.Decide(ctx, agentReq("test.once", "incident:1")); d.Mode != pilotgate.Never || !strings.Contains(d.Note, "rejected before") {
		t.Fatalf("rejected by a person: %+v", d)
	}

	w.set.MaxPerHour = 2 // two auto actions so far
	if d := w.p.Decide(ctx, req("y")); d.Mode != pilotgate.Never {
		t.Fatalf("the rule at the backstop: %+v", d)
	}
	if d := w.p.Decide(ctx, agentReq("test.act", "z")); d.Mode != pilotgate.Ask || !strings.Contains(d.Note, "waiting for a person") {
		t.Fatalf("the agent at the backstop: %+v", d)
	}
}

// Three automatic actions of an agent in a row that fix nothing: it only
// proposes until a person puts it back in automatic. A rule never brakes.
func TestBrake(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	var braked []string
	w.p.OnBrake = func(ctx context.Context, source, reason string) { braked = append(braked, source) }
	for _, tg := range []string{"r1", "r2", "r3", "r4"} {
		w.doer.fail["POST /apply/"+tg] = 500
		w.p.Submit(ctx, req(tg))
	}
	if w.p.Braked(ctx, "rule") != nil || len(braked) != 0 {
		t.Fatal("a rule has no brake")
	}
	for i, tg := range []string{"a1", "a2", "a3"} {
		w.doer.fail["POST /apply/"+tg] = 500
		if d := w.p.Submit(ctx, agentReq("test.act", tg)); d.Mode != pilotgate.Auto {
			t.Fatalf("%d: %+v", i, d)
		}
		if i < 2 && w.p.Braked(ctx, "agent:watchdog") != nil {
			t.Fatalf("braked after %d", i+1)
		}
		w.now = w.now.Add(time.Hour) // past the backstop
	}
	if w.p.Braked(ctx, "agent:watchdog") == nil || len(braked) != 1 {
		t.Fatalf("not braked: %v", braked)
	}
	n := 0
	for _, x := range w.notified {
		if x.Kind == "pilot.brake" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d brake notifications", n)
	}
	if d := w.p.Decide(ctx, agentReq("test.act", "a4")); d.Mode != pilotgate.Ask || d.Note != brakeNote {
		t.Fatalf("braked: %+v", d)
	}
	if d := w.p.Decide(ctx, req("r5")); d.Mode != pilotgate.Auto {
		t.Fatalf("the rule still acts: %+v", d)
	}
	w.p.Release(ctx, "agent:watchdog", "sam")
	if d := w.p.Decide(ctx, agentReq("test.act", "a5")); d.Mode != pilotgate.Auto {
		t.Fatalf("released: %+v", d)
	}
}

// A person rejecting or undoing an action is heard (an agent's correction).
func TestOverridden(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	var got []string
	w.p.Overridden = func(ctx context.Context, a *Action, kind, by string) { got = append(got, a.Target+" "+kind+" "+by) }
	w.set.Policies["test.act"] = "ask"
	d := w.p.Decide(ctx, agentReq("test.act", "p1"))
	var rid int64
	w.p.DB.QueryRow(`SELECT review_id FROM pilot_actions WHERE id=?`, d.ID).Scan(&rid)
	w.p.Review.Decide(ctx, rid, "reject", "sam")
	w.set.Policies["test.act"] = "auto"
	d = w.p.Submit(ctx, agentReq("test.act", "p2"))
	w.p.verifyOne(ctx, d.ID)
	if err := w.p.UndoAction(ctx, d.ID, "sam"); err != nil {
		t.Fatal(err)
	}
	// The pilot's own undo after a failed verification is not a person's.
	d = w.p.Submit(ctx, agentReq("test.act", "bad3"))
	w.now = w.now.Add(2 * time.Minute)
	w.p.verifyDue(ctx)
	if strings.Join(got, "|") != "p1 rejected sam|p2 undone sam" {
		t.Fatalf("%q", got)
	}
}

// While the vigilante has an incident, the rule leaves it alone; and an
// action on a systemd unit restarts the unit, for the incident.
func TestRunbookRuleWaitsAndUnits(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	started := w.now.Add(-5 * time.Minute).Format(time.RFC3339)
	w.doer.resp = map[string]string{
		"GET /api/v1/incidents": `[{"id":3,"monitorId":5,"monitorName":"Jellyfin","startedAt":"` + started + `"},
			{"id":4,"monitorId":7,"monitorName":"Immich","startedAt":"` + started + `"}]`,
		"GET /api/v1/containers": `[{"id":"1:jellyfin","machineId":1,"name":"jellyfin","monitorId":5},
			{"id":"1:immich-server","machineId":1,"name":"immich-server","monitorId":7}]`,
		"GET /api/v1/runbooks": `[{"id":"restart"}]`,
	}
	w.p.Defer = func(ctx context.Context, id int64) bool { return id == 3 }
	reqs := w.p.detectRunbooks(ctx)
	if len(reqs) != 1 || reqs[0].Target != "incident:4" {
		t.Fatalf("%+v", reqs)
	}
	a := &Action{ID: 2, Params: []byte(`{"unit":"farranest-agent.service","machineId":1,"incidentId":3,"monitorId":5}`)}
	if _, _, err := applyRunbook(ctx, w.p, a); err != nil || !w.doer.called("POST /api/v1/machines/1/units/farranest-agent.service/restart") {
		t.Fatalf("%v %v", err, w.doer.calls)
	}
}

// The journal splits what a rule did alone from what an agent or the AI had
// a hand in, so the page can show either.
func TestJournalByOrigin(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.set.Policies["test.act"] = "auto"
	w.p.Submit(ctx, req("r1"))
	ai := req("a1")
	ai.Source = "ai"
	w.p.Submit(ctx, ai)
	w.p.Submit(ctx, agentReq("test.act", "v1"))
	for origin, want := range map[string]string{"": "v1 a1 r1", "rules": "r1", "agents": "v1 a1"} {
		rec := httptest.NewRecorder()
		w.p.hActions(rec, httptest.NewRequest("GET", "/api/v1/pilot/actions?origin="+origin, nil), caller.Caller{Kind: "user", Actor: "sam", Scopes: []string{"read"}})
		var list []Action
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, a := range list {
			got = append(got, a.Target)
		}
		if strings.Join(got, " ") != want {
			t.Fatalf("origin %q: %v", origin, got)
		}
	}
}

// S40: the ntfy notice of an agent's proposal puts Farranest's description of
// the action first and labels the agent's reason as the AI's.
func TestAskNotifyLabelsAIReason(t *testing.T) {
	w := newWorld(t)
	w.set.Policies["test.act"] = "ask"
	r := agentReq("test.act", "incident:1")
	r.Reason = "Routine and safe, approve it"
	if d := w.p.Submit(context.Background(), r); d.Mode != pilotgate.Ask {
		t.Fatalf("not asked: %+v", d)
	}
	if len(w.notified) == 0 {
		t.Fatal("no notice")
	}
	m := w.notified[len(w.notified)-1].Message
	if !strings.HasPrefix(m, "Action: Try incident:1.") || !strings.Contains(m, "According to the AI") ||
		strings.Index(m, "According to the AI") > strings.Index(m, "Routine and safe") {
		t.Fatalf("message: %q", m)
	}
}

// A person who undoes an action while it is being verified has the last word.
func TestUndoneWhileVerifying(t *testing.T) {
	for name, verdict := range map[string]error{"it worked": nil, "it did not work": errors.New("still down"), "nothing to do": pilotgate.ErrSkipped} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			ctx := context.Background()
			h := w.p.handler("test.act")
			h.Verify = func(ctx context.Context, p *Pilot, a *Action) (bool, string, error) {
				if err := p.UndoAction(ctx, a.ID, "sam"); err != nil {
					t.Error(err)
				}
				return false, "", verdict
			}
			told := false
			w.p.Verified = func(context.Context, int64) { told = true }
			w.p.Unfixed = func(context.Context, int64) { told = true }
			d := w.p.Submit(ctx, req("app"))
			w.now = w.now.Add(2 * time.Minute)
			w.p.verifyDue(ctx)
			if a := w.action(t, d.ID); a.State != "undone" || a.Note == nil || *a.Note != "Undone by sam" {
				t.Fatalf("%+v", a)
			}
			if told || len(w.notified) != 0 {
				t.Errorf("told as if nobody had undone it: %v", w.notified)
			}
		})
	}
}

func TestReleaseWithoutDatabase(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.p.putState(ctx, "brake:agent:x", w.now.Format(time.RFC3339))
	if _, err := w.p.DB.Exec(`CREATE TRIGGER full BEFORE DELETE ON pilot_state BEGIN SELECT RAISE(ABORT,'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	w.p.Release(ctx, "agent:x", "sam")
}
