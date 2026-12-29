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
	"unicode/utf8"

	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/search"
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
	now    map[string]func(context.Context, json.RawMessage) *Undo
	latest map[string]bool
}

func New(db *sql.DB, hub *events.Hub) *Log {
	return &Log{DB: db, Hub: hub, h: map[string]Handler{}, now: map[string]func(context.Context, json.RawMessage) *Undo{}, latest: map[string]bool{}}
}

// Handle registers how to undo one kind of change.
func (l *Log) Handle(kind string, fn Handler) { l.mu.Lock(); l.h[kind] = fn; l.mu.Unlock() }

// HandleBack is Handle for a kind whose undo can be undone: now is how things are
// before it runs, nil when there is nothing to put back.
func (l *Log) HandleBack(kind string, now func(ctx context.Context, data json.RawMessage) *Undo, fn Handler) {
	l.mu.Lock()
	l.h[kind], l.now[kind] = fn, now
	l.mu.Unlock()
}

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

// Filter picks entries of the log; its zero value takes them all.
type Filter struct {
	ID int64
	// Target and Action are whole ("monitor:12", "monitor.update") or only
	// their first part ("monitor").
	Target, Action string
	// Text is in the summary, where the names are (search.Matches).
	Text         string
	Since, Until time.Time // Until is left out
}

func (f Filter) where() (string, []any) {
	var conds []string
	var args []any
	add := func(cond string, v ...any) { conds, args = append(conds, cond), append(args, v...) }
	if f.ID != 0 {
		add(`id=?`, f.ID)
	}
	if f.Target != "" {
		add(`(target=? OR substr(target,1,?)=?)`, f.Target, utf8.RuneCountInString(f.Target)+1, f.Target+":")
	}
	if f.Action != "" {
		add(`(action=? OR substr(action,1,?)=?)`, f.Action, utf8.RuneCountInString(f.Action)+1, f.Action+".")
	}
	if !f.Since.IsZero() {
		add(`at>=?`, f.Since.UnixMilli())
	}
	if !f.Until.IsZero() {
		add(`at<?`, f.Until.UnixMilli())
	}
	return strings.Join(conds, ` AND `), args
}

func (l *Log) List(ctx context.Context, limit int, before int64) ([]Entry, error) {
	return l.Find(ctx, Filter{}, limit, before)
}

// Find lists the newest entries that pass the filter, from before one of them.
func (l *Log) Find(ctx context.Context, f Filter, limit int, before int64) ([]Entry, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `SELECT id,at,actor,actor_kind,action,target,summary,undo IS NOT NULL,undone_at,coalesce(undone_by,'') FROM audit`
	where, args := f.where()
	if before > 0 {
		if where != "" {
			where += ` AND `
		}
		where += `(at,id) < (SELECT at,id FROM audit WHERE id=?)`
		args = append(args, before)
	}
	if where != "" {
		q += ` WHERE ` + where
	}
	// By time, not id: the demo writes rows with past times, in any order.
	q += ` ORDER BY at DESC, id DESC`
	if f.Text == "" {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := l.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Entry{}
	for len(out) < limit && rows.Next() {
		var e Entry
		var at int64
		var undone sql.NullInt64
		if err := rows.Scan(&e.ID, &at, &e.Actor, &e.ActorKind, &e.Action, &e.Target, &e.Summary, &e.Undoable, &undone, &e.UndoneBy); err != nil {
			return nil, err
		}
		if !search.Matches(f.Text, e.Summary) {
			continue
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
	ErrNotFound    = errors.New("not_found")
	ErrNotUndoable = errors.New("not_undoable")
	// ErrSuperseded: a newer entry of the same snapshot kind is still in place.
	ErrSuperseded = errors.New("superseded")
)

// Undone is what an undo handler returns when the change is undone and something
// is still wrong: the entry stays undone, and whoever asked hears Err.
type Undone struct{ Err error }

func (u *Undone) Error() string { return u.Err.Error() }
func (u *Undone) Unwrap() error { return u.Err }

type undoerKey struct{}

type recordedKey struct{}

// UndoneBy is, inside an undo handler, who asked for the undo.
func UndoneBy(ctx context.Context) string {
	s, _ := ctx.Value(undoerKey{}).(string)
	return s
}

// RecordedAt is, inside an undo handler, when the entry being undone was recorded.
func RecordedAt(ctx context.Context) time.Time {
	t, _ := ctx.Value(recordedKey{}).(time.Time)
	return t
}

// Reverted marks an entry whose change was put back without anyone undoing it.
func (l *Log) Reverted(ctx context.Context, id int64, by string) {
	l.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE audit SET undone_at=?, undone_by=? WHERE id=? AND undone_at IS NULL`, time.Now().UnixMilli(), by, id)
	l.Hub.Publish("audit", map[string]any{"id": id})
}

// WhoUndid is who undid an entry, "" while nobody has.
func (l *Log) WhoUndid(ctx context.Context, id int64) string {
	var by string
	l.DB.QueryRowContext(ctx, `SELECT coalesce(undone_by,'') FROM audit WHERE id=? AND undone_at IS NOT NULL`, id).Scan(&by)
	return by
}

func (l *Log) Undo(ctx context.Context, id int64, actor string) error {
	var raw sql.NullString
	var undone sql.NullInt64
	var target, summary string
	var at int64
	err := l.DB.QueryRowContext(ctx, `SELECT undo, undone_at, target, summary, at FROM audit WHERE id=?`, id).Scan(&raw, &undone, &target, &summary, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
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
	fn, now, latest := l.h[u.Kind], l.now[u.Kind], l.latest[u.Kind]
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
	in := context.WithValue(context.WithValue(ctx, undoerKey{}, actor), recordedKey{}, time.UnixMilli(at))
	var back *Undo
	if now != nil {
		back = now(in, u.Data)
	}
	err = fn(in, u.Data)
	if err != nil && !errors.As(err, new(*Undone)) {
		l.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE audit SET undone_at=NULL, undone_by=NULL WHERE id=?`, id)
		return err
	}
	// On the same target: undoing is one more change of it.
	l.Record(ctx, actor, "audit.undo", target, "Undone: "+strings.TrimPrefix(summary, "Undone: "), back)
	return err
}
