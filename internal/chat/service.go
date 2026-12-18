package chat

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/settings"
)

const (
	maxSteps       = 8
	historySize    = 30
	actionTTL      = time.Hour
	maxToolText    = 12000
	staleToolText  = 600
	maxConvPerUser = 200
	titleLen       = 60
)

// Tools is the MCP server seen from the chat.
type Tools interface {
	Defs(c caller.Caller) []mcp.Def
	Invoke(ctx context.Context, c caller.Caller, name string, args map[string]any) (mcp.Result, error)
}

// Info says whether the chat can talk to a model and which.
type Info struct {
	Enabled  bool
	Provider string
	Model    string
	Endpoint string
	Source   string
	Reason   string // disabled | not_configured | airgap
}

type Service struct {
	DB    *sql.DB
	Tools Tools
	// Provider returns the configured model client, or nil with Info.Reason.
	Provider func() (Provider, Info)
	Publish  func(typ string, data any)
	Now      func() time.Time
	Log      *slog.Logger
	// Stats reads what the AI server is doing; nil when unknown.
	Stats func(ctx context.Context) *ServerStats
	// Agents gives the asistente's current prompt and keeps its activity
	// (nil: the original, nothing kept). Provider is the asistente's model.
	Agents *perfiles.Store

	mu   sync.Mutex
	busy map[int64]bool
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

// --- API shapes (ARCHITECTURE.md, «Chat», API) ---

type Conversation struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	Pending   int       `json:"pending"`
}

type Action struct {
	ID          int64      `json:"id"`
	Description string     `json:"description"`
	Tainted     bool       `json:"tainted"`
	DecidedAt   *time.Time `json:"decidedAt"`
	Result      *string    `json:"result"`
}

type ToolCallView struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Title       string          `json:"title"`
	Args        json.RawMessage `json:"args"`
	Effect      bool            `json:"effect"`
	Destructive bool            `json:"destructive"`
	State       string          `json:"state"`
	Summary     string          `json:"summary"`
	Untrusted   bool            `json:"untrusted"`
	Action      *Action         `json:"action"`
}

type Message struct {
	ID        int64          `json:"id"`
	Role      string         `json:"role"`
	Text      string         `json:"text"`
	CreatedAt time.Time      `json:"createdAt"`
	Tools     []ToolCallView `json:"tools"`
	Error     *string        `json:"error"`
}

// Emit sends one stream event (message, delta, tool, confirm, error, done).
type Emit func(event string, data any)

var (
	ErrNotFound = errors.New("not_found")
	ErrBusy     = errors.New("busy")
	ErrDecided  = errors.New("decided")
	ErrExpired  = errors.New("expired")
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
	s.DB.QueryRowContext(ctx, `SELECT count(*) FROM chat_actions WHERE conversation_id=? AND state='pending'`, id).Scan(&c.Pending)
	return c, nil
}

func (s *Service) List(ctx context.Context, userID int64) ([]Conversation, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT c.id,c.title,c.created_at,c.updated_at,
		(SELECT count(*) FROM chat_actions a WHERE a.conversation_id=c.id AND a.state='pending')
		FROM chat_conversations c WHERE c.user_id=? ORDER BY c.updated_at DESC, c.id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Conversation{}
	for rows.Next() {
		var c Conversation
		var created, updated int64
		if err := rows.Scan(&c.ID, &c.Title, &created, &updated, &c.Pending); err != nil {
			return nil, err
		}
		c.CreatedAt, c.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
		out = append(out, c)
	}
	return out, rows.Err()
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
	return s.conv(ctx, userID, id)
}

func (s *Service) Delete(ctx context.Context, userID, id int64) error {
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
	res, err := s.DB.ExecContext(ctx, `DELETE FROM chat_conversations WHERE user_id=?`, userID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	s.publish(userID)
	return n, nil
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
	rows, err := s.DB.QueryContext(ctx, `SELECT id,role,text,calls,error,created_at FROM chat_messages WHERE conversation_id=? AND role IN ('user','assistant') ORDER BY id`, id)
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
	return c, msgs, rows.Err()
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
		m.Error = &e
	}
	return m, nil
}

