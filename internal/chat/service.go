// Package chat is the chat of the panel: the turns, the tools they run as the
// person, and the search for a local AI server (docs/architecture/chat.md).
package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/farravid/farranest/internal/agentloop"
	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/settings"
)

const (
	historySize = 30
	actionTTL   = time.Hour
	changeTime  = 3 * time.Minute
	// Over what the hub waits for the machine, which has its own limit.
	commandTime    = agentproto.CommandTime + 2*time.Minute
	turnTime       = 15 * time.Minute
	maxConvPerUser = 200
	titleLen       = 60
	// maxUnasked is how many changes one message may bring without a card.
	maxUnasked = 3
	// maxPaidTokens is what the answer to one message may spend on a connection
	// that costs money, before the model has to answer with what it has: some 20
	// steps.
	maxPaidTokens = 500_000
)

// Tools is the MCP server seen from the chat.
type Tools interface {
	Defs(c caller.Caller) []mcp.Def
	Judge(ctx context.Context, c caller.Caller, name string, args map[string]any, cs mcp.Case) mcp.Verdict
	Invoke(ctx context.Context, c caller.Caller, name string, args map[string]any) (mcp.Result, error)
}

// Info says whether the chat can talk to a model and which.
type Info struct {
	Enabled  bool
	Provider string
	Model    string
	Endpoint string
	Source   string
	Reason   string // disabled | not_configured | airgap | no_binary
	Paid     bool   // it costs money per token
}

type Service struct {
	DB    *sql.DB
	Tools Tools
	// Provider returns the configured model client, or nil with Info.Reason.
	Provider func() (llm.Provider, Info)
	Publish  func(typ string, data any)
	// PublishTo sends an event only to the pages of one person.
	PublishTo func(userID int64, typ string, data any)
	// StopCommand stops the approved command of a card; false: it is not running.
	StopCommand func(ctx context.Context, by string, action int64) (bool, error)
	// Ctx ends with Farranest and ends its turns; nil: never.
	Ctx context.Context
	// Notify sends a notice (Click is a page of the web); nil: none.
	Notify   func(notify.Notification)
	SeenTime time.Duration // 0: seenTime
	// House says what Farranest knows at this moment, for the model to start from.
	House func(ctx context.Context, c caller.Caller, page string) string
	Now   func() time.Time
	Log   *slog.Logger
	// Stats reads what the AI server is doing; nil when unknown.
	Stats func(ctx context.Context) *ServerStats
	// Agents gives the asistente's current prompt and keeps its activity
	// (nil: the original, nothing kept). Provider is the asistente's model.
	Agents *perfiles.Store

	mu    sync.Mutex
	live  map[int64]*live     // by conversation, the turn under way
	turns map[int64]turnSoFar // by conversation, while a message is answered
	// notices are the ones waiting for a page to say that the person saw it.
	notices map[int64]*time.Timer
}

// turnSoFar is what is kept of a turn that a card stops.
type turnSoFar struct {
	tokens   int
	sentBack bool // an answer went back to the model: no change goes without a card
	house    string
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) publish(userID int64) {
	if s.Publish != nil {
		s.Publish("chat", map[string]any{"userId": userID})
	}
}

// --- API shapes (docs/architecture/chat.md) ---

type Conversation struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	Pending   int       `json:"pending"`
	Running   bool      `json:"running"`
}

// Action is a change: a card the person decides, or, with no id, one that was
// done without asking.
type Action struct {
	ID          int64      `json:"id"`
	Description string     `json:"description"`
	Tainted     bool       `json:"tainted"`
	DecidedAt   *time.Time `json:"decidedAt"`
	Result      *string    `json:"result"`
	// Undo is there only when what was done can really be undone.
	Undo *ActionUndo `json:"undo,omitempty"`
	// Unsure: this conversation already began something on the same thing and
	// nobody knows whether it was done.
	Unsure bool `json:"unsure,omitempty"`
	// Names are those of what the arguments point at with an id, by argument.
	Names map[string]string `json:"names,omitempty"`
	// Why is what a person has to know of the change of a file, whose diff is in
	// the description.
	Why string `json:"why,omitempty"`
	// Command is what Farranest checked of a command. What the model says of it
	// stays in the arguments.
	Command *mcp.CommandCard `json:"command,omitempty"`
	// End is how that command ended. It is read from what the model received:
	// the output is not written a second time.
	End *agentproto.CommandEnd `json:"end,omitempty"`
}

// ActionUndo is the audit entry that undoes an action.
type ActionUndo struct {
	AuditID  int64      `json:"auditId"`
	UndoneAt *time.Time `json:"undoneAt"`
}

type ToolCallView struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Title       string          `json:"title"`
	Args        json.RawMessage `json:"args"`
	Effect      bool            `json:"effect"`
	Destructive bool            `json:"destructive"`
	// Final: it deletes something and cannot be undone.
	Final     bool   `json:"final,omitempty"`
	State     string `json:"state"`
	Summary   string `json:"summary"`
	Untrusted bool   `json:"untrusted"`
	// Sent: Args are what an outside server received.
	Sent   bool    `json:"sent,omitempty"`
	Action *Action `json:"action"`
	// Targets are the things it acts on (mcp.Verdict), to notice a repeat.
	Targets []string `json:"targets,omitempty"`
}

type Message struct {
	ID        int64          `json:"id"`
	Role      string         `json:"role"`
	Text      string         `json:"text"`
	CreatedAt time.Time      `json:"createdAt"`
	Tools     []ToolCallView `json:"tools"`
	Error     *string        `json:"error"`
	Stopped   bool           `json:"stopped"` // the person stopped it: not a failure
}

// Emit sends one stream event (message, delta, tool, confirm, error, done).
type Emit func(event string, data any)

var (
	ErrNotFound = errors.New("not_found")
	ErrBusy     = errors.New("busy")
	ErrDecided  = errors.New("decided")
	ErrExpired  = errors.New("expired")
	ErrNothing  = errors.New("nothing_to_continue")
)

// --- conversations ---

