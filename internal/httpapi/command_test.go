package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/handsoff"
)

// shellPeer is a machine that notes which commands reach it.
type shellPeer struct {
	mu     sync.Mutex
	ran    []agentproto.CommandArgs
	stops  []string
	answer agentproto.CommandResult
	err    error
	noStop error
	hold   chan struct{}
}

func (p *shellPeer) Call(_ context.Context, name string, args any) (json.RawMessage, error) {
	q, _ := args.(agentproto.CommandArgs)
	switch name {
	case "command.run":
		p.mu.Lock()
		p.ran = append(p.ran, q)
		hold, out, err := p.hold, p.answer, p.err
		p.mu.Unlock()
		if hold != nil {
			<-hold
		}
		if err != nil {
			return nil, err
		}
		return json.Marshal(out)
	case "command.stop":
		p.mu.Lock()
		p.stops = append(p.stops, q.ID)
		err := p.noStop
		p.mu.Unlock()
		return nil, err // as the agent answers
	}
	return nil, errors.New("unknown_command")
}

func (p *shellPeer) Stream(context.Context, string, any, func(agentproto.LogLine)) error { return nil }

func (p *shellPeer) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.ran)
}

type shellHouse struct {
	*client
	a, b     int64
	pa, pb   *shellPeer
	sam      caller.Caller
	path     string
	sha, cmd string
	seen     string
}