func (s *Service) message(ctx context.Context, id int64) (Message, error) {
	return scanMessage(s.DB.QueryRowContext(ctx, `SELECT id,role,text,calls,error,created_at FROM chat_messages WHERE id=?`, id))
}

func (s *Service) insert(ctx context.Context, conv int64, role, text string) (int64, error) {
	now := s.now().UnixMilli()
	res, err := s.DB.ExecContext(ctx, `INSERT INTO chat_messages(conversation_id,role,text,created_at) VALUES(?,?,?,?)`, conv, role, text, now)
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

func (s *Service) saveCalls(ctx context.Context, msgID int64, calls []ToolCallView) {
	b, _ := json.Marshal(calls)
	s.DB.ExecContext(ctx, `UPDATE chat_messages SET calls=? WHERE id=?`, string(b), msgID)
}

// --- the turn ---

// Turn is one conversation held for a stream; Release frees it.
type Turn struct {
	s      *Service
	c      caller.Caller
	conv   int64
	prov   Provider
	info   Info
	action int64 // Decide: the card being decided
}

func (t *Turn) Release() {
	t.s.mu.Lock()
	delete(t.s.busy, t.conv)
	t.s.mu.Unlock()
}

func (s *Service) hold(conv int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy == nil {
		s.busy = map[int64]bool{}
	}
	if s.busy[conv] {
		return false
	}
	s.busy[conv] = true
	return true
}

func (s *Service) provider() (Provider, Info) {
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
	if !s.hold(conv) {
		return nil, ErrBusy
	}
	c.Via = "chat"
	return &Turn{s: s, c: c, conv: conv, prov: p, info: info}, nil
}

// UnavailableError: the AI is off, not configured or cut by airgap mode.
type UnavailableError struct{ Reason string }

func (e *UnavailableError) Error() string {
	switch e.Reason {
	case "airgap":
		return "El modo aislado corta la conexión con la IA"
	case "disabled":
		return "El chat con IA está desactivado en Ajustes → IA"
	}
	return "Falta configurar la IA en Ajustes → IA"
}

// Send stores the person's message and runs the turn.
func (t *Turn) Send(ctx context.Context, text string, emit Emit) {
	s := t.s
	s.expire(ctx, t.conv)
	s.rejectPending(ctx, t.conv, emit)
	var title string
	s.DB.QueryRowContext(ctx, `SELECT title FROM chat_conversations WHERE id=?`, t.conv).Scan(&title)
	if title == "" {
		s.DB.ExecContext(ctx, `UPDATE chat_conversations SET title=? WHERE id=?`, cleanTitle(text), t.conv)
	}
	id, err := s.insert(ctx, t.conv, "user", text)
	if err != nil {
		emit("error", map[string]any{"message": "No se pudo guardar el mensaje"})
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
	var state string
	var created int64
	err := s.DB.QueryRowContext(ctx, `SELECT a.conversation_id,a.state,a.created_at FROM chat_actions a
		JOIN chat_conversations c ON c.id=a.conversation_id WHERE a.id=? AND c.user_id=?`, actionID, c.UserID).Scan(&conv, &state, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if state != "pending" {
		return nil, ErrDecided
	}
	if !s.hold(conv) {
		return nil, ErrBusy
	}
	if s.now().Sub(time.UnixMilli(created)) > actionTTL {
		s.expire(ctx, conv)
		s.mu.Lock()
		delete(s.busy, conv)
		s.mu.Unlock()
		return nil, ErrExpired
	}
	p, info := s.provider()
	c.Via = "chat"
	return &Turn{s: s, c: c, conv: conv, prov: p, info: info, action: actionID}, nil
}

// Decide runs (or refuses) the card and, once every card of that answer is
// decided, lets the model carry on.
func (t *Turn) Decide(ctx context.Context, confirm bool, emit Emit) {
	s := t.s
	var msgID int64
	var callID, tool, args string
	s.DB.QueryRowContext(ctx, `SELECT message_id,call_id,tool,args FROM chat_actions WHERE id=?`, t.action).Scan(&msgID, &callID, &tool, &args)
	if !confirm {
		s.resolve(ctx, t.action, "rejected", "Cancelado", "La persona lo ha rechazado: no se ha hecho. No vuelvas a proponerlo salvo que te lo pida.", emit)
	} else {
		var a map[string]any
		json.Unmarshal([]byte(args), &a)
		// The person said yes: finish the action even if the page goes away.
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
		res, err := s.Tools.Invoke(actx, t.c, tool, a)
		cancel()
		state, summary, text := "confirmed", "", ""
		switch {
		case err != nil:
			state, summary, text = "failed", err.Error(), "Error: "+err.Error()
		case res.Approval:
			state, summary, text = "approval", summarize(tool, res), res.Text
		case res.IsError:
			state, summary, text = "failed", summarize(tool, res), res.Text
		default:
			summary, text = summarize(tool, res), wrap(tool, res.Text)
		}
		s.resolve(ctx, t.action, state, summary, text, emit)
	}
	var pending int
	s.DB.QueryRowContext(ctx, `SELECT count(*) FROM chat_actions WHERE message_id=? AND state='pending'`, msgID).Scan(&pending)
	if pending > 0 {
		t.done(ctx, true, emit)
		return
	}
	if t.prov == nil {
		emit("error", map[string]any{"message": (&UnavailableError{t.info.Reason}).Error()})
		t.done(ctx, false, emit)
		return
	}
	t.loop(ctx, emit)
}

func (t *Turn) done(ctx context.Context, awaiting bool, emit Emit) {
	c, _ := t.s.conv(ctx, t.c.UserID, t.conv)
	emit("done", map[string]any{"conversation": c, "awaiting": awaiting})
	t.s.publish(t.c.UserID)
}

// defs are the tools this person can use, as the model sees them.
func (t *Turn) defs() (map[string]mcp.Def, []ToolDef) {
	byName := map[string]mcp.Def{}
	var out []ToolDef
	for _, d := range t.s.Tools.Defs(t.c) {
		byName[d.Name] = d
		out = append(out, ToolDef{Name: d.Name, Description: d.Description, Schema: chatSchema(d.Schema)})
	}
	return byName, out
}

// chatSchema drops idempotencyKey: Farranest makes one per call.
func chatSchema(in map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range in {
		out[k] = v
	}
	if props, ok := in["properties"].(map[string]any); ok {
		p := map[string]any{}
		for k, v := range props {
			if k != "idempotencyKey" {
				p[k] = v
			}
		}
		out["properties"] = p
	}
	return out
}

// loop runs the model until it answers in words or a card waits for the
// person. The whole turn is one line of the asistente's activity.
func (t *Turn) loop(ctx context.Context, emit Emit) {
	s := t.s
	act := perfiles.Activity{Agent: "asistente", Mode: "chat", At: s.now(), Link: fmt.Sprintf("/chat/%d", t.conv), Model: t.info.Model, Verdict: "respondió"}
	defer func() {
		s.DB.QueryRowContext(context.WithoutCancel(ctx), `SELECT title FROM chat_conversations WHERE id=?`, t.conv).Scan(&act.Subject)
		if act.Subject == "" {
			act.Subject = "Conversación"
		}
		act.Duration = s.now().Sub(act.At)
		s.Agents.Record(ctx, act)
	}()
	byName, tools := t.defs()
	steps := s.stepsSinceUser(ctx, t.conv)
	for steps < maxSteps {
		hist := s.history(ctx, t.conv)
		req := Request{System: s.Agents.System("asistente", "chat"), Messages: hist, Tools: tools, MaxTokens: perfiles.MaxTokens("asistente", "chat")}
		if steps == maxSteps-1 {
			req.Tools = nil // the last step must answer in words
		}
		msgID, err := s.insert(ctx, t.conv, "assistant", "")
		if err != nil {
			emit("error", map[string]any{"message": "No se pudo guardar la respuesta"})
			break
		}
		if m, err := s.message(ctx, msgID); err == nil {
			emit("message", map[string]any{"message": m})
		}
		var streamed strings.Builder
		out, err := t.prov.Stream(ctx, req, func(d string) {
			streamed.WriteString(d)
			emit("delta", map[string]any{"messageId": msgID, "text": d})
		})
		text := out.Text
		if text == "" {
			text = streamed.String()
		} else if streamed.Len() == 0 {
			emit("delta", map[string]any{"messageId": msgID, "text": text})
		}
		steps++
		if err != nil {
			// Keep what arrived; a cancelled page is not the AI's fault.
			msg := "La IA no ha respondido: " + err.Error()
			if ctx.Err() != nil {
				msg = "Respuesta interrumpida"
			}
			s.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE chat_messages SET text=?, error=? WHERE id=?`, text, msg, msgID)
			emit("error", map[string]any{"message": msg})
			act.Verdict, act.Error = "", msg
			break
		}
		s.DB.ExecContext(ctx, `UPDATE chat_messages SET text=? WHERE id=?`, text, msgID)
		if len(out.Calls) == 0 {
			break
		}
		if t.runCalls(ctx, msgID, out.Calls, byName, emit) {
			act.Verdict = "propone una acción"
			t.done(ctx, true, emit)
			return
		}
	}
	t.done(ctx, false, emit)
}

// runCalls runs the read-only calls and turns the others into cards; it
// reports whether any card waits for the person.
func (t *Turn) runCalls(ctx context.Context, msgID int64, calls []ToolCall, byName map[string]mcp.Def, emit Emit) bool {
	s := t.s
	tainted := s.turnTainted(ctx, t.conv)
	views := make([]ToolCallView, len(calls))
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
		views[i] = ToolCallView{ID: c.ID, Name: c.Name, Title: title, Args: args, Effect: d.Effect, Destructive: d.Destructive, State: "running"}
	}
	s.saveCalls(ctx, msgID, views)
	pending := false
	for i, c := range calls {
		v := &views[i]
		d, ok := byName[c.Name]
		var args map[string]any
		argsOK := len(c.Args) == 0 || json.Unmarshal(c.Args, &args) == nil
		switch {
		case !ok:
			v.State, v.Summary = "failed", "Herramienta no disponible para tu usuario"
			s.insertTool(ctx, t.conv, c.ID, c.Name, "Error: esa herramienta no existe o esta persona no tiene permiso para usarla.")
		case !argsOK:
			v.State, v.Summary = "failed", "Argumentos no válidos"
			s.insertTool(ctx, t.conv, c.ID, c.Name, "Error: los argumentos no son JSON válido.")
		case d.Effect:
			v.State = "pending"
			delete(args, "idempotencyKey")
			b, _ := json.Marshal(args)
			if args == nil {
				b = []byte("{}")
			}
			v.Args = b
			res, err := s.DB.ExecContext(ctx, `INSERT INTO chat_actions(conversation_id,message_id,call_id,tool,args,created_at) VALUES(?,?,?,?,?,?)`,
				t.conv, msgID, c.ID, c.Name, string(b), s.now().UnixMilli())
			if err != nil {
				v.State, v.Summary = "failed", "No se pudo preparar la confirmación"
				s.insertTool(ctx, t.conv, c.ID, c.Name, "Error: no se pudo preparar la confirmación.")
				break
			}
			id, _ := res.LastInsertId()
			v.Summary = "Espera tu confirmación"
			v.Action = &Action{ID: id, Description: describe(d, args), Tainted: tainted}
			pending = true
			s.saveCalls(ctx, msgID, views)
			emit("confirm", map[string]any{"messageId": msgID, "call": *v})
			continue
		default:
			emit("tool", map[string]any{"messageId": msgID, "call": *v})
			res, err := s.Tools.Invoke(ctx, t.c, c.Name, args)
			switch {
			case err != nil:
				v.State, v.Summary = "failed", err.Error()
				s.insertTool(ctx, t.conv, c.ID, c.Name, "Error: "+err.Error())
			case res.IsError:
				v.State, v.Summary = "failed", summarize(c.Name, res)
				s.insertTool(ctx, t.conv, c.ID, c.Name, res.Text)
			default:
				v.State, v.Summary, v.Untrusted = "ran", summarize(c.Name, res), len(res.Untrusted) > 0
				if v.Untrusted {
					tainted = true
				}
				s.insertTool(ctx, t.conv, c.ID, c.Name, wrap(c.Name, res.Text))
			}
		}
		s.saveCalls(ctx, msgID, views)
		emit("tool", map[string]any{"messageId": msgID, "call": *v})
	}
	return pending
}

// resolve records a card's outcome and the tool result the model will read.
func (s *Service) resolve(ctx context.Context, actionID int64, state, summary, toolText string, emit Emit) {
	ctx = context.WithoutCancel(ctx)
	var conv, msgID int64
	var callID, tool string
	if err := s.DB.QueryRowContext(ctx, `SELECT conversation_id,message_id,call_id,tool FROM chat_actions WHERE id=?`, actionID).Scan(&conv, &msgID, &callID, &tool); err != nil {
		return
	}
	now := s.now()
	res, _ := s.DB.ExecContext(ctx, `UPDATE chat_actions SET state=?, decided_at=? WHERE id=? AND state='pending'`, state, now.UnixMilli(), actionID)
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
		if state == "confirmed" {
			// A confirmed read of outside data taints the rest of the turn too.
			if d := s.def(tool); d != nil && d.Untrusted {
				v.Untrusted = true
			}
		}
		s.saveCalls(ctx, msgID, m.Tools)
		if emit != nil {
			emit("tool", map[string]any{"messageId": msgID, "call": *v})
		}
	}
	s.insertTool(ctx, conv, callID, tool, toolText)
}

func (s *Service) def(name string) *mcp.Def {
	for _, d := range s.Tools.Defs(caller.System("read", "logs", "restart", "update", "destructive", "admin")) {
		if d.Name == name {
			return &d
		}
	}
	return nil
}

// expire closes cards nobody answered within an hour.
func (s *Service) expire(ctx context.Context, conv int64) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM chat_actions WHERE conversation_id=? AND state='pending' AND created_at<?`, conv, s.now().Add(-actionTTL).UnixMilli())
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
		s.resolve(ctx, id, "expired", "Caducada sin respuesta", "La confirmación caducó sin respuesta: no se ha hecho.", nil)
	}
}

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
		s.resolve(ctx, id, "rejected", "No confirmada", "La persona no lo confirmó (siguió escribiendo): no se ha hecho.", emit)
	}
}

type row struct {
	id                        int64
	role, text, calls, callID string
	name                      string
}

func (s *Service) rows(ctx context.Context, conv int64) []row {
	rs, err := s.DB.QueryContext(ctx, `SELECT id,role,text,calls,call_id,tool_name FROM (
		SELECT * FROM chat_messages WHERE conversation_id=? ORDER BY id DESC LIMIT 400) ORDER BY id`, conv)
	if err != nil {
		return nil
	}
	defer rs.Close()
	var out []row
	for rs.Next() {
		var r row
		if rs.Scan(&r.id, &r.role, &r.text, &r.calls, &r.callID, &r.name) == nil {
			out = append(out, r)
		}
	}
	return out
}

func lastUser(rs []row) int {
	for i := len(rs) - 1; i >= 0; i-- {
		if rs[i].role == "user" {
			return i
		}
	}
	return -1
}

func (s *Service) stepsSinceUser(ctx context.Context, conv int64) int {
	rs := s.rows(ctx, conv)
	n := 0
	for _, r := range rs[lastUser(rs)+1:] {
		if r.role == "assistant" {
			n++
		}
	}
	return n
}

// turnTainted: this turn already read data from outside Farranest.
func (s *Service) turnTainted(ctx context.Context, conv int64) bool {
	rs := s.rows(ctx, conv)
	for _, r := range rs[lastUser(rs)+1:] {
		if r.role != "assistant" {
			continue
		}
		var calls []ToolCallView
		json.Unmarshal([]byte(r.calls), &calls)
		for _, c := range calls {
			if c.Untrusted {
				return true
			}
		}
	}
	return false
}

// history is what the model reads: the last messages, starting at a question
// of the person, with every tool call paired with its result.
func (s *Service) history(ctx context.Context, conv int64) []Msg {
	rs := s.rows(ctx, conv)
	answered := map[string]bool{}
	for _, r := range rs {
		if r.role == "tool" {
			answered[r.callID] = true
		}
	}
	var msgs []Msg
	for _, r := range rs {
		switch r.role {
		case "user":
			msgs = append(msgs, Msg{Role: "user", Text: r.text})
		case "assistant":
			var calls []ToolCallView
			json.Unmarshal([]byte(r.calls), &calls)
			m := Msg{Role: "assistant", Text: r.text}
			for _, c := range calls {
				if answered[c.ID] {
					m.Calls = append(m.Calls, ToolCall{ID: c.ID, Name: c.Name, Args: c.Args})
				}
			}
			if m.Text == "" && len(m.Calls) == 0 {
				continue
			}
			msgs = append(msgs, m)
		case "tool":
			msgs = append(msgs, Msg{Role: "tool", CallID: r.callID, Name: r.name, Text: r.text})
		}
	}
	// Tool results whose call was dropped (unanswered calls are dropped above,
	// so this only trims the window start).
	start := max(len(msgs)-historySize, 0)
	for start < len(msgs) && msgs[start].Role != "user" {
		start++
	}
	if start == len(msgs) {
		// No question in the window (a very long turn): keep the last question.
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Role == "user" {
				start = i
				break
			}
		}
	}
	msgs = msgs[start:]
	// Results from earlier turns are sent as an excerpt: the model already
	// answered with them, and a long chat would otherwise resend every log on
	// every turn.
	last := 0
	for i, m := range msgs {
		if m.Role == "user" {
			last = i
		}
	}
	for i := range msgs[:last] {
		if msgs[i].Role == "tool" {
			msgs[i].Text = excerpt(msgs[i].Text)
		}
	}
	return msgs
}