func (s *Service) conv(ctx context.Context, userID, id int64) (Conversation, error) {
	var c Conversation
	var created, updated int64
	err := s.DB.QueryRowContext(ctx, `SELECT id,title,created_at,updated_at FROM chat_conversations WHERE id=? AND user_id=?`, id, userID).
		Scan(&c.ID, &c.Title, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	if err != nil {
		return c, err
	}
	c.CreatedAt, c.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
	c.Pending = s.cards(ctx, id)
	return c, nil
}

func (s *Service) List(ctx context.Context, userID int64) ([]Conversation, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT c.id,c.title,c.created_at,c.updated_at,
		(SELECT count(*) FROM chat_actions a WHERE a.conversation_id=c.id AND a.state='pending')
		FROM chat_conversations c WHERE c.user_id=? ORDER BY c.updated_at DESC, c.id DESC`, userID)
	if err != nil {
		return nil, err
	}
	out := []Conversation{}
	defer rows.Close()
	for rows.Next() {
		var c Conversation
		var created, updated int64
		if err := rows.Scan(&c.ID, &c.Title, &created, &updated, &c.Pending); err != nil {
			return nil, err
		}
		c.CreatedAt, c.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// The connection goes back first: s.mu is not waited for with one in hand.
	rows.Close()
	for i := range out {
		out[i].Running = s.running(out[i].ID) != nil
	}
	return out, nil
}

func cleanTitle(t string) string {
	t = strings.Join(strings.Fields(t), " ")
	if utf8.RuneCountInString(t) > titleLen {
		r := []rune(t)
		t = strings.TrimSpace(string(r[:titleLen-1])) + "…"
	}
	return t
}

func (s *Service) Create(ctx context.Context, userID int64, title string) (Conversation, error) {
	now := s.now().UnixMilli()
	res, err := s.DB.ExecContext(ctx, `INSERT INTO chat_conversations(user_id,title,created_at,updated_at) VALUES(?,?,?,?)`, userID, cleanTitle(title), now, now)
	if err != nil {
		return Conversation{}, err
	}
	id, _ := res.LastInsertId()
	// Keep the newest conversations only.
	s.DB.ExecContext(ctx, `DELETE FROM chat_conversations WHERE user_id=? AND id NOT IN
		(SELECT id FROM chat_conversations WHERE user_id=? ORDER BY updated_at DESC, id DESC LIMIT ?)`, userID, userID, maxConvPerUser)
	s.publish(userID)
	return s.conv(ctx, userID, id)
}

func (s *Service) Rename(ctx context.Context, userID, id int64, title string) (Conversation, error) {
	res, err := s.DB.ExecContext(ctx, `UPDATE chat_conversations SET title=? WHERE id=? AND user_id=?`, cleanTitle(title), id, userID)
	if err != nil {
		return Conversation{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Conversation{}, ErrNotFound
	}
	s.publish(userID)
	c, err := s.conv(ctx, userID, id)
	c.Running = s.running(id) != nil
	return c, err
}

func (s *Service) Delete(ctx context.Context, userID, id int64) error {
	if err := s.Stop(ctx, userID, id); err != nil {
		return err
	}
	res, err := s.DB.ExecContext(ctx, `DELETE FROM chat_conversations WHERE id=? AND user_id=?`, id, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	s.publish(userID)
	return nil
}

func (s *Service) DeleteAll(ctx context.Context, userID int64) (int64, error) {
	if list, err := s.List(ctx, userID); err == nil {
		for _, c := range list {
			s.Stop(ctx, userID, c.ID)
		}
	}
	res, err := s.DB.ExecContext(ctx, `DELETE FROM chat_conversations WHERE user_id=?`, userID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	s.publish(userID)
	return n, nil
}

// Open is Get with the turn under way, as it stands: what a page needs to follow it.
func (s *Service) Open(ctx context.Context, userID, id int64) (Conversation, []Message, *TurnState, error) {
	l := s.running(id)
	if l == nil {
		c, msgs, err := s.Get(ctx, userID, id)
		return c, msgs, nil, err
	}
	// First where the turn is and then what is kept, which may be later: the
	// events after seq say the same again, and the text goes with seq.
	st := &TurnState{ID: l.began.UnixMilli(), Stopping: l.wasStopped()}
	l.mu.Lock()
	seq, msgID, text, ended := l.seq, l.msgID, l.text.String(), l.ended
	l.mu.Unlock()
	c, msgs, err := s.Get(ctx, userID, id)
	if err != nil || ended {
		return c, msgs, nil, err
	}
	c.Running = true
	for i := range msgs {
		if msgs[i].ID == msgID {
			msgs[i].Text = text
		}
	}
	st.Seq, st.ElapsedMs = seq, s.now().Sub(l.began).Milliseconds()
	return c, msgs, st, nil
}

// Get returns a conversation with its messages (tool results stay internal).
func (s *Service) Get(ctx context.Context, userID, id int64) (Conversation, []Message, error) {
	if _, err := s.conv(ctx, userID, id); err != nil {
		return Conversation{}, nil, err
	}
	s.expire(ctx, id)
	c, err := s.conv(ctx, userID, id)
	if err != nil {
		return c, nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id,role,text,calls,error,created_at FROM chat_messages WHERE conversation_id=? AND role IN ('user','assistant','queued') ORDER BY id`, id)
	if err != nil {
		return c, nil, err
	}
	defer rows.Close()
	msgs := []Message{}
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return c, nil, err
		}
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		return c, nil, err
	}
	rows.Close()
	if err := s.commandEnds(ctx, id, msgs); err != nil {
		return c, nil, err
	}
	for _, m := range msgs {
		for _, v := range m.Tools {
			if v.Action != nil && v.Action.Undo != nil {
				s.undoState(ctx, v.Action)
			}
		}
	}
	return c, msgs, nil
}

// undoState brings an action's undo up to date with the audit log, where it may
// have been undone from another page.
func (s *Service) undoState(ctx context.Context, a *Action) {
	var at sql.NullInt64
	if s.DB.QueryRowContext(ctx, `SELECT undone_at FROM audit WHERE id=?`, a.Undo.AuditID).Scan(&at) != nil {
		a.Undo = nil
		return
	}
	if at.Valid {
		t := time.UnixMilli(at.Int64)
		a.Undo.UndoneAt = &t
	}
}

func scanMessage(row interface{ Scan(...any) error }) (Message, error) {
	var m Message
	var calls string
	var errText sql.NullString
	var created int64
	if err := row.Scan(&m.ID, &m.Role, &m.Text, &calls, &errText, &created); err != nil {
		return m, err
	}
	m.CreatedAt = time.UnixMilli(created)
	m.Tools = []ToolCallView{}
	json.Unmarshal([]byte(calls), &m.Tools)
	if errText.Valid {
		e := errText.String
		m.Error, m.Stopped = &e, e == errStopped
	}
	return m, nil
}

func (s *Service) message(ctx context.Context, id int64) (Message, error) {
	return scanMessage(s.DB.QueryRowContext(ctx, `SELECT id,role,text,calls,error,created_at FROM chat_messages WHERE id=?`, id))
}

func (s *Service) insert(ctx context.Context, conv int64, role, text, page string) (int64, error) {
	now := s.now().UnixMilli()
	res, err := s.DB.ExecContext(ctx, `INSERT INTO chat_messages(conversation_id,role,text,page,created_at) VALUES(?,?,?,?,?)`, conv, role, text, page, now)
	if err != nil {
		return 0, err
	}
	s.DB.ExecContext(ctx, `UPDATE chat_conversations SET updated_at=? WHERE id=?`, now, conv)
	return res.LastInsertId()
}

func (s *Service) insertTool(ctx context.Context, conv int64, callID, name, text string) {
	s.DB.ExecContext(ctx, `INSERT INTO chat_messages(conversation_id,role,text,call_id,tool_name,created_at) VALUES(?,?,?,?,?,?)`,
		conv, "tool", text, callID, name, s.now().UnixMilli())
}

func (s *Service) saveCalls(ctx context.Context, msgID int64, calls []ToolCallView) error {
	b, _ := json.Marshal(calls)
	_, err := s.DB.ExecContext(ctx, `UPDATE chat_messages SET calls=? WHERE id=?`, string(b), msgID)
	return err
}

// saveResult keeps a call's outcome and then what the model reads of it. In
// that order: a result without its outside-data mark would make the
// conversation look clean.
func (s *Service) saveResult(ctx context.Context, conv, msgID int64, calls []ToolCallView, v *ToolCallView, text string) {
	if s.saveCalls(ctx, msgID, calls) == nil {
		s.insertTool(ctx, conv, v.ID, v.Name, text)
	}
}

// --- the turn ---

// Turn is one conversation held for an answer; Release frees it.
type Turn struct {
	s      *Service
	c      caller.Caller
	conv   int64
	l      *live
	prov   llm.Provider
	info   Info
	action int64 // Decide: the card being decided
	// outside: the model has read outside data in this turn, whether or not the
	// database could keep the result that says so.
	outside bool
	// house: the model starts from a summary with names from outside.
	house bool
}

