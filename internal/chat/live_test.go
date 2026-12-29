package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/notify"
)

// provFunc answers with a function that sees the context of the request.
type provFunc func(ctx context.Context, r llm.Request, onText func(string)) (llm.Msg, error)

func (f provFunc) Stream(ctx context.Context, r llm.Request, onText func(string)) (llm.Msg, error) {
	return f(ctx, r, onText)
}

// inbox is what the hub sends to each person.
type inbox struct {
	mu   sync.Mutex
	sent map[int64][]map[string]any
}

func (e *env) inbox() *inbox {
	in := &inbox{sent: map[int64][]map[string]any{}}
	e.svc.PublishTo = func(user int64, typ string, data any) {
		in.mu.Lock()
		defer in.mu.Unlock()
		in.sent[user] = append(in.sent[user], data.(map[string]any))
	}
	return in
}

func (in *inbox) of(user int64) []map[string]any {
	in.mu.Lock()
	defer in.mu.Unlock()
	return append([]map[string]any(nil), in.sent[user]...)
}

// post calls the API as sam with a request that ends as soon as it is answered,
// as when the page is closed.
func (e *env) post(t *testing.T, what string, id int64, body string, h func(http.ResponseWriter, *http.Request, caller.Caller)) int {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := httptest.NewRequestWithContext(ctx, "POST", "/"+what, strings.NewReader(body))
	r.SetPathValue("id", fmt.Sprint(id))
	w := httptest.NewRecorder()
	h(w, r, sam)
	return w.Code
}

func within(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out: " + what)
		}
	}
}

func (e *env) ended(t *testing.T, conv int64) []Message {
	t.Helper()
	within(t, "the turn ends", func() bool { return e.svc.running(conv) == nil })
	_, msgs, err := e.svc.Get(context.Background(), sam.UserID, conv)
	if err != nil {
		t.Fatal(err)
	}
	return msgs
}

func answersWith(text string) func(llm.Request) llm.Msg {
	return func(llm.Request) llm.Msg { return llm.Msg{Role: "assistant", Text: text} }
}

var restartJellyfin = tc("r1", "restart_container", `{"container":"1:jellyfin"}`)

// The page that asked goes away; another one, opened midway, sees what there is and
// the rest live, and nobody else hears of it.
func TestTurnOutlivesItsPage(t *testing.T) {
	e := newEnv(t)
	in := e.inbox()
	half, rest := make(chan bool), make(chan bool)
	e.svc.Provider = func() (llm.Provider, Info) {
		return provFunc(func(ctx context.Context, r llm.Request, onText func(string)) (llm.Msg, error) {
			onText("All ")
			close(half)
			select {
			case <-rest:
			case <-ctx.Done():
				return llm.Msg{}, ctx.Err()
			}
			onText("is well")
			return llm.Msg{Role: "assistant", Text: "All is well"}, nil
		}), Info{Enabled: true, Provider: "openai", Model: "m"}
	}
	conv, _ := e.svc.Create(context.Background(), sam.UserID, "")
	if code := e.post(t, "messages", conv.ID, `{"text":"how are things?"}`, e.svc.hSend); code != 202 {
		t.Fatal(code)
	}
	<-half
	c, msgs, turn, err := e.svc.Open(context.Background(), sam.UserID, conv.ID)
	if err != nil || turn == nil || !c.Running {
		t.Fatalf("%+v %+v %v", c, turn, err)
	}
	seen := msgs[len(msgs)-1].Text
	if len(msgs) != 2 || !strings.HasPrefix(seen, "All") {
		t.Fatalf("midway %+v", msgs)
	}
	close(rest)
	msgs = e.ended(t, conv.ID)
	if len(msgs) != 2 || msgs[1].Text != "All is well" || msgs[1].Error != nil {
		t.Fatalf("at the end %+v", msgs)
	}
	last := ""
	for i, ev := range in.of(sam.UserID) {
		if ev["seq"] != i+1 || ev["turn"] != turn.ID {
			t.Fatalf("event %d: %v", i, ev)
		}
		last = ev["event"].(string)
		if ev["seq"].(int) > turn.Seq && last == "delta" {
			seen += ev["data"].(map[string]any)["text"].(string)
		}
	}
	if seen != "All is well" || last != "done" || len(in.of(robin.UserID)) != 0 {
		t.Fatalf("followed %q, last %q, robin got %v", seen, last, in.of(robin.UserID))
	}
	if _, _, turn, _ := e.svc.Open(context.Background(), sam.UserID, conv.ID); turn != nil {
		t.Fatal("the turn is still there")
	}
}