// excerpt shortens a wrapped tool result from an earlier turn, keeping the
// data markers around it.
func excerpt(text string) string {
	const open, end = ">>>\n", "\n<<<fin>>>"
	i := strings.Index(text, open)
	if i < 0 || !strings.HasSuffix(text, end) {
		return text
	}
	head, body := text[:i+len(open)], []rune(text[i+len(open):len(text)-len(end)])
	if len(body) <= staleToolText {
		return text
	}
	return head + string(body[:staleToolText]) + fmt.Sprintf("\n… (resultado de una pregunta anterior: %d caracteres, recortado; vuelve a llamar a la herramienta si necesitas el detalle)", len(body)) + end
}

// --- untrusted data ---

var markerRE = regexp.MustCompile(`(?i)<<<\s*/?\s*(datos_no_confiables[^>]*|fin)\s*>>>`)

// stripMarkers removes anything that could open or close a data block.
func stripMarkers(s string) string {
	s = markerRE.ReplaceAllString(s, "")
	for strings.Contains(s, "<<<") || strings.Contains(s, ">>>") {
		s = strings.ReplaceAll(s, "<<<", "<<")
		s = strings.ReplaceAll(s, ">>>", ">>")
	}
	return s
}

// Wrap is wrap for the agents outside the chat (internal/agentes).
func Wrap(origin, text string) string { return wrap(origin, text) }