func (s *Service) provider() (llm.Provider, Info) {
	if s.Provider == nil {
		return nil, Info{Reason: "not_configured"}
	}
	return s.Provider()
}

// Begin checks a message can be sent (the conversation is the caller's, the
// AI is available, no other turn runs) before the stream starts.
func (s *Service) Begin(ctx context.Context, c caller.Caller, conv int64) (*Turn, error) {
	if _, err := s.conv(ctx, c.UserID, conv); err != nil {
		return nil, err
	}
	p, info := s.provider()
	if p == nil {
		return nil, &UnavailableError{info.Reason}
	}
	l, err := s.hold(ctx, conv, c.UserID)
	if err != nil {
		return nil, err
	}
	c.Via, c.Conv = "chat", conv
	return &Turn{s: s, c: c, conv: conv, l: l, prov: p, info: info}, nil
}

// UnavailableError: the AI is off, not configured or cut by airgap mode.
type UnavailableError struct{ Reason string }

func (e *UnavailableError) Error() string {
	switch e.Reason {
	case "airgap":
		return "Airgap mode cuts the connection to the AI"
	case "disabled":
		return "AI chat is turned off in Settings → AI"
	case "no_binary":
		return llm.ErrNoBinary.Error()
	}
	return "The AI is not set up: configure it in Settings → AI"
}

// Send stores the person's message, with the page they have open, and runs the
// turn.
func (t *Turn) Send(ctx context.Context, text, page string, emit Emit) {
	s := t.s
	s.expire(ctx, t.conv)
	s.rejectPending(ctx, t.conv, emit)
	s.mu.Lock()
	s.turns[t.conv] = turnSoFar{}
	s.mu.Unlock()
	var title string
	s.DB.QueryRowContext(ctx, `SELECT title FROM chat_conversations WHERE id=?`, t.conv).Scan(&title)
	if title == "" {
		s.DB.ExecContext(ctx, `UPDATE chat_conversations SET title=? WHERE id=?`, cleanTitle(text), t.conv)
	}
	id, err := s.insert(ctx, t.conv, "user", text, cleanPage(page))
	if err != nil {
		emit("error", map[string]any{"message": "Could not save the message"})
		t.done(ctx, false, emit)
		return
	}
	if m, err := s.message(ctx, id); err == nil {
		emit("message", map[string]any{"message": m})
	}
	t.loop(ctx, emit)
}

