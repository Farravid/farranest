package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/notify"
)

const (
	// longTurn is how long a turn takes before its end is worth a notice.
	longTurn = time.Minute
	// seenTime is how long an open page has to say that the person saw the end.
	seenTime = 10 * time.Second

	errStopped = "You stopped it"
	errRestart = "Farranest restarted before finishing"
	errBroken  = "Answer interrupted"

	// What is kept of a change whose end nobody saw.
	cutSummary = "Cut while under way: check whether it was done"
	cutText    = "This was cut while under way, so it is not known whether it was done. It has not been done again. Check how things are now before you propose it again."
)

// live is the turn under way of a conversation. The hub owns it: pages come and
// go, and each one asks for the state and then follows the events.
type live struct {
	s      *Service
	conv   int64
	user   int64
	began  time.Time
	ctx    context.Context
	cancel context.CancelFunc

	// Guarded by Service.mu, which nobody holds while the database works: with a
	// few connections for everybody, that stops the whole hub.
	stopped bool       // the person pressed stop
	opening bool       // it has not begun; a message waits to know if it will
	closed  bool       // it takes no more messages
	saying  int        // messages being written down
	queued  int        // messages written down and not taken yet
	moved   *sync.Cond // opening or saying has changed

	mu    sync.Mutex // one event at a time, in the order of seq
	seq   int
	msgID int64 // the answer being written, and its text so far
	text  strings.Builder
	ended bool
}

// TurnState is the turn under way as a page needs it: later events of the same
// turn have a higher seq, and a jump means that one was lost.
type TurnState struct {
	ID        int64 `json:"id"`
	Seq       int   `json:"seq"`
	ElapsedMs int64 `json:"elapsedMs"`
	Stopping  bool  `json:"stopping"`
}

// hold takes the conversation for a turn; ErrBusy when one is running.
func (s *Service) hold(ctx context.Context, conv, user int64) (*live, error) {
	base := s.Ctx
	if base == nil {
		base = context.Background()
	}
	l := &live{s: s, conv: conv, user: user, began: s.now(), opening: true, moved: sync.NewCond(&s.mu)}
	s.mu.Lock()
	if s.live == nil {
		s.live, s.turns = map[int64]*live{}, map[int64]turnSoFar{}
	}
	if s.live[conv] != nil {
		s.mu.Unlock()
		return nil, ErrBusy
	}
	l.ctx, l.cancel = context.WithCancel(base)
	s.live[conv] = l
	s.mu.Unlock()
	// Without the mark a restart would not know of this turn.
	if _, err := s.DB.ExecContext(ctx, `UPDATE chat_conversations SET turn_at=? WHERE id=?`, l.began.UnixMilli(), conv); err != nil {
		l.free()
		return nil, err
	}
	// Those the database could not place when their turn ended.
	s.unqueue(ctx, conv)
	return l, nil
}

// free lets another turn begin.
func (l *live) free() {
	l.cancel()
	l.s.mu.Lock()
	defer l.s.mu.Unlock()
	l.opening, l.closed = false, true
	l.moved.Broadcast()
	delete(l.s.live, l.conv)
}

// Release ends the turn and frees the conversation.
func (t *Turn) Release() {
	t.s.DB.Exec(`UPDATE chat_conversations SET turn_at=0 WHERE id=?`, t.conv)
	t.l.free()
}

// Go runs the turn apart from the request that asked for it.
func (t *Turn) Go(run func(ctx context.Context, emit Emit)) {
	t.s.mu.Lock()
	t.l.opening = false
	t.l.moved.Broadcast()
	t.s.mu.Unlock()
	go func() {
		defer t.Release()
		defer func() {
			if p := recover(); p != nil {
				if t.s.Log != nil {
					t.s.Log.Error("chat turn", "panic", p, "stack", string(debug.Stack()))
				}
				keep := context.WithoutCancel(t.l.ctx)
				t.s.cutShort(keep, t.conv, errBroken, t.l.emit)
				t.s.mu.Lock()
				delete(t.s.turns, t.conv) // not known any more: Continue asks before every change
				t.s.mu.Unlock()
				t.l.emit("error", map[string]any{"message": errBroken})
				t.done(keep, t.s.cards(keep, t.conv) > 0, t.l.emit)
			}
		}()
		run(t.l.ctx, t.l.emit)
	}()
}

