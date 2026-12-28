package pilot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/pilotgate"
)

const (
	runPath  = "POST /api/v1/machines/2/command"
	cardPath = runPath + "/preview"
	oneLine  = "systemctl reset-failed web.service"
)

// proposed is a house with a command waiting for a person.
func proposed(t *testing.T) (*world, int64) {
	t.Helper()
	w := incidentWorld(t)
	w.set.Policies[pilotgate.CommandRun] = "auto" // it asks all the same
	w.doer.resp[cardPath] = `{"sha256":"ab","seen":"s1"}`
	w.doer.resp[runPath] = `{"state":"done","exitCode":1}`
	if _, err := w.p.DB.Exec(`INSERT INTO monitors(id,config,created_at) VALUES(5,'{}',0); INSERT INTO incidents(id,monitor_id,status,started_at,cause) VALUES(3,5,'down',0,'x')`); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(commandParams{runbookParams: runbookParams{IncidentID: 3, MonitorID: 5, MachineID: 2}, Command: oneLine, SHA256: "ab", Seen: "s1", Why: "run " + oneLine})
	d := w.p.Submit(context.Background(), pilotgate.Request{Action: pilotgate.CommandRun, Target: "incident:3", Title: "Run a command on nas",
		Reason: "it needs " + oneLine, Source: "agent:watchdog", Params: b, Escalate: true})
	w.p.verifyDue(context.Background())
	if a := w.action(t, d.ID); d.Mode != pilotgate.Ask || a.State != "awaiting" || w.doer.called(runPath) {
		t.Fatalf("%+v %+v", d, a)
	}
	return w, d.ID
}

func TestCommandWaitsForAPerson(t *testing.T) {
	w, id := proposed(t)
	ctx := WithCard(context.Background(), "ab", "s1")
	for _, n := range w.notified {
		b, _ := json.Marshal(n)
		if strings.Contains(string(b), "reset-failed") {
			t.Errorf("the notice carries the command: %s", b)
		}
	}
	if len(w.notified) != 1 {
		t.Fatalf("%d notices", len(w.notified))
	}
	if err := w.p.approve(ctx, id, "alex"); err != nil || !w.doer.called(runPath) || !w.doer.called("POST /api/v1/monitors/5/check") {
		t.Fatalf("%v %v", err, w.doer.calls)
	}
	if err := w.p.approve(ctx, id, "alex"); err == nil {
		t.Error("approved twice")
	}
	// It is judged by the problem, and the exit code is told next to it.
	w.p.DB.Exec(`UPDATE incidents SET ended_at=? WHERE id=3`, w.now.UnixMilli())
	w.doer.resp["GET /api/v1/incidents?monitorId=5"] = `[{"id":3,"endedAt":"2026-11-28T10:01:00Z"}]`
	w.beat(w.now, "uuuuuu")
	w.now = w.now.Add(10 * time.Minute)
	w.p.verifyDue(ctx)
	if a := w.action(t, id); a.State != "done" || a.Result == nil || !strings.Contains(*a.Result, "exit code 1") {
		t.Fatalf("%s %v", a.State, a.Result)
	}
}

func TestCommandIsLookedAtAgain(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*world)
		state  string
	}{
		"the problem ended by itself": {func(w *world) { w.p.DB.Exec(`UPDATE incidents SET ended_at=1 WHERE id=3`) }, "skipped"},
		"the machine changed":         {func(w *world) { w.doer.resp[cardPath] = `{"sha256":"ab","seen":"s2"}` }, "skipped"},
		"another command or machine":  {func(w *world) { w.doer.resp[cardPath] = `{"sha256":"cd","seen":"s1"}` }, "skipped"},
		"commands turned off there":   {func(w *world) { w.doer.fail[cardPath] = 403 }, "awaiting"},
	} {
		w, id := proposed(t)
		c.change(w)
		err := w.p.approve(WithCard(context.Background(), "ab", "s1"), id, "alex")
		if a := w.action(t, id); err == nil || a.State != c.state || w.doer.called(runPath) {
			t.Errorf("%s: %v, %s", name, err, a.State)
		}
		if n := new(NotNow); errors.As(err, n) != (c.state == "awaiting") {
			t.Errorf("%s: %T %v", name, err, err)
		}
	}
}

func TestCommandThatWasCut(t *testing.T) {
	for _, state := range []string{"timeout", "stopped"} {
		w, id := proposed(t)
		w.doer.resp[runPath] = `{"state":"` + state + `"}`
		w.p.approve(WithCard(context.Background(), "ab", "s1"), id, "alex")
		if a := w.action(t, id); a.State != "failed" || a.Result == nil || !strings.Contains(*a.Result, "stays done") {
			t.Errorf("%s: %s %v", state, a.State, a.Result)
		}
	}
}

// Whoever approves had the command in view: the card says which.
func TestCommandIsNotApprovedUnseen(t *testing.T) {
	w, id := proposed(t)
	bare := context.Background()
	for name, ctx := range map[string]context.Context{"without a card": bare, "an empty card": WithCard(bare, "", ""),
		"another command": WithCard(bare, "cd", "s1"), "another machine": WithCard(bare, "ab", "s2")} {
		err := w.p.approve(ctx, id, "alex")
		if a := w.action(t, id); !errors.As(err, new(NotNow)) || a.State != "awaiting" || w.doer.called(runPath) {
			t.Errorf("%s: %v, %s", name, err, a.State)
		}
	}
}

// Refused before reaching the machine, the approval is not spent.
func TestCommandThatCouldNotStartWaits(t *testing.T) {
	for code, st := range map[string]int{"busy": 409, "read_only": 403, "commands_off": 403} {
		w, id := proposed(t)
		ctx := WithCard(context.Background(), "ab", "s1")
		notices := len(w.notified)
		w.doer.fail[runPath], w.doer.code = st, code
		err := w.p.approve(ctx, id, "alex")
		if a := w.action(t, id); !errors.As(err, new(NotNow)) || a.State != "awaiting" || a.Result != nil || len(w.notified) != notices {
			t.Errorf("%s: %v, %s, %d notices", code, err, a.State, len(w.notified)-notices)
		}
		delete(w.doer.fail, runPath)
		if err := w.p.approve(ctx, id, "alex"); err != nil {
			t.Errorf("%s, again: %v", code, err)
		}
	}
}

func TestOnlyTheLastEndsAreKept(t *testing.T) {
	var e commandEnds
	for id := range int64(21) {
		e.keep(id, agentproto.CommandEnd{Seconds: int(id)})
	}
	if _, old := e.byID[0]; old || len(e.byID) != 20 || len(e.ids) != 20 || e.byID[20].Seconds != 20 {
		t.Errorf("%v", e.ids)
	}
}