// BeginDecision checks the card belongs to the caller and is still pending.
func (s *Service) BeginDecision(ctx context.Context, c caller.Caller, actionID int64) (*Turn, error) {
	var conv int64
	var state, tool string
	var created int64
	err := s.DB.QueryRowContext(ctx, `SELECT a.conversation_id,a.state,a.tool,a.created_at FROM chat_actions a
		JOIN chat_conversations c ON c.id=a.conversation_id WHERE a.id=? AND c.user_id=?`, actionID, c.UserID).Scan(&conv, &state, &tool, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if state != "pending" {
		return nil, ErrDecided
	}
	l, err := s.hold(ctx, conv, c.UserID)
	if err != nil {
		return nil, err
	}
	t := &Turn{s: s, c: c, conv: conv, l: l, action: actionID}
	// Another page may have decided it since.
	if s.DB.QueryRowContext(ctx, `SELECT state FROM chat_actions WHERE id=?`, actionID).Scan(&state); state != "pending" {
		t.Release()
		return nil, ErrDecided
	}
	if s.now().Sub(time.UnixMilli(created)) >= ttl(tool) {
		s.expire(ctx, conv)
		t.Release()
		return nil, ErrExpired
	}
	t.prov, t.info = s.provider()
	t.c.Via, t.c.Conv = "chat", conv
	return t, nil
}

// Decide runs (or refuses) the card and, once every card of that answer is
// decided, lets the model carry on.
func (t *Turn) Decide(ctx context.Context, confirm bool, emit Emit) {
	s := t.s
	var msgID int64
	var callID, tool, args string
	s.DB.QueryRowContext(ctx, `SELECT message_id,call_id,tool,args FROM chat_actions WHERE id=?`, t.action).Scan(&msgID, &callID, &tool, &args)
	if !confirm {
		s.resolve(ctx, t.action, "rejected", "Cancelled", "The person rejected it: it was not done. Do not propose it again unless they ask.", false, nil, emit)
	} else {
		keep := context.WithoutCancel(ctx)
		// Written down before it begins, so that neither another page nor a
		// restart does it again.
		stopped := ctx.Err() != nil
		if stopped || !s.claim(keep, t.action, msgID, emit) {
			if !stopped { // else the card still waits
				emit("error", map[string]any{"message": "This card is already decided"})
			}
			t.done(ctx, s.cards(keep, t.conv) > 0, emit)
			return
		}
		var a map[string]any
		json.Unmarshal([]byte(args), &a)
		var undo []int64
		res, state, summary, text, done := t.change(audit.Watch(ctx, func(id int64) { undo = append(undo, id) }), t.c, tool, a)
		if !done {
			state, summary, text = "rejected", notConfirmed, notConfirmedText
		} else if state == "ran" {
			state = "confirmed"
			if ran, _ := res.Structured["state"].(string); tool == "run_command" && (ran == "stopped" || ran == "timeout") {
				state = "stopped"
			}
		}
		t.outside = len(res.Untrusted) > 0
		s.resolve(ctx, t.action, state, summary, text, t.outside, undoOf(t.c, state, undo), emit)
	}
	var pending int
	s.DB.QueryRowContext(context.WithoutCancel(ctx), `SELECT count(*) FROM chat_actions WHERE message_id=? AND state='pending'`, msgID).Scan(&pending)
	if pending > 0 {
		if !t.take(context.WithoutCancel(ctx), false, emit) {
			t.done(ctx, true, emit)
			return
		}
		// They wrote instead of deciding the others.
		s.rejectPending(ctx, t.conv, emit)
	}
	if t.prov == nil {
		emit("error", map[string]any{"message": (&UnavailableError{t.info.Reason}).Error()})
		t.done(ctx, false, emit)
		return
	}
	t.loop(ctx, emit)
}

// change is the only way in which the chat changes something. False: the person has
// written what the model has not read yet, so nothing was done.
func (t *Turn) change(ctx context.Context, who caller.Caller, tool string, args map[string]any) (res mcp.Result, state, summary, text string, done bool) {
	if t.l.waiting() {
		return res, "", "", "", false
	}
	limit := changeTime
	if tool == "run_command" {
		limit = commandTime
	}
	// Begun, it finishes even if the page goes away.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()
	res, err := t.s.Tools.Invoke(ctx, who, tool, args)
	state, summary, text = outcome(tool, res, err)
	// Sent and without an answer, whoever's time ran out.
	if code, _ := res.Structured["error"].(string); state == "failed" && (ctx.Err() != nil || code == "no_answer") {
		state, summary, text = "interrupted", cutSummary, cutText
	}
	return res, state, summary, text, true
}

// claim marks a card as being done; false when it no longer waited for an answer.
func (s *Service) claim(ctx context.Context, action, msgID int64, emit Emit) bool {
	res, err := s.DB.ExecContext(ctx, `UPDATE chat_actions SET state='running' WHERE id=? AND state='pending'`, action)
	if err != nil {
		return false
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false
	}
	m, err := s.message(ctx, msgID)
	if err == nil {
		for i := range m.Tools {
			if v := &m.Tools[i]; v.Action != nil && v.Action.ID == action {
				v.State, v.Summary = "running", ""
				if err = s.saveCalls(ctx, msgID, m.Tools); err == nil {
					emit("tool", map[string]any{"messageId": msgID, "call": *v})
				}
			}
		}
	}
	if err != nil {
		s.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE chat_actions SET state='pending' WHERE id=?`, action)
	}
	return err == nil
}

// outcome is how a change ended and what the model reads of it. Errors and
// approval summaries may carry outside text (Docker, an agent, a forge, a
// service name): wrapped like any result.
func outcome(tool string, res mcp.Result, err error) (state, summary, text string) {
	switch {
	case err != nil:
		return "failed", err.Error(), llm.Wrap(tool, "Error: "+err.Error())
	case res.Approval:
		state = "approval"
	case res.IsError:
		state = "failed"
	default:
		state = "ran"
	}
	if summary = summarize(tool, res); summary == "Queried" { // a change of an outside tool
		summary = "Done"
	}
	return state, summary, llm.Wrap(tool, res.Text)
}

// done tells the pages that the turn is over. No message stays behind.
func (t *Turn) done(ctx context.Context, awaiting bool, emit Emit) {
	t.take(context.WithoutCancel(ctx), true, emit)
	c, _ := t.s.conv(context.WithoutCancel(ctx), t.c.UserID, t.conv)
	t.notice(awaiting)
	emit("done", map[string]any{"conversation": c, "awaiting": awaiting})
	t.s.publish(t.c.UserID)
}

// defs are the tools this person can use, as the model sees them.
func (t *Turn) defs() (map[string]mcp.Def, []llm.ToolDef) {
	byName := map[string]mcp.Def{}
	var out []llm.ToolDef
	for _, d := range t.s.Tools.Defs(t.c) {
		byName[d.Name] = d
		// The model reads its description, which another server wrote, from the start.
		t.outside = t.outside || mcp.Outside(d.Name)
		out = append(out, llm.ToolDef{Name: d.Name, Description: d.Description, Schema: d.Schema})
	}
	return byName, out
}

// loop runs the model until it answers in words or a card waits for the
// person. The whole turn is one line of the asistente's activity.
func (t *Turn) loop(ctx context.Context, emit Emit) {
	s := t.s
	// Not its title: the activity is for anyone who may read, and the title is
	// what the person wrote.
	act := perfiles.Activity{Agent: "assistant", Mode: "chat", At: s.now(), Subject: "Conversation", Link: fmt.Sprintf("/chat/%d", t.conv),
		Model: t.info.Model, Verdict: "Answered", Paid: t.info.Paid}
	defer func() {
		act.Duration = s.now().Sub(act.At)
		s.Agents.Record(ctx, act)
	}()
	byName, tools := t.defs()
	s.mu.Lock()
	so, known := s.turns[t.conv]
	s.mu.Unlock()
	// Farranest has restarted with the card open: it cannot tell, so it asks.
	so.sentBack = so.sentBack || !known
	h := &host{t: t, emit: emit, byName: byName, turnSoFar: so}
	l := agentloop.Loop{Provider: t.prov, Host: h, Acts: func(tool string) bool {
		return byName[tool].Effect
	}}
	if t.info.Paid {
		l.Spent = func() bool { return h.tokens >= maxPaidTokens }
	}
	tctx, cancel := context.WithTimeout(ctx, turnTime)
	defer cancel()
	keep := context.WithoutCancel(ctx)
	if h.house == "" && s.House != nil {
		h.house = s.House(tctx, t.c, s.page(keep, t.conv))
	}
	t.house = h.house != ""
	var waits bool
	var err error
	for {
		if t.l.waiting() { // since the card that was confirmed began
			t.take(keep, false, emit)
		}
		msgs, start := s.history(keep, t.conv)
		_, _, err = l.Run(tctx, llm.Request{System: s.Agents.System("assistant", "chat"), Messages: withHouse(msgs, start, h.house), Tools: tools,
			MaxTokens: perfiles.MaxTokens("assistant", "chat"), Reasoning: s.Agents.Reasoning("assistant")})
		waits = err == nil && h.card
		if err != nil || !t.take(keep, false, emit) {
			break
		}
		// What they wrote goes before the next step. An open card is one they did
		// not confirm, as when they write with the turn ended.
		if h.card {
			s.rejectPending(keep, t.conv, emit)
			h.card = false
		}
	}
	act.Tokens = h.tokens - so.tokens // those before a card are in its own row
	s.mu.Lock()
	if s.turns[t.conv] = h.turnSoFar; !waits {
		delete(s.turns, t.conv)
	}
	s.mu.Unlock()
	switch {
	case waits:
		act.Verdict = "Proposes an action"
	case h.acted:
		act.Verdict = "Did an action"
	}
	if err != nil {
		// A cancelled page is not the AI's fault.
		msg := "The AI did not answer: " + err.Error()
		switch {
		case t.l.wasStopped():
			msg = errStopped
		case s.Ctx != nil && s.Ctx.Err() != nil:
			msg = errRestart
		case tctx.Err() != nil:
			msg = errBroken
		case errors.Is(err, errNotSaved), errors.Is(err, agentloop.ErrNotRun):
			msg = err.Error()
		}
		id := s.fail(keep, t.conv, h.msgID, msg)
		if msg != errStopped {
			emit("error", map[string]any{"message": msg})
		}
		if m, err := s.message(keep, id); err == nil {
			emit("message", map[string]any{"message": m})
		}
		act.Verdict, act.Error = "", msg
	}
	t.done(ctx, waits, emit)
}

var errNotSaved = errors.New("Could not save the answer")

// host keeps the steps of a turn in the conversation and tells the page about
// them (agentloop.Host).
type host struct {
	t        *Turn
	emit     Emit
	byName   map[string]mcp.Def
	msgID    int64 // the answer under way
	streamed strings.Builder
	empty    bool // the last answer said nothing, or is asked for again
	acted    bool
	card     bool // a change of the last answer waits for the person
	turnSoFar
}

func (h *host) SentBack() { h.sentBack = true }

func (h *host) Begin(ctx context.Context) (func(string), error) {
	s := h.t.s
	if !h.empty { // an answer that said nothing is asked for again in its place
		id, err := s.insert(ctx, h.t.conv, "assistant", "", "")
		if err != nil {
			return nil, errNotSaved
		}
		h.msgID = id
		if m, err := s.message(ctx, id); err == nil {
			h.emit("message", map[string]any{"message": m})
		}
	}
	h.streamed.Reset()
	return func(d string) {
		h.streamed.WriteString(d)
		h.emit("delta", map[string]any{"messageId": h.msgID, "text": d})
	}, nil
}

// End keeps what arrived, also of an answer that failed halfway.
func (h *host) End(ctx context.Context, m llm.Msg, err error) {
	h.tokens += m.InTokens + m.OutTokens
	text := m.Text
	if err != nil && text == "" {
		text = h.streamed.String()
	} else if text != "" && h.streamed.Len() == 0 {
		h.emit("delta", map[string]any{"messageId": h.msgID, "text": text})
	}
	h.empty = err == nil && strings.TrimSpace(text) == "" && len(m.Calls) == 0 || errors.Is(err, llm.ErrTooLong)
	if h.empty {
		text = ""
	}
	h.t.s.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE chat_messages SET text=? WHERE id=?`, text, h.msgID)
	if text == "" && h.streamed.Len() > 0 {
		// The page has shown what is not an answer.
		if m, err := h.t.s.message(ctx, h.msgID); err == nil {
			h.emit("message", map[string]any{"message": m})
		}
	}
}

func (h *host) Do(ctx context.Context, calls []llm.ToolCall) (results []llm.Msg, wait bool) {
	results, wait, acted := h.t.runCalls(ctx, h.msgID, calls, h.byName, h.sentBack, h.emit)
	h.acted, h.card = h.acted || acted, wait
	// The loop also stops here when the person has written: their message goes
	// after these results.
	return results, wait || h.t.l.waiting()
}

// runCalls runs the calls that only read and the changes that don't need
// asking, and turns the other changes into cards. It returns what the model reads
// of the calls that ran, whether a card waits for the person and whether something
// was done.
func (t *Turn) runCalls(ctx context.Context, msgID int64, calls []llm.ToolCall, byName map[string]mcp.Def, sentBack bool, emit Emit) (results []llm.Msg, pending, acted bool) {
	s := t.s
	keep := context.WithoutCancel(ctx) // stopped or not, what was done is kept
	rs := s.rows(keep, t.conv)
	tainted, about := t.outside || readOutside(rs), theCase(rs, msgID)
	changes, unasked := 0, unasked(rs)
	list := make([]ToolCallView, len(calls))
	for i, c := range calls {
		args := c.Args
		if len(args) == 0 || !json.Valid(args) {
			args = json.RawMessage("{}")
		}
		d, ok := byName[c.Name]
		title := c.Name
		if ok {
			title = d.Title
		}
		if c.Name == "run_command" {
			args = mcp.HideCommand(args) // until there is a card
		}
		list[i] = ToolCallView{ID: c.ID, Name: c.Name, Title: title, Args: args, Effect: d.Effect, Destructive: d.Destructive, Final: d.Destructive && !d.Restorable, State: "running"}
	}
	s.saveCalls(keep, msgID, list)
	answer := func(c llm.ToolCall, v *ToolCallView, text string) {
		results = append(results, llm.Msg{Role: "tool", CallID: c.ID, Name: c.Name, Text: text, Kept: v.Effect, Failed: v.State == "failed"})
	}
	for i, c := range calls {
		v := &list[i]
		var text string
		d, ok := byName[c.Name]
		var args map[string]any
		argsOK := len(c.Args) == 0 || json.Unmarshal(c.Args, &args) == nil
		var judged mcp.Verdict
		if d.Effect && argsOK && ctx.Err() == nil {
			delete(args, "idempotencyKey")
			judged = s.Tools.Judge(ctx, t.c, c.Name, args, about)
			// With these arguments it only looks.
			d.Effect = judged.Class != mcp.Look
			v.Effect = d.Effect
			maps.Copy(args, judged.Exact)
		}
		switch {
		case !ok:
			v.State, v.Summary = "failed", "Tool not available to your user"
			text = "Error: that tool does not exist or this person has no permission to use it." + mcp.Closest(c.Name, slices.Sorted(maps.Keys(byName)))
		case ctx.Err() != nil:
			v.State, v.Summary = "failed", "Not done: the answer was cut"
			text = "Error: the turn was cut before this began: it was not done."
		case !argsOK:
			v.State, v.Summary = "failed", "Invalid arguments"
			text = "Error: the arguments are not valid JSON."
		case judged.Refused != "":
			v.State, v.Summary = "failed", judged.Refused
			text = "Error: " + judged.Refused
		case d.Effect:
			changes++
			if c.Name == "run_command" {
				// The card shows what the approval keeps, not what the model wrote.
				if why, ok := judged.Pins["why"]; ok {
					args["why"] = why
				}
				for k, n := range judged.Names {
					judged.Names[k] = agentproto.ShownName(n)
				}
				judged.Says, _ = agentproto.ShownCommand(judged.Says)
			}
			b, _ := json.Marshal(args)
			if args == nil {
				b = []byte("{}")
			}
			v.Args = b
			v.Action = &Action{Description: describe(d, args, judged.Names), Names: judged.Names}
			if c.Name == "edit_app_config" {
				v.Action.Why, _, _ = strings.Cut(judged.Says, "\n")
			}
			v.Action.Command = judged.Command
			if judged.Says != "" {
				if judged.Says[0] != '\n' {
					v.Action.Description += ": "
				}
				v.Action.Description += judged.Says
			}
			v.Targets = judged.Targets
			if len(v.Targets) == 0 {
				v.Targets = []string{"tool:" + c.Name}
			}
			unsure := s.unsure(keep, t.conv, v.Targets)
			// One change per answer goes alone, and only so many per message; after
			// reading outside text, only on what the case is about; never twice on the
			// same thing in a turn, nor where an earlier one may have been done; and
			// never after it was told to make its calls.
			if !sentBack && !unsure && judged.Class == mcp.Reversible && changes == 1 && unasked < maxUnasked && (!tainted && !t.house || judged.InCase) && !repeats(rs, v.Targets) &&
				ctx.Err() == nil {
				if did, ok := t.act(ctx, msgID, list, v, args, emit); ok {
					acted = true
					tainted = tainted || v.Untrusted
					answer(c, v, did)
					continue
				}
			}
			if c.Name == "edit_app_config" && judged.Pins == nil {
				// The person would say yes without seeing the change.
				v.State, v.Summary, v.Action = "failed", "Not done: what it would change could not be seen", nil
				text = "Error: this needs the person's confirmation, and what it would change could not be worked out to show it to them. It was not done. Read the file again: it may have changed, or already have this change."
				break
			}
			if c.Name == "run_command" && (judged.Command == nil || judged.Pins == nil) {
				v.State, v.Summary, v.Action = "failed", "Not done: the command could not be shown whole", nil
				text = "Error: this needs a person's confirmation, and the command could not be prepared to show it to them. It was not run."
				break
			}
			v.State = "pending"
			if len(judged.Pins) > 0 {
				pinned := maps.Clone(args)
				maps.Copy(pinned, judged.Pins)
				b, _ = json.Marshal(pinned)
			}
			res, err := s.DB.ExecContext(keep, `INSERT INTO chat_actions(conversation_id,message_id,call_id,tool,args,created_at) VALUES(?,?,?,?,?,?)`,
				t.conv, msgID, c.ID, c.Name, string(b), s.now().UnixMilli())
			if err != nil {
				v.State, v.Summary, v.Action = "failed", "Could not prepare the confirmation", nil
				text = "Error: the confirmation could not be prepared."
				break
			}
			id, _ := res.LastInsertId()
			v.Summary = "Waiting for your confirmation"
			v.Action.ID, v.Action.Tainted, v.Action.Unsure = id, tainted || t.house && len(judged.Targets) > 0 && !judged.Named, unsure
			pending = true
			s.saveCalls(keep, msgID, list)
			emit("confirm", map[string]any{"messageId": msgID, "call": *v})
			continue
		default:
			emit("tool", map[string]any{"messageId": msgID, "call": *v})
			res, err := s.Tools.Invoke(ctx, t.c, c.Name, args)
			if res.Sent != nil {
				v.Args, v.Sent = res.Sent, true
			}
			switch {
			case err != nil:
				v.State, v.Summary = "failed", err.Error()
				text = llm.Wrap(c.Name, "Error: "+err.Error())
			case res.IsError:
				v.State, v.Summary, v.Untrusted = "failed", summarize(c.Name, res), len(res.Untrusted) > 0
				tainted = tainted || v.Untrusted
				text = llm.Wrap(c.Name, res.Text)
			default:
				v.State, v.Summary, v.Untrusted = "ran", summarize(c.Name, res), len(res.Untrusted) > 0
				if v.Untrusted {
					tainted = true
				}
				text = res.ForModel(c.Name)
			}
		}
		if c.Name == "run_command" && v.State == "failed" {
			v.Args = mcp.HideCommand(v.Args)
		}
		s.saveResult(keep, t.conv, msgID, list, v, text)
		emit("tool", map[string]any{"messageId": msgID, "call": *v})
		answer(c, v, text)
	}
	t.outside = tainted
	return results, pending, acted
}

// act runs a change without a card and returns what the model reads of it. False: a person has to decide
// it after all, and nothing was done.
func (t *Turn) act(ctx context.Context, msgID int64, list []ToolCallView, v *ToolCallView, args map[string]any, emit Emit) (text string, done bool) {
	s := t.s
	// Written down before it begins: a restart has to know that it may be done.
	if s.saveCalls(context.WithoutCancel(ctx), msgID, list) != nil {
		return "", false
	}
	emit("tool", map[string]any{"messageId": msgID, "call": *v})
	who := t.c
	who.Unasked = true
	var undo []int64
	ctx = context.WithoutCancel(ctx) // what was done is kept
	res, state, summary, text, done := t.change(audit.Watch(ctx, func(id int64) { undo = append(undo, id) }), who, v.Name, args)
	if code, _ := res.Structured["error"].(string); !done || res.IsError && code == "approval_required" {
		return "", false
	}
	v.State, v.Summary = state, summary
	// A hub that started meanwhile has closed it as not known, and may have told so.
	kept, _ := s.message(context.WithoutCancel(ctx), msgID)
	closed := slices.ContainsFunc(kept.Tools, func(k ToolCallView) bool { return k.ID == v.ID && k.State == "interrupted" })
	if closed {
		v.State, v.Summary, text = "interrupted", cutSummary, cutText
	}
	v.Untrusted = len(res.Untrusted) > 0
	now, result := s.now(), v.Summary
	v.Action.DecidedAt, v.Action.Result = &now, &result
	v.Action.Undo = undoOf(who, v.State, undo)
	if !closed {
		s.saveResult(context.WithoutCancel(ctx), t.conv, msgID, list, v, text)
	}
	emit("tool", map[string]any{"messageId": msgID, "call": *v})
	return text, true
}

// undoOf is how to undo a change that was done, when it left exactly one entry that
// can be undone. Only an administrator can (POST /audit/{id}/undo).
func undoOf(who caller.Caller, state string, entries []int64) *ActionUndo {
	if state != "ran" && state != "confirmed" || len(entries) != 1 || !who.Has("admin") {
		return nil
	}
	return &ActionUndo{AuditID: entries[0]}
}

// theCase is what the conversation is about: what the person wrote, of what
// the model had read when it wrote answer, and the page they had open when
// they last wrote.
func theCase(rs []row, answer int64) mcp.Case {
	if i := slices.IndexFunc(rs, func(r row) bool { return r.id == answer }); i >= 0 {
		rs = rs[:i]
	}
	_, _, from := modelReads(rs)
	var cs mcp.Case
	for _, r := range rs {
		if r.role == "user" && r.id >= from {
			cs.Said, cs.Page = append(cs.Said, r.text), r.page
		}
	}
	return cs
}

// repeats: this turn already changed, or tried to, one of these. Something the
// person has just rejected counts too.
func repeats(rs []row, targets []string) bool {
	for _, v := range views(rs[lastUser(rs)+1:]) {
		if v.Effect && slices.ContainsFunc(v.Targets, func(k string) bool { return slices.Contains(targets, k) }) {
			return true
		}
	}
	return false
}

// unsure: a change on one of these was cut in this conversation, in this turn or in
// any before, and may have been done.
func (s *Service) unsure(ctx context.Context, conv int64, targets []string) bool {
	rows, err := s.DB.QueryContext(ctx, `SELECT 'assistant',calls FROM chat_messages WHERE conversation_id=? AND role='assistant' AND calls LIKE '%"state":"interrupted"%'`, conv)
	if err != nil {
		return true
	}
	defer rows.Close()
	var rs []row
	for rows.Next() {
		var r row
		if rows.Scan(&r.role, &r.calls) != nil {
			return true
		}
		rs = append(rs, r)
	}
	return rows.Err() != nil || slices.ContainsFunc(views(rs), func(v ToolCallView) bool {
		return v.State == "interrupted" && slices.ContainsFunc(v.Targets, func(k string) bool { return slices.Contains(targets, k) })
	})
}

// unasked is how many changes this turn has made without a card.
func unasked(rs []row) (n int) {
	for _, v := range views(rs[lastUser(rs)+1:]) {
		if v.Action != nil && v.Action.ID == 0 {
			n++
		}
	}
	return n
}

// resolve records a card's outcome and the tool result the model will read.
func (s *Service) resolve(ctx context.Context, actionID int64, state, summary, toolText string, outside bool, undo *ActionUndo, emit Emit) {
	ctx = context.WithoutCancel(ctx)
	var conv, msgID int64
	var callID, tool string
	if err := s.DB.QueryRowContext(ctx, `SELECT conversation_id,message_id,call_id,tool FROM chat_actions WHERE id=?`, actionID).Scan(&conv, &msgID, &callID, &tool); err != nil {
		return
	}
	now := s.now()
	res, err := s.DB.ExecContext(ctx, `UPDATE chat_actions SET state=?, decided_at=? WHERE id=? AND state IN ('pending','running')`, state, now.UnixMilli(), actionID)
	if err != nil {
		slog.Error("chat: could not close a card", "action", actionID, "err", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return
	}
	m, err := s.message(ctx, msgID)
	if err != nil {
		return
	}
	for i := range m.Tools {
		v := &m.Tools[i]
		if v.ID != callID || v.Action == nil || v.Action.ID != actionID {
			continue
		}
		v.State, v.Summary = state, summary
		v.Action.DecidedAt = &now
		r := summary
		v.Action.Result = &r
		v.Untrusted, v.Action.Undo = outside, undo
		s.saveCalls(ctx, msgID, m.Tools)
		if emit != nil {
			if tool == "run_command" {
				v.Action.End = endOf(state, toolText)
			}
			emit("tool", map[string]any{"messageId": msgID, "call": *v})
		}
	}
	s.insertTool(ctx, conv, callID, tool, toolText)
}

// endOf reads how a command ended in what the model received of it.
func endOf(state, toolText string) *agentproto.CommandEnd {
	if state != "confirmed" && state != "stopped" {
		return nil
	}
	_, body, _ := strings.Cut(toolText, "\n")
	dec := json.NewDecoder(strings.NewReader(body))
	var end agentproto.CommandEnd
	if dec.Decode(&end) != nil || end.State == "" {
		return nil
	}
	// A long one goes with a note of what was left out.
	end.Cut = strings.HasPrefix(body[dec.InputOffset():], "\n(Cut to fit")
	return &end
}

// commandEnds puts on each card how its command ended.
func (s *Service) commandEnds(ctx context.Context, conv int64, msgs []Message) error {
	type said struct {
		msg        int64
		call, text string
	}
	var all []said
	rows, err := s.DB.QueryContext(ctx, `SELECT id,call_id,text FROM chat_messages WHERE conversation_id=? AND role='tool' AND tool_name='run_command' ORDER BY id`, conv)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var r said
		if err := rows.Scan(&r.msg, &r.call, &r.text); err != nil {
			return err
		}
		all = append(all, r)
	}
	for _, m := range msgs {
		for _, v := range m.Tools {
			if v.Name != "run_command" || v.Action == nil {
				continue
			}
			// Some servers use the same call ids again: the first answer after it is its own.
			if i := slices.IndexFunc(all, func(r said) bool { return r.msg > m.ID && r.call == v.ID }); i >= 0 {
				v.Action.End = endOf(v.State, all[i].text)
			}
		}
	}
	return rows.Err()
}

// ttl is how long a card waits for an answer.
func ttl(tool string) time.Duration {
	if tool == "run_command" {
		return agentproto.CommandLife
	}
	return actionTTL
}

// expire closes cards nobody answered in time.
func (s *Service) expire(ctx context.Context, conv int64) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM chat_actions WHERE conversation_id=? AND state='pending' AND created_at<=CASE tool WHEN 'run_command' THEN ? ELSE ? END`, conv,
		s.now().Add(-ttl("run_command")).UnixMilli(), s.now().Add(-actionTTL).UnixMilli())
	if err != nil {
		return
	}
	var ids []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		s.resolve(ctx, id, "expired", "Expired without an answer", "The confirmation expired without an answer: it was not done.", false, nil, nil)
	}
}

const (
	notConfirmed     = "Not confirmed"
	notConfirmedText = "The person did not confirm it (they kept writing): it was not done."
)

// rejectPending: writing something else means «no» to the open cards.
func (s *Service) rejectPending(ctx context.Context, conv int64, emit Emit) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM chat_actions WHERE conversation_id=? AND state='pending'`, conv)
	if err != nil {
		return
	}
	var ids []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		s.resolve(ctx, id, "rejected", notConfirmed, notConfirmedText, false, nil, emit)
	}
}