// emit sends one event of the turn to the pages of its person.
func (l *live) emit(event string, data any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	m, _ := data.(map[string]any)
	switch event {
	case "message":
		if v, ok := m["message"].(Message); ok && v.Role == "assistant" {
			l.msgID = v.ID
			l.text.Reset()
			l.text.WriteString(v.Text)
		}
	case "delta":
		d, _ := m["text"].(string)
		l.text.WriteString(d)
	case "done":
		l.ended = true
	}
	if l.s.PublishTo != nil {
		l.s.PublishTo(l.user, "chat-turn", map[string]any{"conversationId": l.conv, "turn": l.began.UnixMilli(), "seq": l.seq, "event": event, "data": data})
	}
}

// running gives the turn under way, nil when there is none. Not to be called with
// live.mu held.
func (s *Service) running(conv int64) *live {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.live[conv]
}

// Say hands a message to the turn under way, which reads it before its next
// step. ErrBusy: it is ending, or being stopped, and takes no more.
func (s *Service) Say(ctx context.Context, conv int64, text, page string) error {
	s.mu.Lock()
	l := s.live[conv]
	for l != nil && l.opening {
		l.moved.Wait()
	}
	if l == nil || l.closed || l.ctx.Err() != nil {
		s.mu.Unlock()
		return ErrBusy
	}
	l.saying++ // the turn waits for it before it takes the messages or ends
	s.mu.Unlock()
	kept := 0
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		l.saying--
		l.queued += kept
		l.moved.Broadcast()
	}()
	id, err := s.insert(ctx, conv, "queued", text, cleanPage(page))
	if err != nil {
		return err
	}
	kept = 1
	if m, err := s.message(ctx, id); err == nil {
		l.emit("message", map[string]any{"message": m})
	}
	return nil
}

// waiting: the person has written something that the model has not read.
func (l *live) waiting() bool {
	l.s.mu.Lock()
	defer l.s.mu.Unlock()
	for l.saying > 0 {
		l.moved.Wait()
	}
	return l.queued > 0
}

func (l *live) wasStopped() bool {
	l.s.mu.Lock()
	defer l.s.mu.Unlock()
	return l.stopped
}

// take gives the model what the person wrote meanwhile. With nothing, or when the
// turn is over, it takes no more.
func (t *Turn) take(ctx context.Context, over bool, emit Emit) (some bool) {
	s := t.s
	s.mu.Lock()
	for t.l.saying > 0 {
		t.l.moved.Wait()
	}
	some = t.l.queued > 0
	t.l.queued = 0
	t.l.closed = over || !some
	s.mu.Unlock()
	if !some {
		return false
	}
	for _, ids := range s.unqueue(ctx, t.conv) {
		if m, err := s.message(ctx, ids[1]); err == nil {
			emit("message", map[string]any{"message": m, "replaces": ids[0]})
		}
	}
	return true
}

