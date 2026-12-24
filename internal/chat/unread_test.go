package chat

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/mcp"
)

// The only card of the answer is confirmed and the person writes while it runs: the
// model reads it before its next step, which here would be a change with no card.
func TestMessageWhileTheLastCardRuns(t *testing.T) {
	e := newEnv(t)
	conv, _ := e.svc.Create(context.Background(), sam.UserID, "")
	const said = "leave sonarr alone"
	var read []bool
	obey := func(r llm.Request) llm.Msg {
		b, _ := json.Marshal(r.Messages)
		read = append(read, strings.Contains(string(b), said))
		if read[len(read)-1] {
			return llm.Msg{Role: "assistant", Text: "fine, I leave it"}
		}
		return calls(tc("b", "restart_container", `{"container":"1:sonarr"}`))(r)
	}
	e.prov.steps = []func(llm.Request) llm.Msg{calls(tc("a", "stop_container", `{"container":"1:jellyfin"}`)), obey, obey}
	rec := e.send(t, sam, conv.ID, "stop jellyfin and restart sonarr")
	began, free := make(chan bool), make(chan bool)
	e.doer.post = func(_ context.Context, path string) (int, string) {
		if strings.Contains(path, "jellyfin") {
			close(began)
			<-free
		}
		return 200, `{"ok":true}`
	}
	e.post(t, "actions", actionID(t, rec), `{"confirm":true}`, e.svc.hDecide)
	<-began
	if code := e.post(t, "messages", conv.ID, `{"text":"`+said+`"}`, e.svc.hSend); code != 202 {
		t.Fatal(code)
	}
	close(free)
	e.ended(t, conv.ID)
	if got := e.doer.changes(); !read[0] || len(got) != 1 {
		t.Fatalf("read before the step: %v; changes %v", read, got)
	}
}

// spyDoer tells of every call before it is made.
type spyDoer struct {
	*fakeDoer
	before func(call string)
}

func (d spyDoer) Do(ctx context.Context, c caller.Caller, method, path string, body any, h map[string]string) (int, json.RawMessage, error) {
	d.before(method + " " + path)
	return d.fakeDoer.Do(ctx, c, method, path, body, h)
}

// Nothing begins once the person has written: neither the change of an answer that
// was being written, nor the second or third call of one.
func TestNothingBeginsWithAMessageUnread(t *testing.T) {
	radarr := tc("r3", "restart_container", `{"container":"1:radarr"}`)
	for name, x := range map[string]struct {
		when  string // the call during which they write; "" while the model answers
		calls []llm.ToolCall
		done  int
	}{
		"before the first":        {"", []llm.ToolCall{restartJellyfin}, 0},
		"during a read":           {"GET /api/v1/services", []llm.ToolCall{tc("l", "list_services", `{}`), restartJellyfin}, 0},
		"third, after two reads":  {"GET /api/v1/services", []llm.ToolCall{tc("l", "list_services", `{}`), tc("m", "list_monitors", `{}`), restartJellyfin}, 0},
		"second, during a change": {"POST /api/v1/containers/1:jellyfin/restart", []llm.ToolCall{restartJellyfin, radarr}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			conv, _ := e.svc.Create(context.Background(), sam.UserID, "")
			say := func() {
				if code := e.post(t, "messages", conv.ID, `{"text":"no, wait"}`, e.svc.hSend); code != 202 {
					t.Error(code)
				}
			}
			said := false
			e.svc.Tools = &mcp.Server{Doer: spyDoer{e.doer, func(call string) {
				if x.when != "" && !said && strings.HasPrefix(call, x.when) {
					said = true
					say()
				}
			}}}
			e.prov.steps = []func(llm.Request) llm.Msg{func(r llm.Request) llm.Msg {
				if x.when == "" {
					say()
				}
				return calls(x.calls...)(r)
			}}
			e.post(t, "messages", conv.ID, `{"text":"restart jellyfin and radarr"}`, e.svc.hSend)
			e.ended(t, conv.ID)
			if got := e.doer.changes(); len(got) != x.done {
				t.Errorf("done: %v", got)
			}
			if n := e.svc.cards(context.Background(), conv.ID); n != 0 {
				t.Errorf("%d cards still open", n)
			}
			if len(e.prov.reqs) != 2 || !strings.Contains(string(mustJSON(e.prov.reqs[1].Messages)), "no, wait") {
				t.Fatalf("%d requests", len(e.prov.reqs))
			}
			if err := ordered(e.prov.reqs[1].Messages); err != nil {
				t.Error(err)
			}
		})
	}
}

// Written after pressing Confirm and before the change begins: it does not begin.
func TestMessageBeforeAConfirmedCardBegins(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	conv, _ := e.svc.Create(ctx, sam.UserID, "")
	e.prov.steps = []func(llm.Request) llm.Msg{calls(tc("a", "stop_container", `{"container":"1:jellyfin"}`))}
	rec := e.send(t, sam, conv.ID, "stop jellyfin")
	turn, err := e.svc.BeginDecision(ctx, sam, actionID(t, rec))
	if err != nil {
		t.Fatal(err)
	}
	turn.Go(func(ctx context.Context, emit Emit) {
		if err := e.svc.Say(ctx, conv.ID, "no, wait", ""); err != nil {
			t.Error(err)
		}
		turn.Decide(ctx, true, emit)
	})
	e.ended(t, conv.ID)
	last := e.prov.reqs[len(e.prov.reqs)-1].Messages
	if got := e.states(t, sam, conv.ID); len(e.doer.changes()) != 0 || !slices.Contains(got, "stop_container:rejected") || !strings.Contains(string(mustJSON(last)), "no, wait") {
		t.Fatalf("changes %v, calls %v", e.doer.changes(), got)
	}
}

