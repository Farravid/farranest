// Package audit records every action with an effect and, where possible, the
// snapshot needed to undo it.
package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/events"
)

type Entry struct {
	ID    int64     `json:"id"`
	At    time.Time `json:"at"`
	Actor string    `json:"actor"`
	// ActorKind is user, apikey or system; API keys appear as actor "key:<name>".
	ActorKind string     `json:"actorKind"`
	Action    string     `json:"action"`
	Target    string     `json:"target"`
	Summary   string     `json:"summary"`
	Undoable  bool       `json:"undoable"`
	UndoneAt  *time.Time `json:"undoneAt"`
	UndoneBy  string     `json:"undoneBy,omitempty"`
}

type Undo struct {
	Kind string          `json:"kind"`
	Data json.RawMessage `json:"data"`
}

func NewUndo(kind string, v any) *Undo {
	b, _ := json.Marshal(v)
	return &Undo{Kind: kind, Data: b}
}

type Handler func(ctx context.Context, data json.RawMessage) error

type Log struct {
	DB     *sql.DB
	Hub    *events.Hub
	mu     sync.Mutex
	h      map[string]Handler
	latest map[string]bool
}

func New(db *sql.DB, hub *events.Hub) *Log {
	return &Log{DB: db, Hub: hub, h: map[string]Handler{}, latest: map[string]bool{}}
}

// Handle registers how to undo one kind of change.
func (l *Log) Handle(kind string, fn Handler) { l.mu.Lock(); l.h[kind] = fn; l.mu.Unlock() }

// HandleLatest registers a kind whose undo data is a snapshot of the whole
// state: only its newest entry can be undone, or restoring an older snapshot
// would also throw away every later change of that kind.
func (l *Log) HandleLatest(kind string, fn Handler) {
	l.mu.Lock()
	l.h[kind], l.latest[kind] = fn, true
	l.mu.Unlock()
}

// ActorKind classifies an actor string: "key:<name>" is an API key, "system" is Farranest itself.
func ActorKind(actor string) string {
	switch {
	case strings.HasPrefix(actor, "key:"):
		return "apikey"
	case actor == "system" || actor == "" || strings.HasPrefix(actor, "agent:"):
		return "system"
	}
	return "user"
}

type watchKey struct{}

// Watch gives a context in which fn learns the id of each entry recorded that
// can be undone.
func Watch(ctx context.Context, fn func(id int64)) context.Context {
	return context.WithValue(ctx, watchKey{}, fn)
}

func (l *Log) Record(ctx context.Context, actor, action, target, summary string, undo *Undo) int64 {
	var u any
	if undo != nil {
		b, _ := json.Marshal(undo)
		u = string(b)
	}
	// What is recorded has happened, even if whoever asked is no longer there.
	res, err := l.DB.ExecContext(context.WithoutCancel(ctx), `INSERT INTO audit(at,actor,actor_kind,action,target,summary,undo) VALUES(?,?,?,?,?,?,?)`, time.Now().UnixMilli(), actor, ActorKind(actor), action, target, summary, u)
	if err != nil {
		return 0
	}
	id, _ := res.LastInsertId()
	if fn, _ := ctx.Value(watchKey{}).(func(int64)); fn != nil && undo != nil {
		fn(id)
	}
	l.Hub.Publish("audit", map[string]any{"id": id})
	return id
}

func (l *Log) List(ctx context.Context, limit int, before int64) ([]Entry, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `SELECT id,at,actor,actor_kind,action,target,summary,undo IS NOT NULL,undone_at,coalesce(undone_by,'') FROM audit`
	args := []any{}
	if before > 0 {
		q += ` WHERE (at,id) < (SELECT at,id FROM audit WHERE id=?)`
		args = append(args, before)
	}
	// By time, not id: the demo writes rows with past times, in any order.
	q += ` ORDER BY at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := l.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		var at int64
		var undone sql.NullInt64
		if err := rows.Scan(&e.ID, &at, &e.Actor, &e.ActorKind, &e.Action, &e.Target, &e.Summary, &e.Undoable, &undone, &e.UndoneBy); err != nil {
			return nil, err
		}
		e.At = time.UnixMilli(at)
		if undone.Valid {
			t := time.UnixMilli(undone.Int64)
			e.UndoneAt = &t
			e.Undoable = false
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

var (
	ErrNotUndoable = errors.New("not_undoable")
	// ErrSuperseded: a newer entry of the same snapshot kind is still in place.
	ErrSuperseded = errors.New("superseded")
)

type undoerKey struct{}

// UndoneBy is, inside an undo handler, who asked for the undo.
func UndoneBy(ctx context.Context) string {
	s, _ := ctx.Value(undoerKey{}).(string)
	return s
}

func (l *Log) Undo(ctx context.Context, id int64, actor string) error {
	var raw sql.NullString
	var undone sql.NullInt64
	var summary string
	err := l.DB.QueryRowContext(ctx, `SELECT undo, undone_at, summary FROM audit WHERE id=?`, id).Scan(&raw, &undone, &summary)
	if errors.Is(err, sql.ErrNoRows) {
		return sql.ErrNoRows
	}
	if err != nil {
		return err
	}
	if !raw.Valid || undone.Valid {
		return ErrNotUndoable
	}
	var u Undo
	if err := json.Unmarshal([]byte(raw.String), &u); err != nil {
		return err
	}
	l.mu.Lock()
	fn, latest := l.h[u.Kind], l.latest[u.Kind]
	l.mu.Unlock()
	if fn == nil {
		return fmt.Errorf("no undo handler for %s", u.Kind)
	}
	if latest {
		// NewUndo marshals Kind first, so the stored JSON starts with this.
		k, _ := json.Marshal(u.Kind)
		prefix := `{"kind":` + string(k) + `,`
		var newer int
		if err := l.DB.QueryRowContext(ctx, `SELECT count(*) FROM audit WHERE id>? AND undone_at IS NULL AND substr(undo,1,?)=?`,
			id, len(prefix), prefix).Scan(&newer); err != nil {
			return err
		}
		if newer > 0 {
			return ErrSuperseded
		}
	}
	// Claim the entry first: two clicks on «Undo» must not run it twice.
	res, err := l.DB.ExecContext(ctx, `UPDATE audit SET undone_at=?, undone_by=? WHERE id=? AND undone_at IS NULL`, time.Now().UnixMilli(), actor, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrNotUndoable
	}
	if err := fn(context.WithValue(ctx, undoerKey{}, actor), u.Data); err != nil {
		l.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE audit SET undone_at=NULL, undone_by=NULL WHERE id=?`, id)
		return err
	}
	l.Record(ctx, actor, "audit.undo", fmt.Sprintf("audit:%d", id), "Undone: "+summary, nil)
	return nil
}
