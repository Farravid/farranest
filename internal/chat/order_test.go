package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/mcp"
)

// ordered: every answer with calls is followed at once by the result of each, which
// is what the OpenAI and Anthropic APIs ask for.
func ordered(msgs []llm.Msg) error {
	for i, m := range msgs {
		if len(m.Calls) == 0 {
			continue
		}
		want := map[string]bool{}
		for _, c := range m.Calls {
			want[c.ID] = true
		}
		j := i + 1
		for ; j < len(msgs) && msgs[j].Role == "tool"; j++ {
			delete(want, msgs[j].CallID)
		}
		if len(want) > 0 {
			var seq []string
			for _, x := range msgs {
				seq = append(seq, x.Role+"("+x.CallID+")")
			}
			return fmt.Errorf("calls %v without their result right after: %v", want, seq)
		}
	}
	for i := 1; i < len(msgs); i++ {
		if msgs[i].Role == "user" && msgs[i-1].Role == "user" {
			return fmt.Errorf("two user messages in a row: %q, %q", msgs[i-1].Text, msgs[i].Text)
		}
	}
	return nil
}

// They write while the model is thinking, and its answer brings a card.
func TestMessageBeforeACard(t *testing.T) {
	e := newEnv(t)
	conv, _ := e.svc.Create(context.Background(), sam.UserID, "")
	e.prov.steps = []func(llm.Request) llm.Msg{func(r llm.Request) llm.Msg {
		e.post(t, "messages", conv.ID, `{"text":"better not"}`, e.svc.hSend)
		return calls(tc("s", "stop_container", `{"container":"1:jellyfin"}`))(r)
	}}
	e.post(t, "messages", conv.ID, `{"text":"stop jellyfin"}`, e.svc.hSend)
	e.ended(t, conv.ID)
	if err := ordered(e.prov.reqs[1].Messages); err != nil {
		t.Errorf("same turn: %v", err)
	}
	e.send(t, sam, conv.ID, "and now?")
	if err := ordered(e.prov.reqs[len(e.prov.reqs)-1].Messages); err != nil {
		t.Errorf("next turn: %v", err)
	}
}

// Two cards in one answer; they confirm the first and write while it runs.
func TestMessageWhileACardRuns(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	conv, _ := e.svc.Create(ctx, sam.UserID, "")
	e.prov.steps = []func(llm.Request) llm.Msg{calls(
		tc("a", "stop_container", `{"container":"1:jellyfin"}`), tc("b", "stop_container", `{"container":"1:sonarr"}`))}
	rec := e.send(t, sam, conv.ID, "stop jellyfin and sonarr")
	cards := rec.find("confirm")
	if len(cards) != 2 {
		t.Fatal(rec.events)
	}
	id := int64(cards[0]["call"].(map[string]any)["action"].(map[string]any)["id"].(float64))
	began, free := make(chan bool), make(chan bool)
	e.doer.post = func(context.Context, string) (int, string) { close(began); <-free; return 200, `{"ok":true}` }
	e.post(t, "actions", id, `{"confirm":true}`, e.svc.hDecide)
	<-began
	if code := e.post(t, "messages", conv.ID, `{"text":"leave sonarr alone"}`, e.svc.hSend); code != 202 {
		t.Fatal(code)
	}
	close(free)
	msgs := e.ended(t, conv.ID)
	if m := msgs[len(msgs)-1]; m.Role == "queued" {
		t.Errorf("the turn ended and %q is still queued; %d cards open, %d requests", m.Text, e.svc.cards(ctx, conv.ID), len(e.prov.reqs))
	}
	e.doer.post = nil
	// Another message, a whole turn later: does the model ever read it?
	e.send(t, sam, conv.ID, "how is it going?")
	b, _ := json.Marshal(e.prov.reqs[len(e.prov.reqs)-1].Messages)
	if !strings.Contains(string(b), "leave sonarr alone") {
		t.Errorf("the model never read it")
	}
}

// Several pages read the list while turns begin and end: with the few connections
// there are, a lock held while the database works stops everything for good.
func TestListsWhileTurnsRun(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for range 30 {
		e.svc.Create(ctx, sam.UserID, "x")
	}
	conv, _ := e.svc.Create(ctx, sam.UserID, "")
	var n atomic.Int64
	for range 6 {
		go func() {
			for ctx.Err() == nil {
				e.svc.List(ctx, sam.UserID)
				n.Add(1)
			}
		}()
	}
	go func() {
		for ctx.Err() == nil {
			if turn, err := e.svc.Begin(ctx, sam, conv.ID); err == nil {
				turn.Release()
			}
			n.Add(1)
		}
	}()
	time.Sleep(4 * time.Second)
	was := n.Load()
	within(t, "something moves", func() bool { return n.Load() > was+10 })
}