type row struct {
	id                        int64
	role, text, calls, callID string
	name, page, err           string
	during                    bool // written while the turn ran: it does not start one
}

// rows are the turn under way, however long it is, and the last messages before
// it: what it has read and done decides what may still go without asking.
func (s *Service) rows(ctx context.Context, conv int64) []row {
	rs, err := s.DB.QueryContext(ctx, `SELECT id,role,text,calls,call_id,tool_name,page,coalesce(error,''),during FROM chat_messages
		WHERE conversation_id=?1 AND id>=coalesce((
			SELECT id FROM chat_messages WHERE conversation_id=?1
				AND id<=(SELECT max(id) FROM chat_messages WHERE conversation_id=?1 AND role='user' AND during=0)
			ORDER BY id DESC LIMIT 1 OFFSET 399),0) ORDER BY id`, conv)
	if err != nil {
		return nil
	}
	defer rs.Close()
	var out []row
	for rs.Next() {
		var r row
		if rs.Scan(&r.id, &r.role, &r.text, &r.calls, &r.callID, &r.name, &r.page, &r.err, &r.during) == nil {
			out = append(out, r)
		}
	}
	return out
}

// lastUser is the message the turn started with.
func lastUser(rs []row) int {
	for i := len(rs) - 1; i >= 0; i-- {
		if rs[i].role == "user" && !rs[i].during {
			return i
		}
	}
	return -1
}