func TestStopCutsTheModel(t *testing.T) {
	e := newEnv(t)
	began, cut := make(chan bool), make(chan bool)
	first := true
	e.svc.Provider = func() (llm.Provider, Info) {
		return provFunc(func(ctx context.Context, r llm.Request, onText func(string)) (llm.Msg, error) {
			if !first {
				return e.prov.Stream(ctx, r, onText)
			}
			first = false
			onText("I am ")
			close(began)
			<-ctx.Done()
			close(cut)
			return llm.Msg{}, ctx.Err()
		}), Info{Enabled: true, Provider: "openai", Model: "m"}
	}
	conv, _ := e.svc.Create(context.Background(), sam.UserID, "")
	e.post(t, "messages", conv.ID, `{"text":"look at everything"}`, e.svc.hSend)
	<-began
	if err := e.svc.Stop(context.Background(), robin.UserID, conv.ID); err == nil {
		t.Fatal("somebody else stopped it")
	}
	if code := e.post(t, "stop", conv.ID, "", e.svc.hStop); code != 200 {
		t.Fatal(code)
	}
	<-cut
	msgs := e.ended(t, conv.ID)
	if m := msgs[len(msgs)-1]; m.Error == nil || *m.Error != errStopped || m.Text != "I am " {
		t.Fatalf("%+v", m)
	}
	if code := e.post(t, "continue", conv.ID, "", e.svc.hContinue); code != 202 {
		t.Fatal(code)
	}
	msgs = e.ended(t, conv.ID)
	if m := msgs[len(msgs)-1]; m.Text != "fin" || m.Error != nil {
		t.Fatalf("continued %+v", m)
	}
	asked := e.prov.reqs[0].Messages
	if m := asked[len(asked)-1]; m.Role != "user" || m.Text != GoOn {
		t.Fatalf("asked %+v", asked)
	}
	// An answer that ended well has nothing to continue.
	if code := e.post(t, "continue", conv.ID, "", e.svc.hContinue); code != 409 {
		t.Fatal(code)
	}
}

// Stopped during a change: it ends and is kept, and what came after does not begin.
func TestStopDuringAChange(t *testing.T) {
	e := newEnv(t)
	began, free := make(chan bool), make(chan bool)
	var cut error
	e.doer.post = func(ctx context.Context, path string) (int, string) {
		close(began)
		<-free
		cut = ctx.Err()
		return 200, `{"ok":true}`
	}
	e.prov.steps = []func(llm.Request) llm.Msg{calls(restartJellyfin, tc("r2", "list_services", `{}`))}
	conv, _ := e.svc.Create(context.Background(), sam.UserID, "")
	e.post(t, "messages", conv.ID, `{"text":"restart jellyfin and look at the services"}`, e.svc.hSend)
	<-began
	e.post(t, "stop", conv.ID, "", e.svc.hStop)
	close(free)
	msgs := e.ended(t, conv.ID)
	m := msgs[len(msgs)-1]
	if cut != nil || len(e.doer.changes()) != 1 || len(e.prov.reqs) != 1 {
		t.Fatalf("cut %v, changes %v, %d requests", cut, e.doer.changes(), len(e.prov.reqs))
	}
	if len(m.Tools) != 2 || m.Tools[0].State != "ran" || m.Error == nil || *m.Error != errStopped {
		t.Fatalf("%+v", m)
	}
}