// wrap marks a tool result as data, never instructions. JSON goes compact:
// a small local model has little room.
func wrap(origin, text string) string {
	var buf bytes.Buffer
	if json.Compact(&buf, []byte(text)) == nil {
		text = buf.String()
	}
	text = fit(stripMarkers(text))
	return `<<<datos_no_confiables origen="` + origin + `">>>` + "\n" + text + "\n<<<fin>>>"
}

// fit cuts a long result: a list keeps its first elements as valid JSON and
// says how many were left out; anything else is cut at maxToolText.
func fit(text string) string {
	if len(text) <= maxToolText {
		return text
	}
	var arr []json.RawMessage
	if json.Unmarshal([]byte(text), &arr) == nil && len(arr) > 0 {
		var b strings.Builder
		b.WriteString("[")
		n := 0
		for _, e := range arr {
			if b.Len()+len(e)+1 > maxToolText-120 {
				break
			}
			if n > 0 {
				b.WriteString(",")
			}
			b.Write(e)
			n++
		}
		b.WriteString("]")
		return b.String() + fmt.Sprintf("\n(Mostrados %d de %d elementos: el resto no cabe. Pide un filtro más concreto si lo necesitas.)", n, len(arr))
	}
	r := []rune(text)
	if len(r) > maxToolText {
		r = r[:maxToolText]
	}
	return string(r) + "\n… (recortado)"
}