// unqueue gives the queued messages of a conversation a new id, after all that is
// in it, and returns the old and the new one of each.
func (s *Service) unqueue(ctx context.Context, conv int64) (out [][2]int64) {
	for {
		var old int64
		if s.DB.QueryRowContext(ctx, `SELECT id FROM chat_messages WHERE conversation_id=? AND role='queued' ORDER BY id LIMIT 1`, conv).Scan(&old) != nil {
			return out
		}
		tx, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			return out
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO chat_messages(conversation_id,role,text,page,during,created_at)
			SELECT conversation_id,'user',text,page,1,created_at FROM chat_messages WHERE id=?`, old)
		if err == nil {
			_, err = tx.ExecContext(ctx, `DELETE FROM chat_messages WHERE id=?`, old)
		}
		if err != nil || tx.Commit() != nil {
			tx.Rollback()
			return out
		}
		id, _ := res.LastInsertId()
		out = append(out, [2]int64{old, id})
	}
}

// Stop cuts the turn under way, the request to the model included. A change
// already begun finishes and is kept; for a command, see stopAll.
func (s *Service) Stop(ctx context.Context, userID, conv int64) error {
	if _, err := s.conv(ctx, userID, conv); err != nil {
		return err
	}
	s.mu.Lock()
	l := s.live[conv]
	if l != nil {
		l.stopped = true
		l.cancel()
	}
	s.mu.Unlock()
	if l != nil {
		l.emit("stopping", map[string]any{})
	}
	return nil
}

// stopAll is the person's Stop: the answer and the command that it waits for.
func (s *Service) stopAll(ctx context.Context, c caller.Caller, conv int64) error {
	if err := s.Stop(ctx, c.UserID, conv); err != nil || s.StopCommand == nil {
		return err
	}
	for range stopTries {
		var action int64
		err := s.DB.QueryRowContext(ctx, `SELECT id FROM chat_actions WHERE conversation_id=? AND tool='run_command' AND state='running' ORDER BY id LIMIT 1`, conv).Scan(&action)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if stopped, err := s.StopCommand(ctx, c.Actor, action); stopped || err != nil {
			return err
		}
		// Pressed between the yes and the start: it is about to run.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(stopWait):
		}
	}
	return nil
}

const (
	stopTries = 20
	stopWait  = 100 * time.Millisecond
)

// Wait gives the turns that end with Farranest a moment to keep what they did.
func (s *Service) Wait(ctx context.Context) {
	for {
		s.mu.Lock()
		n := len(s.live)
		s.mu.Unlock()
		if n == 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// BeginContinue takes up a turn that was cut: stopped, failed or caught by a
// restart. Only a person asks for it.
func (s *Service) BeginContinue(ctx context.Context, c caller.Caller, conv int64) (*Turn, error) {
	t, err := s.Begin(ctx, c, conv)
	if err != nil {
		return nil, err
	}
	var role string
	var failed sql.NullString
	s.DB.QueryRowContext(ctx, `SELECT role,error FROM chat_messages WHERE conversation_id=? AND role IN ('user','assistant') ORDER BY id DESC LIMIT 1`, conv).Scan(&role, &failed)
	if s.expire(ctx, conv); role != "user" && !failed.Valid || s.cards(ctx, conv) > 0 {
		t.Release()
		return nil, ErrNothing
	}
	return t, nil
}

// Continue lets the model carry on with what it had.
func (t *Turn) Continue(ctx context.Context, emit Emit) { t.loop(ctx, emit) }

func (s *Service) cards(ctx context.Context, conv int64) (n int) {
	s.DB.QueryRowContext(ctx, `SELECT count(*) FROM chat_actions WHERE conversation_id=? AND state='pending'`, conv).Scan(&n)
	return n
}

// Recover closes the turns a restart cut. Nothing runs again: a change that had
// begun is left as not known, and the person decides whether to continue.
func (s *Service) Recover(ctx context.Context) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM chat_conversations WHERE turn_at>0`)
	if err != nil {
		return
	}
	var convs []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		convs = append(convs, id)
	}
	rows.Close()
	for _, conv := range convs {
		if !s.cutShort(ctx, conv, errRestart, func(string, any) {}) {
			continue // the next start tries again; until then its card can't be used
		}
		s.unqueue(ctx, conv)
		s.DB.ExecContext(ctx, `UPDATE chat_conversations SET turn_at=0 WHERE id=?`, conv)
	}
}

// cutShort leaves a turn that will not go on as the person has to find it: every
// call with an outcome, and why it ended unless a card still waits for them.
func (s *Service) cutShort(ctx context.Context, conv int64, why string, emit Emit) bool {
	var id int64
	var role string
	s.DB.QueryRowContext(ctx, `SELECT id,role FROM chat_messages WHERE conversation_id=? AND role IN ('user','assistant') ORDER BY id DESC LIMIT 1`, conv).Scan(&id, &role)
	if role != "assistant" {
		id = 0
	} else if !s.closeCalls(ctx, conv, id) {
		return false
	}
	// A card taken whose change was never written down as begun waits again, unless
	// they wrote after it.
	s.DB.ExecContext(ctx, `UPDATE chat_actions SET state='pending' WHERE conversation_id=? AND state='running'`, conv)
	var queued int
	s.DB.QueryRowContext(ctx, `SELECT count(*) FROM chat_messages WHERE conversation_id=? AND role='queued'`, conv).Scan(&queued)
	if queued > 0 {
		s.rejectPending(ctx, conv, emit)
	}
	if s.cards(ctx, conv) == 0 {
		id = s.fail(ctx, conv, id, why)
	}
	if m, err := s.message(ctx, id); err == nil {
		emit("message", map[string]any{"message": m})
	}
	return true
}