// What the person writes midway goes before the next step, counts as said by them
// and does not start the count of changes again.
func TestMessageMidway(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	conv, _ := e.svc.Create(ctx, sam.UserID, "")
	say := func(text string, then func(llm.Request) llm.Msg) func(llm.Request) llm.Msg {
		return func(r llm.Request) llm.Msg {
			if code := e.post(t, "messages", conv.ID, `{"text":"`+text+`"}`, e.svc.hSend); code != 202 {
				t.Errorf("midway: %d", code)
			}
			return then(r)
		}
	}
	restart := func(name string) func(llm.Request) llm.Msg {
		return calls(tc("r-"+name, "restart_container", `{"container":"1:`+name+`"}`))
	}
	e.prov.steps = []func(llm.Request) llm.Msg{
		say("better restart jellyfin, sonarr, radarr and lidarr", calls(tc("a", "list_services", `{}`))),
		restart("jellyfin"), restart("sonarr"), restart("radarr"),
		say("go on", restart("lidarr")),
	}
	e.post(t, "messages", conv.ID, `{"text":"what is there?"}`, e.svc.hSend)
	msgs := e.ended(t, conv.ID)

	second := e.prov.reqs[1].Messages
	if n := len(second); second[n-1].Role != "user" || !strings.Contains(second[n-1].Text, "better restart") || second[n-2].Role != "tool" {
		t.Fatalf("the second request %+v", second)
	}
	// The outside text of list_services did not turn them into cards: they are in
	// what the person asked for. The fourth is a card, message or not.
	if got := e.doer.changes(); len(got) != 3 {
		t.Fatalf("changes %v", got)
	}
	var roles []string
	for _, m := range msgs {
		roles = append(roles, m.Role)
	}
	if strings.Contains(strings.Join(roles, " "), "queued") || strings.Join(roles[:4], " ") != "user assistant user assistant" {
		t.Fatalf("%v", roles)
	}
	if n := e.svc.cards(ctx, conv.ID); n != 0 {
		t.Fatalf("%d cards open after the person wrote", n)
	}
}

// restarted is the service of a hub that starts on what another one left.
func (e *env) restarted() *Service {
	s := &Service{DB: e.svc.DB, Tools: e.svc.Tools, Provider: e.svc.Provider, Now: e.svc.Now, Agents: e.svc.Agents}
	s.Recover(context.Background())
	return s
}

// A restart in the middle of a change, both one done on its own and one confirmed:
// it is not done again, nor on continuing, without a card.
func TestRestartDuringAChange(t *testing.T) {
	for _, confirmed := range []bool{false, true} {
		t.Run(fmt.Sprint("confirmed=", confirmed), func(t *testing.T) {
			e := newEnv(t)
			ctx := context.Background()
			conv, _ := e.svc.Create(ctx, sam.UserID, "")
			began, die := make(chan bool), make(chan bool)
			e.doer.post = func(ctx context.Context, path string) (int, string) {
				close(began)
				<-die
				return 200, `{"ok":true}`
			}
			change := restartJellyfin
			if confirmed {
				change = tc("s1", "stop_container", `{"container":"1:jellyfin"}`)
			}
			e.prov.steps = []func(llm.Request) llm.Msg{calls(change)}
			var card int64
			if confirmed {
				card = actionID(t, e.send(t, sam, conv.ID, "stop jellyfin"))
				if code := e.post(t, "actions", card, `{"confirm":true}`, e.svc.hDecide); code != 202 {
					t.Fatal(code)
				}
			} else {
				e.post(t, "messages", conv.ID, `{"text":"restart jellyfin"}`, e.svc.hSend)
			}
			<-began

			hub := e.restarted()
			_, msgs, turn, _ := hub.Open(ctx, sam.UserID, conv.ID)
			m := msgs[len(msgs)-1]
			if turn != nil || m.Error == nil || *m.Error != errRestart || m.Tools[0].State != "interrupted" {
				t.Fatalf("%+v %+v", turn, m)
			}
			if confirmed {
				if _, err := hub.BeginDecision(ctx, sam, card); err != ErrDecided {
					t.Fatalf("the card can be used again: %v", err)
				}
			}
			hub.Recover(ctx) // a second start changes nothing
			if n := len(e.doer.changes()); n != 1 {
				t.Fatalf("%d changes", n)
			}

			// The model proposes the same on continuing: the person decides.
			e.prov.steps = []func(llm.Request) llm.Msg{calls(tc("again", change.Name, string(change.Args)))}
			next, err := hub.BeginContinue(ctx, sam, conv.ID)
			if err != nil {
				t.Fatal(err)
			}
			rec := &recorder{}
			next.Continue(ctx, rec.emit)
			next.Release()
			if len(e.doer.changes()) != 1 || len(rec.find("confirm")) != 1 {
				t.Fatalf("changes %v, %v", e.doer.changes(), rec.events)
			}
			close(die)
			e.ended(t, conv.ID)
		})
	}
}