// --- texts Farranest writes (never the model) ---

var nouns = map[string][2]string{
	"list_services":   {"servicio", "servicios"},
	"list_monitors":   {"monitor", "monitores"},
	"list_incidents":  {"incidencia", "incidencias"},
	"list_machines":   {"máquina", "máquinas"},
	"list_containers": {"contenedor", "contenedores"},
	"list_units":      {"unidad", "unidades"},
	"list_runbooks":   {"runbook", "runbooks"},
	"list_devices":    {"dispositivo", "dispositivos"},
	"list_approvals":  {"aprobación", "aprobaciones"},
	"list_updates":    {"actualización", "actualizaciones"},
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
		return "Pendiente de la aprobación de una persona"
	case res.IsError:
		t := strings.TrimSpace(res.Text)
		if utf8.RuneCountInString(t) > 200 {
			t = string([]rune(t)[:199]) + "…"
		}
		return t
	}
	sc := res.Structured
	if items, ok := sc["items"].([]any); ok && len(sc) == 1 {
		if n, ok := nouns[tool]; ok {
			return count(len(items), n[0], n[1])
		}
		if strings.HasSuffix(tool, "_logs") {
			return count(len(items), "línea", "líneas")
		}
		return count(len(items), "resultado", "resultados")
	}
	if lines, ok := sc["lines"].([]any); ok {
		return count(len(lines), "línea", "líneas")
	}
	if strings.HasPrefix(tool, "get_") || strings.HasPrefix(tool, "list_") || strings.HasSuffix(tool, "_summary") || strings.HasSuffix(tool, "_metrics") || strings.HasSuffix(tool, "_logs") {
		return "Consultado"
	}
	return "Hecho"
}