// Stopped before the confirmed change begins: the card waits, and nothing says that
// it was decided.
func TestStopBeforeAConfirmedCardBegins(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	conv, _ := e.svc.Create(ctx, sam.UserID, "")
	e.prov.steps = []func(llm.Request) llm.Msg{calls(tc("a", "stop_container", `{"container":"1:jellyfin"}`))}
	rec := e.send(t, sam, conv.ID, "stop jellyfin")
	turn, err := e.svc.BeginDecision(ctx, sam, actionID(t, rec))
	if err != nil {
		t.Fatal(err)
	}
	in := e.inbox()
	turn.Go(func(ctx context.Context, emit Emit) {
		e.svc.Stop(context.Background(), sam.UserID, conv.ID)
		turn.Decide(ctx, true, emit)
	})
	e.ended(t, conv.ID)
	if n := e.svc.cards(ctx, conv.ID); n != 1 || len(e.doer.changes()) != 0 {
		t.Fatalf("%d cards, changes %v", n, e.doer.changes())
	}
	sent := in.of(sam.UserID)
	for _, ev := range sent {
		if ev["event"] == "error" {
			t.Errorf("%v", ev)
		}
	}
	if end := sent[len(sent)-1]; end["event"] != "done" || end["data"].(map[string]any)["awaiting"] != true {
		t.Errorf("%v", end)
	}
}

// A turn that broke and is continued asks before every change, like one that was
// stopped or cut by a restart.
func TestContinueAfterABreakAsks(t *testing.T) {
	e := newEnv(t)
	conv, _ := e.svc.Create(context.Background(), sam.UserID, "")
	e.prov.steps = []func(llm.Request) llm.Msg{func(llm.Request) llm.Msg { panic("broken") }}
	e.post(t, "messages", conv.ID, `{"text":"restart jellyfin"}`, e.svc.hSend)
	e.ended(t, conv.ID)
	e.prov.steps = []func(llm.Request) llm.Msg{calls(restartJellyfin)}
	if code := e.post(t, "continue", conv.ID, "", e.svc.hContinue); code != 202 {
		t.Fatal(code)
	}
	e.ended(t, conv.ID)
	if got := e.doer.changes(); len(got) != 0 {
		t.Fatalf("no card: %v", got)
	}
}

// A machine that got the order and did not answer: not known whether it was done,
// with a card or without. One that refused it has failed, and nothing else.
func TestNoAnswerIsAnUnknownEnd(t *testing.T) {
	for _, x := range []struct{ code, tool, state string }{
		{"no_answer", "restart_container", "interrupted"}, {"no_answer", "stop_container", "interrupted"},
		{"agent", "restart_container", "failed"}, {"not_connected", "stop_container", "failed"},
	} {
		t.Run(x.code+" "+x.tool, func(t *testing.T) {
			e := newEnv(t)
			conv, _ := e.svc.Create(context.Background(), sam.UserID, "")
			e.doer.post = func(context.Context, string) (int, string) {
				return 502, `{"error":"` + x.code + `","message":"it did not go well"}`
			}
			e.prov.steps = []func(llm.Request) llm.Msg{calls(tc("a", x.tool, `{"container":"1:jellyfin"}`))}
			rec := e.send(t, sam, conv.ID, "restart or stop jellyfin")
			if x.tool == "stop_container" {
				e.post(t, "actions", actionID(t, rec), `{"confirm":true}`, e.svc.hDecide)
				e.ended(t, conv.ID)
			}
			if got := e.states(t, sam, conv.ID); !slices.Contains(got, x.tool+":"+x.state) {
				t.Fatalf("%v", got)
			}
			e.prov.steps = []func(llm.Request) llm.Msg{calls(restartJellyfin)}
			e.send(t, sam, conv.ID, "how is jellyfin?")
			if got := e.doer.changes(); (len(got) == 1) != (x.state == "interrupted") {
				t.Errorf("sent again: %v", got)
			}
		})
	}
}

// The summary of the house names no target of a tool that has none.
func TestCardWithoutATargetDoesNotWarnOfTheHouse(t *testing.T) {
	e := newEnv(t)
	admin := sam
	admin.Scopes = []string{"read", "logs", "admin"}
	e.svc.House = func(context.Context, caller.Caller, string) string { return llm.Wrap("house", "jellyfin") }
	conv, _ := e.svc.Create(context.Background(), admin.UserID, "")
	e.prov.steps = []func(llm.Request) llm.Msg{calls(tc("a", "scan_network", `{}`))}
	rec := e.send(t, admin, conv.ID, "scan the network")
	if act := rec.find("confirm")[0]["call"].(map[string]any)["action"].(map[string]any); act["tainted"] == true {
		t.Errorf("it warns of nothing: %v", act)
	}
}