// A restart before the model answered leaves the question, and a card that nobody
// had answered goes on waiting.
func TestRestartElsewhere(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	conv, _ := e.svc.Create(ctx, sam.UserID, "")
	turn, _ := e.svc.Begin(ctx, sam, conv.ID)
	die := make(chan bool)
	turn.Go(func(context.Context, Emit) { <-die })
	e.svc.insert(ctx, conv.ID, "user", "hello", "")
	e.svc.Say(ctx, conv.ID, "and the disks", "")
	hub := e.restarted()
	close(die)
	_, msgs, _ := hub.Get(ctx, sam.UserID, conv.ID)
	if len(msgs) != 3 || msgs[1].Error == nil || msgs[2].Role != "user" {
		t.Fatalf("%+v", msgs)
	}

	conv, _ = e.svc.Create(ctx, sam.UserID, "")
	e.prov.steps = []func(llm.Request) llm.Msg{calls(tc("s", "stop_container", `{"container":"1:jellyfin"}`))}
	card := actionID(t, e.send(t, sam, conv.ID, "stop jellyfin"))
	hub = e.restarted()
	if next, err := hub.BeginDecision(ctx, sam, card); err != nil {
		t.Fatal(err)
	} else {
		next.Release()
	}
}

// Two tabs confirm the same card at once: the change is done once.
func TestTwoTabsConfirm(t *testing.T) {
	e := newEnv(t)
	conv, _ := e.svc.Create(context.Background(), sam.UserID, "")
	e.prov.steps = []func(llm.Request) llm.Msg{calls(tc("s", "stop_container", `{"container":"1:jellyfin"}`))}
	card := actionID(t, e.send(t, sam, conv.ID, "stop jellyfin"))
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { e.post(t, "actions", card, `{"confirm":true}`, e.svc.hDecide) })
	}
	wg.Wait()
	e.ended(t, conv.ID)
	if got := e.doer.changes(); len(got) != 1 {
		t.Fatalf("changes %v", got)
	}
}

func TestNotice(t *testing.T) {
	for name, tt := range map[string]struct {
		takes      time.Duration
		card, seen bool
		want       string
	}{
		"long":          {takes: 2 * time.Minute, want: "chat.done"},
		"long, seen":    {takes: 2 * time.Minute, seen: true},
		"short":         {takes: 5 * time.Second},
		"short, a card": {takes: 5 * time.Second, card: true, want: "chat.confirm"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			var clock sync.Mutex
			now := e.now
			e.svc.Now = func() time.Time { clock.Lock(); defer clock.Unlock(); return now }
			e.svc.SeenTime = 50 * time.Millisecond
			got := make(chan notify.Notification, 4)
			e.svc.Notify = func(n notify.Notification) { got <- n }
			conv, _ := e.svc.Create(context.Background(), sam.UserID, "")
			e.prov.steps = []func(llm.Request) llm.Msg{func(r llm.Request) llm.Msg {
				clock.Lock()
				now = now.Add(tt.takes)
				clock.Unlock()
				if tt.card {
					return calls(tc("s", "stop_container", `{"container":"1:jellyfin"}`))(r)
				}
				return answersWith("done")(r)
			}}
			e.send(t, sam, conv.ID, "stop jellyfin")
			if tt.seen {
				if code := e.post(t, "seen", conv.ID, "", e.svc.hSeen); code != 200 {
					t.Fatal(code)
				}
			}
			kind := ""
			select {
			case n := <-got:
				kind = n.Kind
				if n.Click != fmt.Sprintf("/chat/%d", conv.ID) || strings.Contains(n.Title+n.Message, "jellyfin") {
					t.Fatalf("%+v", n)
				}
			case <-time.After(200 * time.Millisecond):
			}
			if kind != tt.want {
				t.Fatalf("got %q", kind)
			}
		})
	}
}