// closeCalls gives an outcome to the calls of an answer that was cut.
func (s *Service) closeCalls(ctx context.Context, conv, msgID int64) bool {
	m, err := s.message(ctx, msgID)
	if err != nil {
		return false
	}
	for i := range m.Tools {
		v := &m.Tools[i]
		if v.State != "running" {
			continue
		}
		text := "Error: this was cut before it finished."
		v.State, v.Summary = "failed", "Not finished: the answer was cut"
		if v.Action != nil { // set before a change begins, never after
			text = cutText
			v.State, v.Summary = "interrupted", cutSummary
			now, result := s.now(), v.Summary
			v.Action.DecidedAt, v.Action.Result = &now, &result
			if _, err := s.DB.ExecContext(ctx, `UPDATE chat_actions SET state='interrupted', decided_at=? WHERE id=? AND state='running'`, now.UnixMilli(), v.Action.ID); err != nil {
				return false
			}
		}
		s.saveResult(ctx, conv, msgID, m.Tools, v, text)
	}
	return true
}

// fail writes why a turn ended on its last answer, or on a new one if it had none.
func (s *Service) fail(ctx context.Context, conv, msgID int64, why string) int64 {
	if msgID == 0 {
		msgID, _ = s.insert(ctx, conv, "assistant", "", "")
	}
	s.DB.ExecContext(ctx, `UPDATE chat_messages SET error=? WHERE id=?`, why, msgID)
	return msgID
}

// notice tells the person that the turn ended or needs them, unless a page
// says in time that they saw it (Seen).
func (t *Turn) notice(awaiting bool) {
	s := t.s
	if s.Notify == nil || t.l.ctx.Err() != nil || !awaiting && s.now().Sub(t.l.began) < longTurn {
		return
	}
	n := notify.Notification{Kind: "chat.done", Title: "The AI has finished", Severity: notify.SeverityInfo, Tags: []string{"speech_balloon"},
		Message: fmt.Sprintf("What %s asked for in the chat has ended.", t.c.Name), Click: fmt.Sprintf("/chat/%d", t.conv)}
	if awaiting {
		n.Kind, n.Title, n.Message = "chat.confirm", "The AI is waiting for a confirmation", fmt.Sprintf("%s has to confirm or cancel a change in the chat.", t.c.Name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.notices == nil {
		s.notices = map[int64]*time.Timer{}
	}
	if old := s.notices[t.conv]; old != nil {
		old.Stop()
	}
	wait := s.SeenTime
	if wait == 0 {
		wait = seenTime
	}
	s.notices[t.conv] = time.AfterFunc(wait, func() {
		n.At = s.now()
		s.Notify(n)
	})
}

// Seen: the person was looking when the turn ended.
func (s *Service) Seen(ctx context.Context, userID, conv int64) error {
	if _, err := s.conv(ctx, userID, conv); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := s.notices[conv]; n != nil {
		n.Stop()
		delete(s.notices, conv)
	}
	return nil
}

// Wrote goes between what Farranest knows and what the person wrote.
const Wrote = "[Farranest] What the person wrote:\n"

// withHouse puts what Farranest knows at this moment before the message the turn
// starts with. It is not kept, nor counted as said by the person.
func withHouse(msgs []llm.Msg, start int, house string) []llm.Msg {
	if house != "" && start < len(msgs) {
		msgs[start].Text = house + "\n\n" + Wrote + msgs[start].Text
	}
	return msgs
}

// cleanPage drops the query, which may hold what they searched for.
func cleanPage(page string) string {
	page, _, _ = strings.Cut(page, "?")
	if len(page) > 500 {
		return ""
	}
	return page
}