// As the web does it: every "chat" event makes each open page read the list.
func TestListsOnEvents(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for range 30 {
		e.svc.Create(ctx, sam.UserID, "x")
	}
	e.svc.Publish = func(string, any) {
		for range 6 {
			go e.svc.List(ctx, sam.UserID)
		}
	}
	for i := range 150 {
		conv, _ := e.svc.Create(ctx, sam.UserID, "")
		if code := e.post(t, "messages", conv.ID, `{"text":"hi"}`, e.svc.hSend); code != 202 {
			t.Fatal(code)
		}
		for end := time.Now().Add(8 * time.Second); ; time.Sleep(time.Millisecond) {
			free := make(chan bool, 1)
			go func() { free <- e.svc.running(conv.ID) == nil }()
			select {
			case ok := <-free:
				if ok {
					goto next
				}
			case <-time.After(8 * time.Second):
				t.Fatalf("turn %d: the chat is locked; pool %+v", i, e.svc.DB.Stats())
			}
			if time.Now().After(end) {
				t.Fatalf("turn %d does not end; pool %+v", i, e.svc.DB.Stats())
			}
		}
	next:
	}
}

// After a restart in the middle of a change the person writes "go on" in the box
// instead of pressing Continue.
func TestWritingAfterARestart(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	conv, _ := e.svc.Create(ctx, sam.UserID, "")
	began, die := make(chan bool, 9), make(chan bool)
	e.doer.post = func(context.Context, string) (int, string) { began <- true; <-die; return 200, `{"ok":true}` }
	e.prov.steps = []func(llm.Request) llm.Msg{calls(restartJellyfin)}
	e.post(t, "messages", conv.ID, `{"text":"restart jellyfin"}`, e.svc.hSend)
	<-began
	hub := e.restarted()
	close(die)
	e.ended(t, conv.ID)
	e.prov.steps = []func(llm.Request) llm.Msg{calls(tc("again", "restart_container", `{"container":"1:jellyfin"}`))}
	turn, err := hub.Begin(ctx, sam, conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	turn.Send(ctx, "go on", "", rec.emit)
	turn.Release()
	if n := len(e.doer.changes()); n != 1 {
		t.Errorf("the change that may have been done was done again without a card: %v", e.doer.changes())
	}
}

type heldDoer struct {
	caller.Doer
	began, free chan bool
}

func (d heldDoer) Do(ctx context.Context, c caller.Caller, method, path string, body any, h map[string]string) (int, json.RawMessage, error) {
	if strings.HasPrefix(path, "/api/v1/services") {
		d.began <- true
		<-d.free
	}
	return d.Doer.Do(ctx, c, method, path, body, h)
}

// A restart with a card open and a message queued behind it.
func TestRestartWithCardAndMessage(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	d := heldDoer{e.doer, make(chan bool, 1), make(chan bool)}
	e.svc.Tools = &mcp.Server{Doer: d}
	conv, _ := e.svc.Create(ctx, sam.UserID, "")
	e.prov.steps = []func(llm.Request) llm.Msg{calls(tc("s", "stop_container", `{"container":"1:jellyfin"}`), tc("l", "list_services", `{}`))}
	e.post(t, "messages", conv.ID, `{"text":"stop jellyfin"}`, e.svc.hSend)
	<-d.began
	e.post(t, "messages", conv.ID, `{"text":"no, leave it"}`, e.svc.hSend)
	e.svc.Tools = &mcp.Server{Doer: e.doer}
	hub := e.restarted()
	_, msgs, _ := hub.Get(ctx, sam.UserID, conv.ID)
	var card int64
	for _, m := range msgs {
		t.Logf("%s %q %+v", m.Role, m.Text, m.Tools)
		for _, v := range m.Tools {
			if v.State == "pending" {
				card = v.Action.ID
			}
		}
	}
	if card != 0 {
		t.Errorf("the card still waits though they wrote after it")
		e.prov.reqs = nil
		turn, err := hub.BeginDecision(ctx, sam, card)
		if err != nil {
			t.Fatal(err)
		}
		turn.Decide(ctx, false, (&recorder{}).emit)
		turn.Release()
		if err := ordered(e.prov.reqs[0].Messages); err != nil {
			t.Error(err)
		}
	}
	close(d.free)
}

// Stopped with a message queued, and then they write another.
func TestStopWithAMessageQueued(t *testing.T) {
	e := newEnv(t)
	conv, _ := e.svc.Create(context.Background(), sam.UserID, "")
	began := make(chan bool)
	first := true
	e.svc.Provider = func() (llm.Provider, Info) {
		return provFunc(func(ctx context.Context, r llm.Request, onText func(string)) (llm.Msg, error) {
			if !first {
				return e.prov.Stream(ctx, r, onText)
			}
			first = false
			close(began)
			<-ctx.Done()
			return llm.Msg{}, ctx.Err()
		}), Info{Enabled: true, Provider: "openai", Model: "m"}
	}
	e.post(t, "messages", conv.ID, `{"text":"look at everything"}`, e.svc.hSend)
	<-began
	e.post(t, "messages", conv.ID, `{"text":"only the disks"}`, e.svc.hSend)
	e.post(t, "stop", conv.ID, "", e.svc.hStop)
	e.ended(t, conv.ID)
	e.send(t, sam, conv.ID, "well, the network")
	if err := ordered(e.prov.reqs[0].Messages); err != nil {
		t.Error(err)
	}
}

// Only the summary of the house keeps a change from going without asking.
func TestCardOfTheHouseWarns(t *testing.T) {
	e := newEnv(t)
	e.svc.House = func(context.Context, caller.Caller, string) string { return llm.Wrap("house", "jellyfin") }
	conv, _ := e.svc.Create(context.Background(), sam.UserID, "")
	e.prov.steps = []func(llm.Request) llm.Msg{calls(restartJellyfin)}
	rec := e.send(t, sam, conv.ID, "tidy up")
	act := rec.find("confirm")[0]["call"].(map[string]any)["action"].(map[string]any)
	if act["tainted"] != true {
		t.Errorf("the card does not warn: %v", act)
	}
}

// Seven tabs doing everything at once, against the race detector.
func TestTogether(t *testing.T) {
	e := newEnv(t)
	e.inbox()
	ctx := context.Background()
	e.svc.Provider = func() (llm.Provider, Info) {
		return provFunc(func(ctx context.Context, r llm.Request, onText func(string)) (llm.Msg, error) {
			onText("a")
			time.Sleep(time.Millisecond)
			if len(r.Messages)%3 == 0 && len(r.Tools) > 0 {
				return calls(tc(fmt.Sprint("c", time.Now().UnixNano()), "stop_container", `{"container":"1:jellyfin"}`))(r), ctx.Err()
			}
			return llm.Msg{Role: "assistant", Text: "a"}, ctx.Err()
		}), Info{Enabled: true, Provider: "openai", Model: "m"}
	}
	conv, _ := e.svc.Create(ctx, sam.UserID, "")
	var wg sync.WaitGroup
	stop := time.Now().Add(3 * time.Second)
	run := func(f func()) {
		wg.Go(func() {
			for time.Now().Before(stop) {
				f()
				time.Sleep(2 * time.Millisecond)
			}
		})
	}
	run(func() { e.post(t, "messages", conv.ID, `{"text":"x"}`, e.svc.hSend) })
	run(func() { e.post(t, "messages", conv.ID, `{"text":"y"}`, e.svc.hSend) })
	run(func() { time.Sleep(20 * time.Millisecond); e.post(t, "stop", conv.ID, "", e.svc.hStop) })
	run(func() { e.post(t, "continue", conv.ID, "", e.svc.hContinue) })
	run(func() {
		_, msgs, _, _ := e.svc.Open(ctx, sam.UserID, conv.ID)
		for _, m := range msgs {
			for _, v := range m.Tools {
				if v.State == "pending" && v.Action != nil {
					e.post(t, "actions", v.Action.ID, `{"confirm":true}`, e.svc.hDecide)
				}
			}
		}
	})
	wg.Wait()
	msgs := e.ended(t, conv.ID)
	queued := 0
	for _, m := range msgs {
		if m.Role == "queued" {
			queued++
		}
	}
	if queued > 0 {
		t.Errorf("%d of %d messages stay queued with no turn", queued, len(msgs))
	}
	var dup int
	e.svc.DB.QueryRow(`SELECT count(*) FROM (SELECT call_id FROM chat_messages WHERE role='tool' GROUP BY call_id HAVING count(*)>1)`).Scan(&dup)
	var confirmed int
	e.svc.DB.QueryRow(`SELECT count(*) FROM chat_actions WHERE state='confirmed'`).Scan(&confirmed)
	if n := len(e.doer.changes()); n != confirmed || dup > 0 {
		t.Errorf("%d changes for %d confirmed cards; %d results twice", n, confirmed, dup)
	}
}

// A person who writes, stops, confirms, cancels and continues at any moment, and a
// hub that restarts in the middle: whatever the order, the model gets every call with
// its result behind, what they wrote after it and joined, and all that they wrote.
func TestAnyOrder(t *testing.T) {
	for seed := range uint64(60) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) { t.Parallel(); anyOrder(t, rand.New(rand.NewPCG(seed, 1))) })
	}
}