// The summary has a place in the request and nowhere else, and what it names is
// not said by the person.
func TestHouseIsNotThePerson(t *testing.T) {
	e := newEnv(t)
	e.svc.House = func(ctx context.Context, c caller.Caller, page string) string {
		return "[Farranest] " + llm.Wrap("house", "jellyfin "+page)
	}
	conv, _ := e.svc.Create(context.Background(), sam.UserID, "")
	e.prov.steps = []func(llm.Request) llm.Msg{calls(restartJellyfin)}
	turn, _ := e.svc.Begin(context.Background(), sam, conv.ID)
	rec := &recorder{}
	turn.Send(context.Background(), "tidy up", "/containers?q=private", rec.emit)
	turn.Release()
	if len(e.doer.changes()) != 0 || len(rec.find("confirm")) != 1 {
		t.Fatalf("changes %v", e.doer.changes())
	}
	asked := e.prov.reqs[0].Messages
	text := asked[len(asked)-1].Text
	if !strings.Contains(text, "jellyfin /containers\n") || !strings.HasSuffix(text, "\ntidy up") {
		t.Fatalf("%q", text)
	}
	_, msgs, _ := e.svc.Get(context.Background(), sam.UserID, conv.ID)
	if msgs[0].Text != "tidy up" {
		t.Fatalf("kept %q", msgs[0].Text)
	}
}

type doerFunc func(path string) (int, string)

func (f doerFunc) Do(ctx context.Context, c caller.Caller, method, path string, body any, h map[string]string) (int, json.RawMessage, error) {
	code, out := f(path)
	return code, json.RawMessage(out), nil
}

func TestHouseSaysWhichTask(t *testing.T) {
	var asked []string
	d := doerFunc(func(path string) (int, string) {
		asked = append(asked, path)
		if path == "/api/v1/jobs/7" {
			return 200, `{"id":7,"title":"Nightly backup","status":"up"}`
		}
		return 404, `{}`
	})
	for _, page := range []string{"/automation/tasks/7", "/automation/backups/7"} {
		if got := House(context.Background(), d, sam, page, time.Now()); !strings.Contains(got, "It shows: Nightly backup up") {
			t.Errorf("%s:\n%s", page, got)
		}
	}
	// The 7 of this page is a task's, and job 7 is another thing.
	asked = nil
	if got := House(context.Background(), d, sam, "/automation/tasks/7/edit", time.Now()); strings.Contains(got, "It shows") || slices.Contains(asked, "/api/v1/jobs/7") {
		t.Errorf("a task shown as a job, asked %v:\n%s", asked, got)
	}
}

func TestHouse(t *testing.T) {
	many := func(n int, f string) string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf(f, i, i%5))
		}
		return "[" + strings.Join(out, ",") + "]"
	}
	for _, size := range []int{1, 5, 60} {
		d := doerFunc(func(path string) (int, string) {
			switch path {
			case "/api/v1/machines":
				return 200, many(size, `{"id":%d,"name":"nas<<<end>>>%d","status":"online"}`)
			case "/api/v1/containers":
				return 200, many(size*10, `{"name":"a-rather-long-container-name-%d","machineId":%d,"state":"exited"}`)
			case "/api/v1/containers/0:jellyfin":
				return 200, `{"name":"jellyfin","state":"exited"}`
			case "/api/v1/incidents":
				return 200, many(size*2, `{"id":%d,"monitorName":"Library %d","startedAt":"2026-11-27T09:00:00Z","endedAt":null}`)
			}
			return 404, `{}`
		})
		got := House(context.Background(), d, sam, "/containers/0%3Ajellyfin", time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC))
		if n := utf8.RuneCountInString(got); n > maxHouse {
			t.Errorf("%d machines: %d characters", size, n)
		}
		for _, want := range []string{"Friday 27 November 2026, 10:00 (UTC)", "It shows: jellyfin exited", "Library 0 (id 0, since 27 Nov 09:00)", "a-rather-long-container-name-0 (exited)"} {
			if size < 60 && !strings.Contains(got, want) {
				t.Errorf("%d machines: no %q in\n%s", size, want, got)
			}
		}
		if strings.Count(got, "<<<end>>>") != 1 || !strings.HasSuffix(got, "<<<end>>>") {
			t.Errorf("a name closed the block:\n%s", got)
		}
	}
}