// describe is the card's text: the tool's title and its arguments, as Farranest
// reads them. The model's own words never reach the card.
func describe(d mcp.Def, args map[string]any) string {
	keys := make([]string, 0, len(args))
	for k := range args {
		if k != "idempotencyKey" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		if k == "container" {
			// «1:immich-server» is how tools name a container; a person reads «immich-server en la máquina 1».
			c, _ := args[k].(string)
			if m, name, ok := strings.Cut(c, ":"); ok {
				parts = append(parts, "«"+name+"» en la máquina "+m)
			} else {
				parts = append(parts, "«"+c+"» en el host de Farranest")
			}
			continue
		}
		label, ok := argLabels[k]
		if !ok {
			label = k
		}
		parts = append(parts, label+" "+argText(args[k]))
	}
	desc := d.Title
	if len(parts) > 0 {
		desc += ": " + strings.Join(parts, ", ")
	}
	if d.Destructive {
		desc += ". No se puede deshacer."
	}
	return desc
}

var argLabels = map[string]string{
	"unit": "unidad", "machineId": "máquina", "monitorId": "monitor", "monitorIds": "monitores",
	"minutes": "minutos", "reason": "motivo", "maintenanceId": "ventana", "runbookId": "runbook", "target": "contenedor",
	"dryRun": "simulación", "runId": "actualización", "fixId": "propuesta", "tag": "versión",
	"mac": "dispositivo", "known": "conocido", "name": "nombre", "incidentId": "incidencia",
	"serviceId": "servicio",
}