func anyOrder(t *testing.T, rnd *rand.Rand) {
	e := newEnv(t)
	ctx := context.Background()
	// What the hub is doing when it is held; a hub that dies there does nothing more.
	held := make(chan chan bool)
	var mu sync.Mutex // rnd, reqs, calm, log
	calm := false
	var reqs []llm.Request
	var log []string
	hold := func(ctx context.Context) {
		mu.Lock()
		wait := !calm && rnd.IntN(2) == 0
		mu.Unlock()
		if !wait {
			return
		}
		goOn := make(chan bool)
		select {
		case held <- goOn:
			if !<-goOn {
				goruntime.Goexit()
			}
		case <-ctx.Done():
		}
	}
	e.doer.post = func(ctx context.Context, path string) (int, string) {
		hold(context.WithoutCancel(ctx))
		return 200, `{"ok":true}`
	}
	e.svc.Provider = func() (llm.Provider, Info) {
		return provFunc(func(ctx context.Context, r llm.Request, onText func(string)) (llm.Msg, error) {
			mu.Lock()
			reqs = append(reqs, r)
			kind := rnd.IntN(6)
			if calm {
				kind = 9
			}
			mu.Unlock()
			hold(ctx)
			if ctx.Err() != nil {
				return llm.Msg{}, ctx.Err()
			}
			// Always the same ids, as some servers give them.
			read, card := tc("c0", "list_services", `{}`), tc("c1", "stop_container", `{"container":"1:jellyfin"}`)
			switch kind {
			case 0:
				return calls(read)(r), nil
			case 1:
				return calls(card)(r), nil
			case 2:
				return calls(card, read, tc("c2", "stop_container", `{"container":"1:sonarr"}`))(r), nil
			case 3:
				return calls(tc("c1", "restart_container", `{"container":"1:radarr"}`))(r), nil
			}
			return llm.Msg{Role: "assistant", Text: "ok"}, nil
		}), Info{Enabled: true, Provider: "openai", Model: "m"}
	}
	conv, _ := e.svc.Create(ctx, sam.UserID, "")
	var at chan bool // the hub is held here
	settle := func() {
		for end := time.Now().Add(20 * time.Second); at == nil && e.svc.running(conv.ID) != nil; {
			select {
			case at = <-held:
			case <-time.After(time.Millisecond):
			}
			if time.Now().After(end) {
				t.Fatal("the turn does not end: ", log)
			}
		}
	}
	free := func(alive bool) {
		if at != nil {
			at <- alive
			at = nil
		}
	}
	var said []string
	write := func() {
		text := fmt.Sprintf("<%d>", len(said))
		if code := e.post(t, "messages", conv.ID, `{"text":"`+text+`"}`, e.svc.hSend); code == 202 {
			said = append(said, text)
		} else if code != 409 {
			t.Fatal(code)
		}
	}
	card := func() (id int64) {
		e.svc.DB.QueryRow(`SELECT id FROM chat_actions WHERE state='pending' ORDER BY id LIMIT 1`).Scan(&id)
		return id
	}
	for range 14 {
		settle()
		mu.Lock()
		op := []string{"write", "write", "stop", "confirm", "confirm", "cancel", "continue", "restart", "go on", "go on"}[rnd.IntN(10)]
		mu.Unlock()
		log = append(log, op)
		switch op {
		case "write":
			write()
		case "stop":
			e.post(t, "stop", conv.ID, "", e.svc.hStop)
		case "confirm", "cancel":
			if id := card(); id != 0 {
				e.post(t, "actions", id, fmt.Sprintf(`{"confirm":%v}`, op == "confirm"), e.svc.hDecide)
			}
		case "continue":
			e.post(t, "continue", conv.ID, "", e.svc.hContinue)
		case "go on":
			free(true)
		case "restart":
			old, dying := e.svc, at != nil
			next := e.restarted()
			free(false)
			if dying {
				within(t, "the old hub is gone", func() bool { return old.running(conv.ID) == nil })
			}
			e.svc = next
		}
	}
	mu.Lock()
	calm = true
	mu.Unlock()
	for settle(); at != nil; settle() {
		free(true)
	}
	write()
	msgs := e.ended(t, conv.ID)

	for i, r := range reqs {
		if err := ordered(r.Messages); err != nil {
			t.Fatalf("request %d: %v\n%v", i, err, log)
		}
	}
	var read strings.Builder
	for _, m := range reqs[len(reqs)-1].Messages {
		if m.Role == "user" {
			read.WriteString(m.Text)
		}
	}
	rest := read.String()
	for _, text := range said {
		_, after, ok := strings.Cut(rest, text)
		if !ok || strings.Contains(after, text) {
			t.Fatalf("%s of %v does not reach the model once and in order: %q\n%v", text, said, read.String(), log)
		}
		rest = after
	}
	for _, m := range msgs {
		for _, v := range m.Tools {
			if m.Role == "queued" || v.State == "running" || v.State == "pending" {
				t.Fatalf("left without an end: %+v\n%v", m, log)
			}
		}
	}
}