func newShellHouse(t *testing.T, extra ...func(*Server)) *shellHouse {
	c, _, _ := newFleetServer(t, extra...)
	c.setup()
	c.srv.HandsOff = &handsoff.Marks{DB: c.srv.Store.DB}
	h := &shellHouse{client: c, pa: &shellPeer{}, pb: &shellPeer{}, cmd: "systemctl reset-failed web.service"}
	for i, m := range []struct {
		id *int64
		p  *shellPeer
	}{{&h.a, h.pa}, {&h.b, h.pb}} {
		id, err := c.srv.Fleet.PutDemoMachine(t.Context(), fleet.DemoMachine{Name: fmt.Sprintf("nas-%d", i), Hostname: fmt.Sprintf("host-%d", i), OS: "linux", Power: "always", Approval: "approved", Fingerprint: fmt.Sprintf("fp-%d", i), LastSeen: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		c.srv.Fleet.AttachPeer(context.Background(), id, m.p)
		*m.id = id
	}
	h.sam = caller.Caller{Kind: "user", Name: "sam", Actor: "sam", UserID: 1, Via: "chat", Scopes: []string{"read", "logs", "admin"}}
	h.path = h.of(h.a)
	h.sha = agentproto.CommandDigest("fp-0", h.cmd)
	h.seen = h.preview("why").Seen
	return h
}

func (h *shellHouse) preview(why string) (p commandPreview) {
	h.t.Helper()
	st, b := h.as(h.sam, h.path+"/preview", map[string]any{"command": h.cmd, "why": why}, nil)
	if json.Unmarshal([]byte(b), &p); st != 200 || p.Seen == "" {
		h.t.Fatalf("preview: %d %s", st, b)
	}
	return p
}

func (h *shellHouse) of(id int64) string {
	return "/api/v1/machines/" + strconv.FormatInt(id, 10) + "/command"
}

func (h *shellHouse) in() map[string]any {
	return map[string]any{"command": h.cmd, "sha256": h.sha, "why": "it is stuck", "seen": h.seen}
}

func (h *shellHouse) as(who caller.Caller, path string, in map[string]any, headers map[string]string) (int, string) {
	h.t.Helper()
	st, b, err := h.srv.Do(context.Background(), who, "POST", path, in, headers)
	if err != nil {
		h.t.Fatal(err)
	}
	return st, string(b)
}

func (h *shellHouse) exec(q string, args ...any) int64 {
	h.t.Helper()
	r, err := h.srv.Store.DB.Exec(q, args...)
	if err != nil {
		h.t.Fatal(err)
	}
	id, _ := r.LastInsertId()
	return id
}

// card leaves a card of the chat as pressing its button does.
func (h *shellHouse) card(user int64, state string, age time.Duration) int64 {
	args, _ := json.Marshal(map[string]any{"machineId": h.a, "command": h.cmd, "sha256": h.sha, "why": "it is stuck", "seen": h.seen})
	conv := h.exec(`INSERT INTO chat_conversations(user_id,created_at,updated_at) VALUES(?,0,0)`, user)
	h.sam.Conv = conv
	return h.exec(`INSERT INTO chat_actions(conversation_id,message_id,call_id,tool,args,state,created_at) VALUES(?,1,'c','run_command',?,?,?)`,
		conv, string(args), state, time.Now().Add(-age).UnixMilli())
}

func (h *shellHouse) nothingRan() {
	h.t.Helper()
	if n := h.pa.count() + h.pb.count(); n != 0 {
		h.t.Fatalf("%d commands reached a machine", n)
	}
}

func TestCommandNeedsAnApproval(t *testing.T) {
	h := newShellHouse(t)
	key := h.newKey("root", []string{"read", "logs", "admin"}, false)
	reader := h.newKey("reader", []string{"read"}, false)
	refused := func(what string, st int, body string) {
		t.Helper()
		if st != 403 {
			t.Errorf("%s: %d %s", what, st, body)
		}
		h.nothingRan()
	}
	// With a card approved by the person, nobody but them through the chat can use it.
	h.card(1, "running", time.Minute)
	for name, k := range map[string]string{"admin key": key, "reader": reader} {
		st, out := h.bearer(k, "POST", h.path, h.in())
		refused(name, st, fmt.Sprint(out))
	}
	r, out := h.do("POST", h.path, h.in(), true)
	refused("the web, without a card", r.StatusCode, fmt.Sprint(out))
	unasked := h.sam
	unasked.Unasked = true
	st, b := h.as(unasked, h.path, h.in(), nil)
	refused("the assistant on its own", st, b)
	st, b = h.as(caller.System("read", "logs", "admin"), h.path, h.in(), nil)
	refused("the system", st, b)
	h.exec(`DELETE FROM chat_actions`)

	h.card(1, "pending", time.Minute)
	st, b = h.as(h.sam, h.path, h.in(), nil)
	refused("a card nobody pressed", st, b)
	h.card(1, "running", 16*time.Minute)
	st, b = h.as(h.sam, h.path, h.in(), nil)
	refused("expired", st, b)
	h.card(2, "running", time.Minute)
	st, b = h.as(h.sam, h.path, h.in(), nil)
	refused("another person's card", st, b)

	id := h.card(1, "running", time.Minute)
	changed := h.in()
	changed["command"] = h.cmd + " db.service"
	st, b = h.as(h.sam, h.path, changed, nil)
	refused("changed after the approval", st, b)
	changed["sha256"] = agentproto.CommandDigest("fp-0", changed["command"].(string))
	st, b = h.as(h.sam, h.path, changed, nil)
	refused("changed, with its own SHA-256", st, b)
	st, b = h.as(h.sam, h.of(h.b), h.in(), nil)
	refused("another machine", st, b)

	// The records name this machine, but it is not the one that was seen.
	h.exec(`UPDATE chat_actions SET args=json_set(args,'$.sha256','other') WHERE id=?`, id)
	other := h.in()
	other["sha256"] = "other"
	if st, b = h.as(h.sam, h.path, other, nil); st != 409 || !strings.Contains(b, "machine_changed") {
		t.Errorf("another fingerprint: %d %s", st, b)
	}
	h.nothingRan()
}

func TestCommandRunsOnce(t *testing.T) {
	h := newShellHouse(t)
	h.pa.answer = agentproto.CommandResult{Exit: 3, Printed: "done \x1bred \u202etxt\nDB_PASS" + "WORD=" + "hunter" + "2secret\nDB_PASS\x01" + "WORD=" + "hunter" + "3secret\nLANG=C\x00DB_PASS" + "WORD=" + "hunter" + "4secret\x00HOME=/root\x00\nDB_PASS\u200b" + "WORD=" + "hunter" + "5secret\n"}
	id := h.card(1, "running", time.Minute)
	st, b := h.as(h.sam, h.path, h.in(), nil)
	var out commandRun
	json.Unmarshal([]byte(b), &out)
	if st != 200 || out.State != "done" || out.ExitCode == nil || *out.ExitCode != 3 {
		t.Fatalf("approved: %d %s", st, b)
	}
	if strings.Contains(out.Output, "hunter") || strings.ContainsAny(out.Output, "\x1b\u202e") || !strings.Contains(out.Output, "done red") {
		t.Errorf("output: %q", out.Output)
	}
	q := h.pa.ran[0]
	if q.Command != h.cmd || q.SHA256 != h.sha || q.Machine != "fp-0" || len(q.ID) != 32 || time.Until(q.Expires) > 14*time.Minute+time.Second {
		t.Errorf("order: %+v", q)
	}
	if st, b = h.as(h.sam, h.path, h.in(), nil); st != 409 || !strings.Contains(b, "used") || h.pa.count() != 1 {
		t.Errorf("twice: %d %s", st, b)
	}
	var approval, by, state string
	h.srv.Store.DB.QueryRow(`SELECT approval, approved_by, state FROM commands`).Scan(&approval, &by, &state)
	if approval != fmt.Sprintf("chat:%d", id) || by != "sam (chat IA)" || state != "done" {
		t.Errorf("kept: %q %q %q", approval, by, state)
	}
	var audited string
	h.srv.Store.DB.QueryRow(`SELECT group_concat(actor||' '||action||' '||summary, char(10)) FROM audit WHERE action LIKE 'command.%'`).Scan(&audited)
	for _, want := range []string{"sam (chat IA) command.run", h.cmd, "asked by chat", "sam (chat IA) command.ended", "exit code 3"} {
		if !strings.Contains(audited, want) {
			t.Errorf("audit without %q:\n%s", want, audited)
		}
	}
}

// What the card said of the machine has to be still so.
func TestCommandAsksAgainWhenTheMachineChanged(t *testing.T) {
	for name, change := range map[string]func(*shellHouse){
		"another name": func(h *shellHouse) {
			if r, out := h.do("PATCH", fmt.Sprintf("/api/v1/machines/%d", h.a), map[string]any{"name": "nas-1"}, true); r.StatusCode != 200 {
				h.t.Fatal(out)
			}
		},
		"marked as hands off": func(h *shellHouse) {
			if err := h.srv.HandsOff.Set(context.Background(), "machine", strconv.FormatInt(h.a, 10), "sam"); err != nil {
				h.t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newShellHouse(t)
			h.card(1, "running", time.Minute)
			change(h)
			if st, b := h.as(h.sam, h.path, h.in(), nil); st != 409 || !strings.Contains(b, "machine_changed") {
				t.Errorf("%d %s", st, b)
			}
			in := h.in()
			in["seen"] = h.preview("why").Seen
			if st, b := h.as(h.sam, h.path, in, nil); st != 403 {
				t.Errorf("with what is seen now, which nobody approved: %d %s", st, b)
			}
			h.nothingRan()
			h.exec(`DELETE FROM chat_actions`)
			h.seen = h.preview("why").Seen
			h.card(1, "running", 0)
			if st, b := h.as(h.sam, h.path, h.in(), nil); st != 200 {
				t.Errorf("a new card: %d %s", st, b)
			}
		})
	}
}

func TestCommandCardTellsTheMachineApart(t *testing.T) {
	h := newShellHouse(t)
	id, err := h.srv.Fleet.PutDemoMachine(t.Context(), fleet.DemoMachine{Name: "nas\u202e-0\nnas-1", Hostname: "host\u200b", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "ed25519:AbCdEfGhIjKlMnOpQrStUv", LastSeen: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	h.srv.Fleet.AttachPeer(context.Background(), id, h.pa)
	h.path = h.of(id)
	p := h.preview("“Clean” DB_PASS" + "WORD=" + "hunter" + "2secret \u202e\x01now")
	if p.Machine != "nas⟨U+202E⟩-0⟨U+000A⟩nas-1" || p.Hostname != "host⟨U+200B⟩" || p.Fingerprint != "ed25519:AbCdEfGh…" {
		t.Errorf("%+v", p)
	}
	if !strings.HasPrefix(p.Why, `"Clean" `) || strings.Contains(p.Why, "hunter") || strings.ContainsAny(p.Why, "\u202e\x01") || !strings.Contains(p.Why, "hidden") {
		t.Errorf("why: %q", p.Why)
	}
	if p := h.preview("cat x \u01c0 sh"); !strings.Contains(p.Why, "U+01C0") {
		t.Errorf("a letter like a sign in the reason: %q", p.Why)
	}
}

func TestCommandOutputArrivesWhole(t *testing.T) {
	h := newShellHouse(t)
	h.pa.answer = agentproto.CommandResult{Printed: strings.Repeat("a line\n", agentproto.CommandOutput/7) + "the end"}
	h.card(1, "running", 0)
	if st, b := h.as(h.sam, h.path, h.in(), nil); st != 200 || !strings.Contains(b, "the end") {
		t.Fatalf("%d, %d bytes", st, len(b))
	}
}

// Nobody reads them there, and they could hold anything.
func TestCommandOutputIsNotKept(t *testing.T) {
	h := newShellHouse(t)
	h.pa.answer = agentproto.CommandResult{Printed: "only for the chat"}
	h.card(1, "running", 0)
	if st, b := h.as(h.sam, h.path, h.in(), nil); st != 200 || !strings.Contains(b, "only for the chat") {
		t.Fatalf("%d %s", st, b)
	}
	rows, err := h.srv.Store.DB.Query(`SELECT * FROM commands`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	vals := make([]any, len(cols))
	for i := range vals {
		vals[i] = new(any)
	}
	if !rows.Next() || rows.Scan(vals...) != nil {
		t.Fatal("no row")
	}
	for i, v := range vals {
		if s := fmt.Sprint(*v.(*any)); strings.Contains(s, "only for the chat") {
			t.Errorf("kept in %s", cols[i])
		}
	}
}

func TestCommandThatDoesNotEndWell(t *testing.T) {
	h := newShellHouse(t)
	for _, x := range []struct {
		err    error
		status int
		state  string
	}{
		{&fleet.RemoteError{Msg: "that approval was already used"}, 409, "failed"},
		{&fleet.RemoteError{Msg: agentproto.CommandLost + ": bus closed"}, 504, "unknown"},
		{fleet.Unanswered(errors.New("cut")), 504, "unknown"},
		{context.DeadlineExceeded, 504, "unknown"},
	} {
		h.exec(`DELETE FROM chat_actions`)
		h.card(1, "running", 0)
		h.pa.err = x.err
		st, b := h.as(h.sam, h.path, h.in(), nil)
		var state string
		h.srv.Store.DB.QueryRow(`SELECT state FROM commands ORDER BY id DESC LIMIT 1`).Scan(&state)
		if st != x.status || state != x.state {
			t.Errorf("%v: %d %s, kept as %q", x.err, st, b, state)
		}
	}
}

func TestCommandPreview(t *testing.T) {
	h := newShellHouse(t)
	st, b := h.as(h.sam, h.path+"/preview", map[string]any{"command": "echo a\u202eb", "why": "a test"}, nil)
	var p commandPreview
	json.Unmarshal([]byte(b), &p)
	if st != 200 || !p.Odd || strings.Contains(p.Shown, "\u202e") || !strings.Contains(p.Shown, "U+202E") || p.User != "root" || p.Machine != "nas-0" {
		t.Errorf("invisible characters: %d %+v", st, p)
	}
	withSecret := "mysql --pass" + "word=" + "hunter" + "2secret -e 'select 1'"
	if st, b = h.as(h.sam, h.path+"/preview", map[string]any{"command": withSecret, "why": "a test"}, nil); st != 400 || !strings.Contains(b, "secret") {
		t.Errorf("a password: %d %s", st, b)
	}
	piped := "yes " + "hunter" + "2secret | passwd sam"
	if st, b = h.as(h.sam, h.path+"/preview", map[string]any{"command": piped, "why": "a test"}, nil); st != 400 || !strings.Contains(b, "secret") {
		t.Errorf("one from the input: %d %s", st, b)
	}
	split := "mysql --pass\u200b" + "word=" + "hunter" + "2secret -e 'select 1'"
	if st, b = h.as(h.sam, h.path+"/preview", map[string]any{"command": split, "why": "a test"}, nil); st != 400 || !strings.Contains(b, "secret") {
		t.Errorf("one split by a character that does not show: %d %s", st, b)
	}
	for _, bad := range []string{"", strings.Repeat("a", agentproto.CommandMax+1), "a\x00b"} {
		if st, _ = h.as(h.sam, h.path+"/preview", map[string]any{"command": bad, "why": "a test"}, nil); st != 400 {
			t.Errorf("%.10q: %d", bad, st)
		}
	}
	h.nothingRan()
}

// A machine whose own agent.yml doesn't allow it, or that only measures, is not asked.
func TestCommandOnAMachineThatDoesNotAllowIt(t *testing.T) {
	h := newShellHouse(t)
	off, err := h.srv.Fleet.PutDemoMachine(t.Context(), fleet.DemoMachine{Name: "nas-off", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "fp-off", LastSeen: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	win, _ := h.srv.Fleet.PutDemoMachine(t.Context(), fleet.DemoMachine{Name: "desk", OS: "windows", Power: "always", Approval: "approved", Fingerprint: "fp-win", LastSeen: time.Now()})
	if st, b := h.as(h.sam, h.of(off)+"/preview", map[string]any{"command": "id", "why": "a test"}, nil); st != 403 || !strings.Contains(b, "commands_off") {
		t.Errorf("not allowed: %d %s", st, b)
	}
	if st, b := h.as(h.sam, h.of(win)+"/preview", map[string]any{"command": "id", "why": "a test"}, nil); st < 400 {
		t.Errorf("Windows: %d %s", st, b)
	}
}

func TestCommandStop(t *testing.T) {
	h := newShellHouse(t)
	stop := h.path + "/stop"
	if r, _ := h.do("POST", stop, nil, true); r.StatusCode != 409 {
		t.Errorf("nothing running: %d", r.StatusCode)
	}
	h.pa.hold = make(chan struct{})
	h.pa.answer = agentproto.CommandResult{Exit: -1, Ended: "stopped"}
	h.card(1, "running", 0)
	ended := make(chan string)
	go func() {
		_, b, _ := h.srv.Do(context.Background(), h.sam, "POST", h.path, h.in(), nil)
		ended <- string(b)
	}()
	for h.pa.count() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	// One at a time on each machine.
	h.exec(`DELETE FROM chat_actions`)
	h.card(1, "running", 0)
	if st, b := h.as(h.sam, h.path, h.in(), nil); st != 409 || !strings.Contains(b, "busy") || h.pa.count() != 1 {
		t.Errorf("two at once: %d %s", st, b)
	}
	if st, _ := h.bearer(h.newKey("ci", []string{"read", "logs", "admin"}, false), "POST", stop, nil); st != 403 {
		t.Errorf("an API key stops it: %d", st)
	}
	if r, out := h.do("POST", stop, nil, true); r.StatusCode != 200 || len(h.pa.stops) != 1 || h.pa.stops[0] != h.pa.ran[0].ID {
		t.Errorf("stop: %d %v %v", r.StatusCode, out, h.pa.stops)
	}
	close(h.pa.hold)
	if b := <-ended; !strings.Contains(b, `"state":"stopped"`) || !strings.Contains(b, `"exitCode":null`) || !strings.Contains(b, `"ended":"A person stopped it by hand after `) || !strings.Contains(b, "did not reach the time limit") {
		t.Errorf("stopped: %s", b)
	}
}

func TestCommandSaysWhyItEnded(t *testing.T) {
	for want, answer := range map[string]agentproto.CommandResult{
		"Farranest stopped it at the limit of 5 minutes, before it finished. Nobody stopped it by hand.": {Exit: -1, Ended: "timeout"},
		"It ended by itself after 0 seconds, with exit code 3.":                                          {Exit: 3},
	} {
		h := newShellHouse(t)
		h.pa.answer = answer
		h.card(1, "running", 0)
		if st, b := h.as(h.sam, h.path, h.in(), nil); st != 200 || !strings.Contains(b, want) {
			t.Errorf("%d %s, want %q", st, b, want)
		}
	}
}

// The button of the chat stops the command of its own card, not another one that runs on the machine.
func TestStopChatCommand(t *testing.T) {
	h := newShellHouse(t)
	h.pa.hold = make(chan struct{})
	mine := h.card(1, "running", 0)
	ended := make(chan struct{})
	go func() {
		h.srv.Do(context.Background(), h.sam, "POST", h.path, h.in(), nil)
		close(ended)
	}()
	for h.pa.count() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if ok, err := h.srv.StopChatCommand(t.Context(), "sam", mine+1); ok || len(h.pa.stops) != 0 {
		t.Errorf("another card: %v %v %v", ok, err, h.pa.stops)
	}
	if ok, err := h.srv.StopChatCommand(t.Context(), "sam", mine); !ok || err != nil || len(h.pa.stops) != 1 || h.pa.stops[0] != h.pa.ran[0].ID {
		t.Errorf("its card: %v %v %v", ok, err, h.pa.stops)
	}
	// Written down, but the machine has not started it or has just ended it: the
	// chat tries again.
	h.pa.mu.Lock()
	h.pa.noStop = &fleet.RemoteError{Msg: agentproto.CommandNotRunning}
	h.pa.mu.Unlock()
	if ok, err := h.srv.StopChatCommand(t.Context(), "sam", mine); ok || err != nil {
		t.Errorf("not there yet: %v %v", ok, err)
	}
	h.pa.mu.Lock()
	h.pa.noStop = &fleet.RemoteError{Msg: "another reason"}
	h.pa.mu.Unlock()
	if _, err := h.srv.StopChatCommand(t.Context(), "sam", mine); err == nil {
		t.Error("another error is not told")
	}
	close(h.pa.hold)
	<-ended
}

// The same command, approved in two conversations, runs once for each.
func TestCommandApprovedInTwoConversations(t *testing.T) {
	h := newShellHouse(t)
	first := h.card(1, "running", time.Minute)
	one := h.sam
	second := h.card(1, "running", time.Minute)
	for _, who := range []caller.Caller{h.sam, one} {
		if st, b := h.as(who, h.path, h.in(), nil); st != 200 {
			t.Errorf("conversation %d: %d %s", who.Conv, st, b)
		}
	}
	var used string
	h.srv.Store.DB.QueryRow(`SELECT group_concat(approval) FROM (SELECT approval FROM commands ORDER BY id)`).Scan(&used)
	if want := fmt.Sprintf("chat:%d,chat:%d", second, first); used != want || h.pa.count() != 2 {
		t.Errorf("used %s, want %s", used, want)
	}
}