// readOutside: the conversation holds data from outside Farranest. Not only
// this turn: the model still reads what earlier ones brought.
func readOutside(rs []row) bool {
	return slices.ContainsFunc(views(rs), func(v ToolCallView) bool { return v.Untrusted })
}

func views(rs []row) []ToolCallView {
	var out []ToolCallView
	for _, r := range rs {
		if r.role == "assistant" {
			var calls []ToolCallView
			json.Unmarshal([]byte(r.calls), &calls)
			out = append(out, calls...)
		}
	}
	return out
}

// history is what the model reads and where in it the turn starts.
func (s *Service) history(ctx context.Context, conv int64) (msgs []llm.Msg, start int) {
	msgs, start, _ = modelReads(s.rows(ctx, conv))
	return msgs, start
}

// page is the one the person had open when they last wrote.
func (s *Service) page(ctx context.Context, conv int64) (p string) {
	s.DB.QueryRowContext(ctx, `SELECT page FROM chat_messages WHERE conversation_id=? AND role='user' ORDER BY id DESC LIMIT 1`, conv).Scan(&p)
	return p
}

// GoOn stands for the person after a turn that was cut: they pressed Continue.
const GoOn = "[Farranest] The person asks you to continue from where you were. What is done is done: do not repeat it."

// modelReads is what the model reads: the last question and all that came after
// it, and before it the last messages, starting at a question too, with every
// tool call followed by its result and what the person wrote in between after them,
// whatever the order they were kept in. turn is where the last question is in msgs and
// from the id of the first.
func modelReads(rs []row) (msgs []llm.Msg, turn int, from int64) {
	// The results of each answer: some servers use the same call ids again.
	results, waits := map[int64]map[string]row{}, map[string]int64{}
	for _, r := range rs {
		switch r.role {
		case "assistant":
			for _, c := range views([]row{r}) {
				waits[c.ID] = r.id
			}
		case "tool":
			if id, ok := waits[r.callID]; ok {
				if results[id] == nil {
					results[id] = map[string]row{}
				}
				results[id][r.callID] = r
				delete(waits, r.callID)
			}
		}
	}
	var ids []int64
	last := 0
	cut := false // the last answer failed and nobody has written since
	for _, r := range rs {
		if cut && r.role == "assistant" {
			msgs, ids = append(msgs, llm.Msg{Role: "user", Text: GoOn}), append(ids, r.id)
			cut = false
		}
		switch r.role {
		case "user":
			cut = false
			if n := len(msgs) - 1; n >= 0 && msgs[n].Role == "user" {
				// Two messages of a person in a row: many templates refuse them.
				msgs[n].Text += "\n\n" + r.text
				if !r.during {
					last = n
				}
				continue
			}
			if !r.during {
				last = len(msgs)
			}
			msgs = append(msgs, llm.Msg{Role: "user", Text: r.text})
		case "assistant":
			m := llm.Msg{Role: "assistant", Text: r.text}
			var answers []llm.Msg
			for _, c := range views([]row{r}) {
				if a, ok := results[r.id][c.ID]; ok {
					m.Calls = append(m.Calls, llm.ToolCall{ID: c.ID, Name: c.Name, Args: c.Args})
					answers = append(answers, llm.Msg{Role: "tool", CallID: c.ID, Name: a.name, Text: a.text, Kept: c.Effect})
				}
			}
			if r.err != "" {
				// It would read a claim of its own as true, or two messages of the
				// person in a row.
				m.Text = strings.TrimSpace(m.Text + "\n\n[Farranest] This turn failed: " + r.err)
				cut = true
			}
			if m.Text == "" && len(m.Calls) == 0 {
				continue
			}
			msgs = append(append(msgs, m), answers...)
		}
		for len(msgs) > len(ids) {
			ids = append(ids, r.id)
		}
	}
	if cut {
		msgs, ids = append(msgs, llm.Msg{Role: "user", Text: GoOn}), append(ids, rs[len(rs)-1].id)
	}
	// From a question on: a tool result cannot come without its call.
	start := max(last-historySize, 0)
	for start < last && msgs[start].Role != "user" {
		start++
	}
	if start < len(msgs) {
		from = ids[start]
	}
	// Results from earlier turns are sent as an excerpt: the model already
	// answered with them, and a long chat would otherwise resend every log on
	// every turn.
	for i := start; i < last; i++ {
		if msgs[i].Role == "tool" && !msgs[i].Kept {
			msgs[i].Text = agentloop.Shorten(msgs[i].Text)
		}
	}
	return msgs[start:], last - start, from
}