// A turn that breaks keeps what it did and says so.
func TestBrokenTurnIsKept(t *testing.T) {
	e := newEnv(t)
	conv, _ := e.svc.Create(context.Background(), sam.UserID, "")
	e.prov.steps = []func(llm.Request) llm.Msg{calls(restartJellyfin)}
	e.doer.post = func(context.Context, string) (int, string) { panic("broken") }
	in := e.inbox()
	e.post(t, "messages", conv.ID, `{"text":"restart jellyfin"}`, e.svc.hSend)
	msgs := e.ended(t, conv.ID)
	m := msgs[len(msgs)-1]
	if m.Error == nil || *m.Error != errBroken || m.Stopped || m.Tools[0].State != "interrupted" {
		t.Fatalf("%+v", m)
	}
	if sent := in.of(sam.UserID); sent[len(sent)-1]["event"] != "done" {
		t.Fatalf("%v", sent)
	}
	e.doer.post = nil
	e.send(t, sam, conv.ID, "and?")
	if err := ordered(e.prov.reqs[len(e.prov.reqs)-1].Messages); err != nil {
		t.Fatal(err)
	}
}

// A change with no known end asks for a card for the same thing in the whole
// conversation, and the card says why; other things go on as always.
func TestUnknownEndAsks(t *testing.T) {
	e := newEnv(t)
	conv, _ := e.svc.Create(context.Background(), sam.UserID, "")
	e.prov.steps = []func(llm.Request) llm.Msg{calls(restartJellyfin)}
	e.doer.post = func(context.Context, string) (int, string) { panic("broken") }
	e.post(t, "messages", conv.ID, `{"text":"restart jellyfin"}`, e.svc.hSend)
	e.ended(t, conv.ID)
	e.doer.post = nil
	e.send(t, sam, conv.ID, "thanks")
	e.prov.steps = []func(llm.Request) llm.Msg{calls(tc("r2", "restart_container", `{"container":"1:sonarr"}`)), calls(tc("r3", "restart_container", `{"container":"1:jellyfin"}`))}
	rec := e.send(t, sam, conv.ID, "restart sonarr and jellyfin")
	cards := rec.find("confirm")
	if got := e.doer.changes(); len(got) != 2 || len(cards) != 1 {
		t.Fatalf("changes %v, cards %v", got, cards)
	}
	if act := cards[0]["call"].(map[string]any)["action"].(map[string]any); act["unsure"] != true {
		t.Fatalf("%v", act)
	}
}