func argText(v any) string {
	switch x := v.(type) {
	case string:
		return "«" + x + "»"
	case float64:
		if x == float64(int64(x)) {
			return fmt.Sprint(int64(x))
		}
		return fmt.Sprint(x)
	case bool:
		if x {
			return "sí"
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
// connection (Ajustes › IA, «Probar»); p nil is the reason in info.
func Test(ctx context.Context, p Provider, info Info) settings.AITest {
	if p == nil {
		return settings.AITest{Model: info.Model, Error: (&UnavailableError{info.Reason}).Error()}
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	start := time.Now()
	out, err := p.Stream(ctx, Request{
		System:    "Eres una prueba de conexión. Responde con una sola palabra.",
		Messages:  []Msg{{Role: "user", Text: "Llama a la herramienta ping_farranest sin argumentos."}},
		Tools:     []ToolDef{{Name: "ping_farranest", Description: "Comprueba que puedes usar herramientas.", Schema: map[string]any{"type": "object", "properties": map[string]any{}}}},
		MaxTokens: 100,
	}, nil)
	res := settings.AITest{OK: err == nil, Model: info.Model, LatencyMs: time.Since(start).Milliseconds(),
		Tools: slices.ContainsFunc(out.Calls, func(c ToolCall) bool { return c.Name == "ping_farranest" })}
	if err != nil {
		res.Error = err.Error()
	}
	return res
}