// --- texts Farranest writes (never the model) ---

var nouns = map[string][2]string{
	"list_services":   {"service", "services"},
	"list_monitors":   {"monitor", "monitors"},
	"list_incidents":  {"incident", "incidents"},
	"list_machines":   {"machine", "machines"},
	"list_containers": {"container", "containers"},
	"list_units":      {"unit", "units"},
	"list_runbooks":   {"runbook", "runbooks"},
	"list_devices":    {"device", "devices"},
	"list_approvals":  {"approval", "approvals"},
	"list_updates":    {"update", "updates"},
	"list_discovered": {"service", "services"},
	"list_audit":      {"change", "changes"},
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func summarize(tool string, res mcp.Result) string {
	switch {
	case res.Approval:
		return "Waiting for a person's approval"
	case res.IsError:
		t := strings.TrimSpace(res.Text)
		if utf8.RuneCountInString(t) > 200 {
			t = string([]rune(t)[:199]) + "…"
		}
		return t
	}
	sc := res.Structured
	if tool == "run_command" {
		return commandEnd(sc)
	}
	if items, ok := sc["items"].([]any); ok && (len(sc) == 1 || sc["note"] != nil) {
		if n, ok := nouns[tool]; ok {
			return count(len(items), n[0], n[1])
		}
		if strings.HasSuffix(tool, "_logs") {
			return count(len(items), "line", "lines")
		}
		return count(len(items), "result", "results")
	}
	if lines, ok := sc["lines"].([]any); ok {
		return count(len(lines), "line", "lines")
	}
	if mcp.Outside(tool) || strings.HasPrefix(tool, "get_") || tool == "read_knowledge" || strings.HasPrefix(tool, "list_") || strings.HasSuffix(tool, "_summary") || strings.HasSuffix(tool, "_metrics") || strings.HasSuffix(tool, "_logs") {
		return "Queried"
	}
	return "Done"
}

func commandEnd(sc map[string]any) string {
	switch state, _ := sc["state"].(string); state {
	case "timeout":
		return "Stopped: it took too long"
	case "stopped":
		return fmt.Sprintf("A person stopped it after %v seconds", sc["seconds"])
	case "done":
		// The exit code is a number in the answer, whichever type it was read into.
		return fmt.Sprintf("Exit code %v", sc["exitCode"])
	}
	return "Nobody knows how it ended"
}

// describe is the card's text: the tool's title and its arguments, as Farranest
// reads them. The model's own words never reach the card.
func describe(d mcp.Def, args map[string]any, names map[string]string) string {
	keys := make([]string, 0, len(args))
	for k, v := range args {
		// A script squeezed into one line hides what it does; the card shows
		// these whole, with their line breaks, under the description.
		if s, _ := v.(string); k == "idempotencyKey" || blockArgs[k] || d.Name == "edit_app_config" && k != "container" && k != "path" || d.Name == "run_command" && k != "machineId" || strings.ContainsAny(s, "\r\n") {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		name := names[k]
		if k == "auditId" || k == "actionId" {
			name = "" // the call says it after its arguments
		}
		if k == "container" && name != "" {
			parts = append(parts, "\""+name+"\"")
			continue
		}
		if k == "container" {
			// "1:immich-server" is how tools name a container; a person reads "immich-server on machine 1".
			c, _ := args[k].(string)
			if m, name, ok := strings.Cut(c, ":"); ok {
				parts = append(parts, "\""+name+"\" on machine "+m)
			} else {
				parts = append(parts, "\""+c+"\" on the Farranest host")
			}
			continue
		}
		label, ok := argLabels[k]
		if !ok {
			label = k
		}
		if k == "target" && (d.Name == "create_monitor" || d.Name == "edit_monitor") {
			label = "address"
		}
		if name != "" {
			parts = append(parts, label+" \""+name+"\"")
			continue
		}
		parts = append(parts, label+" "+argText(args[k]))
	}
	desc := d.Title
	if len(parts) > 0 {
		desc += ": " + strings.Join(parts, ", ")
	}
	if d.Destructive && !d.Restorable {
		desc += ". This cannot be undone."
	}
	return desc
}

var blockArgs = map[string]bool{"script": true, "plan": true, "criteria": true, "thresholds": true}

var argLabels = map[string]string{
	"unit": "unit", "machineId": "machine", "monitorId": "monitor", "monitorIds": "monitors",
	"minutes": "minutes", "reason": "reason", "maintenanceId": "window", "runbookId": "runbook", "target": "container",
	"dryRun": "dry run", "runId": "update", "fixId": "proposal", "tag": "version",
	"mac": "device", "known": "known", "name": "name", "incidentId": "incident",
	"serviceId": "service", "discoveredId": "discovered service", "auditId": "audit entry",
	"vmid": "number", "taskId": "task", "agentId": "agent", "actionId": "autopilot action",
}

func argText(v any) string {
	switch x := v.(type) {
	case string:
		return "\"" + x + "\""
	case float64:
		if x == float64(int64(x)) {
			return fmt.Sprint(int64(x))
		}
		return fmt.Sprint(x)
	case bool:
		if x {
			return "yes"
		}
		return "no"
	case []any:
		var out []string
		for _, e := range x {
			out = append(out, argText(e))
		}
		return strings.Join(out, ", ")
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// ToolInfo is what ChatStatus lists.
type ToolInfo struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Effect      bool   `json:"effect"`
	Destructive bool   `json:"destructive"`
}

// Status is ChatStatus for c.
func (s *Service) Status(c caller.Caller) map[string]any {
	_, info := s.provider()
	tools := []ToolInfo{}
	for _, d := range s.Tools.Defs(c) {
		tools = append(tools, ToolInfo{d.Name, d.Title, d.Effect, d.Destructive})
	}
	nul := func(v string) any {
		if v == "" {
			return nil
		}
		return v
	}
	var reason any
	if !info.Enabled {
		r := info.Reason
		if r == "" {
			r = "not_configured"
		}
		reason = r
	}
	return map[string]any{"enabled": info.Enabled, "provider": nul(info.Provider), "model": info.Model, "endpoint": info.Endpoint,
		"source": nul(info.Source), "reason": reason, "tools": tools}
}

// Server is GET /api/v1/chat/server: what the AI server is doing now; null
// when it does not say (only RustingStrata does).
func (s *Service) Server(ctx context.Context) *ServerStats {
	if s.Stats == nil {
		return nil
	}
	return s.Stats(ctx)
}

// Test makes one short call with a dummy tool to the client p of a
// connection (Settings › AI, "Test"); p nil is the reason in info.
func Test(ctx context.Context, p llm.Provider, info Info) settings.AITest {
	if p == nil {
		return settings.AITest{Model: info.Model, Error: (&UnavailableError{info.Reason}).Error()}
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	start := time.Now()
	out, err := p.Stream(ctx, llm.Request{
		System:    "You are a connection test. Answer with a single word.",
		Messages:  []llm.Msg{{Role: "user", Text: "Call the ping_farranest tool with no arguments."}},
		Tools:     []llm.ToolDef{{Name: "ping_farranest", Description: "Checks that you can use tools.", Schema: map[string]any{"type": "object", "properties": map[string]any{}}}},
		MaxTokens: 100,
	}, nil)
	res := settings.AITest{OK: err == nil, Model: info.Model, LatencyMs: time.Since(start).Milliseconds(),
		Tools: slices.ContainsFunc(out.Calls, func(c llm.ToolCall) bool { return c.Name == "ping_farranest" })}
	if errors.Is(err, llm.ErrOnlyReasoned) {
		res.OK = true // it answers; whether it can call tools is not known
	} else if err != nil {
		res.Error = err.Error()
	}
	return res
}