const limit = `{"container":"1:jellyfin","path":"/srv/compose.yaml","old":"mem_limit: 24m","new":"mem_limit: 96m","version":"v"}`

// edits answers for the machine: what a change would do, until preview is empty, and
// each one written, with how the chat asked for it.
func (e *env) edits(preview func() string, write func()) (written func() []string) {
	e.doer.post = func(_ context.Context, path string) (int, string) {
		if strings.HasSuffix(path, "/files/preview") {
			if p := preview(); p != "" {
				return 200, p
			}
			return 409, `{"error":{"code":"refused","message":"The text is not in the file"}}`
		}
		if strings.HasSuffix(path, "/files/content") {
			write()
		}
		return 200, `{"status":"done"}`
	}
	return func() (out []string) {
		for _, c := range e.doer.list() {
			if strings.HasSuffix(c.path, "/files/content") {
				out = append(out, string(mustJSON(c.body)))
			}
		}
		return out
	}
}

// The card of a file change, asked for in the background and confirmed after a
// restart, does what it showed and not what it would do by then.
func TestEditCardAfterARestart(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin := sam
	admin.Scopes = []string{"read", "logs", "admin"}
	state := "s1"
	written := e.edits(func() string {
		return `{"free":false,"keys":["services.jellyfin.ports"],"state":"` + state + `","diff":[{"op":"+","text":"8081:80"}]}`
	}, func() {})
	conv, _ := e.svc.Create(ctx, admin.UserID, "")
	e.prov.steps = []func(llm.Request) llm.Msg{calls(tc("c1", "edit_app_config", strings.ReplaceAll(limit, "mem_limit", "ports")))}
	turn, err := e.svc.Begin(ctx, admin, conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	turn.Go(func(ctx context.Context, emit Emit) { turn.Send(ctx, "move jellyfin to 8081", "", emit) })
	e.ended(t, conv.ID)

	e.svc = e.restarted()
	state = "s2"
	var card *ToolCallView
	for _, m := range e.ended(t, conv.ID) {
		for _, v := range m.Tools {
			if v.State == "pending" {
				card = &v
			}
		}
	}
	if card == nil || !strings.Contains(card.Action.Description, "8081:80") {
		t.Fatalf("the card after the restart: %+v", card)
	}
	turn, err = e.svc.BeginDecision(ctx, admin, card.Action.ID)
	if err != nil {
		t.Fatal(err)
	}
	turn.Go(func(ctx context.Context, emit Emit) { turn.Decide(ctx, true, emit) })
	e.ended(t, conv.ID)
	if w := written(); len(w) != 1 || !strings.Contains(w[0], `"state":"s1"`) {
		t.Errorf("written: %v", w)
	}
}

// A limit goes without a card, but not after a change of the same app that was cut:
// it may be done. The card shows the change, or there is none to say yes to.
func TestEditAfterAnUnknownOne(t *testing.T) {
	for _, seen := range []bool{true, false} {
		t.Run(fmt.Sprint("seen=", seen), func(t *testing.T) {
			e := newEnv(t)
			ctx := context.Background()
			admin := sam
			admin.Scopes = []string{"read", "logs", "admin"}
			began, die := make(chan bool, 9), make(chan bool)
			var cut atomic.Bool
			written := e.edits(func() string {
				if cut.Load() && !seen {
					return ""
				}
				return `{"free":true,"keys":["services.jellyfin.mem_limit"],"state":"s1","diff":[{"op":"+","text":"mem_limit: 96m"}]}`
			}, func() { began <- true; <-die })
			conv, _ := e.svc.Create(ctx, admin.UserID, "")
			e.prov.steps = []func(llm.Request) llm.Msg{calls(tc("c1", "edit_app_config", limit))}
			turn, err := e.svc.Begin(ctx, admin, conv.ID)
			if err != nil {
				t.Fatal(err)
			}
			turn.Go(func(ctx context.Context, emit Emit) { turn.Send(ctx, "give jellyfin more memory", "", emit) })
			<-began
			hub := e.restarted()
			close(die)
			e.ended(t, conv.ID)
			e.svc = hub
			cut.Store(true)

			e.prov.steps = []func(llm.Request) llm.Msg{calls(tc("c2", "edit_app_config", limit))}
			rec := e.send(t, admin, conv.ID, "give jellyfin more memory")
			if w := written(); len(w) != 1 {
				t.Fatalf("written again without a card: %v", w)
			}
			cards := rec.find("confirm")
			if !seen {
				if len(cards) != 0 {
					t.Errorf("a card that does not show the change: %v", cards)
				}
				return
			}
			if b := string(mustJSON(cards)); len(cards) != 1 || !strings.Contains(b, `"unsure":true`) || !strings.Contains(b, "mem_limit: 96m") {
				t.Fatalf("the card: %s", b)
			}
			e.decide(t, admin, actionID(t, rec), true)
			if w := written(); len(w) != 2 || !strings.Contains(w[1], `"state":"s1"`) {
				t.Errorf("written: %v", w)
			}
		})
	}
}
