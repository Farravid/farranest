// Package review is the summary of what Farranest did on its own and the short
// list of things it needs approved (ARCHITECTURE.md, «Principio: Farranest se
// configura solo»). People and agents read and resolve it the same way.
package review

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/events"
)

type Item struct {
	ID         int64      `json:"id"`
	Kind       string     `json:"kind"`     // added | approval
	Resource   string     `json:"resource"` // service, monitor, machine, container, unit, route
	ResourceID any        `json:"resourceId"`
	Title      string     `json:"title"`
	Summary    string     `json:"summary"`
	CreatedAt  time.Time  `json:"createdAt"`
	ActorKind  string     `json:"actorKind"` // always "system": Farranest did it
	Undoable   bool       `json:"undoable"`
	State      string     `json:"state"` // open | acked | undone | approved | rejected
	DecidedAt  *time.Time `json:"decidedAt,omitempty"`
	DecidedBy  string     `json:"decidedBy,omitempty"`
	// Deciding: open, but a decision's handler is running (approving an
	// update, a machine): no buttons, not counted as waiting.
	Deciding bool `json:"deciding,omitempty"`
	// Command: approving it runs a command, which is only done from its card.
	Command bool `json:"command,omitempty"`
}

// Action is how to undo an addition, or what approving / rejecting does.
type Action struct {
	Kind string          `json:"kind"`
	Data json.RawMessage `json:"data"`
}

func NewAction(kind string, v any) *Action {
	b, _ := json.Marshal(v)
	return &Action{Kind: kind, Data: b}
}

type Handler func(ctx context.Context, data json.RawMessage) error

type Store struct {
	DB  *sql.DB
	Hub *events.Hub

	mu      sync.Mutex
	undo    map[string]Handler
	approve map[string]Handler
	reject  map[string]Handler
}

func New(db *sql.DB, hub *events.Hub) *Store {
	return &Store{DB: db, Hub: hub, undo: map[string]Handler{}, approve: map[string]Handler{}, reject: map[string]Handler{}}
}

// HandleUndo registers how to reverse one kind of automatic addition. The
// handler must also remember the decision (so the thing is not added again).
func (s *Store) HandleUndo(kind string, fn Handler) { s.mu.Lock(); s.undo[kind] = fn; s.mu.Unlock() }
func (s *Store) HandleApprove(kind string, fn Handler) {
	s.mu.Lock()
	s.approve[kind] = fn
	s.mu.Unlock()
}
func (s *Store) HandleReject(kind string, fn Handler) {
	s.mu.Lock()
	s.reject[kind] = fn
	s.mu.Unlock()
}

// Added records something Farranest incorporated on its own.
func (s *Store) Added(ctx context.Context, resource string, resourceID any, title, summary string, undo *Action) int64 {
	return s.insert(ctx, "added", resource, resourceID, title, summary, undo)
}

// NeedsApproval records an irreversible or trust-changing step waiting for a
// decision; act names the handlers registered with HandleApprove/HandleReject.
func (s *Store) NeedsApproval(ctx context.Context, resource string, resourceID any, title, summary string, act *Action) int64 {
	// One open approval per resource.
	var id int64
	s.DB.QueryRowContext(ctx, `SELECT id FROM review_items WHERE kind='approval' AND resource=? AND resource_id=? AND state='open' AND NOT `+Claimed, resource, fmt.Sprint(resourceID)).Scan(&id)
	if id != 0 {
		return id
	}
	return s.insert(ctx, "approval", resource, resourceID, title, summary, act)
}

func (s *Store) insert(ctx context.Context, kind, resource string, resourceID any, title, summary string, act *Action) int64 {
	var a any
	if act != nil {
		b, _ := json.Marshal(act)
		a = string(b)
	}
	res, err := s.DB.ExecContext(ctx, `INSERT INTO review_items(kind,resource,resource_id,title,summary,created_at,undo) VALUES(?,?,?,?,?,?,?)`,
		kind, resource, fmt.Sprint(resourceID), title, summary, time.Now().UnixMilli(), a)
	if err != nil {
		return 0
	}
	id, _ := res.LastInsertId()
	s.Hub.Publish("review", map[string]any{"id": id, "kind": kind})
	return id
}

func scan(row interface{ Scan(...any) error }) (Item, error) {
	var it Item
	var rid string
	var created int64
	var undo sql.NullString
	var decided sql.NullInt64
	var by sql.NullString
	if err := row.Scan(&it.ID, &it.Kind, &it.Resource, &rid, &it.Title, &it.Summary, &created, &it.State, &undo, &decided, &by, &it.Command); err != nil {
		return it, err
	}
	it.CreatedAt = time.UnixMilli(created)
	it.ActorKind = "system"
	if n, err := strconv.ParseInt(rid, 10, 64); err == nil {
		it.ResourceID = n
	} else {
		it.ResourceID = rid
	}
	it.Undoable = it.Kind == "added" && undo.Valid && it.State == "open" && !decided.Valid
	if decided.Valid {
		t := time.UnixMilli(decided.Int64)
		it.DecidedAt = &t
	}
	it.DecidedBy = by.String
	it.Deciding = it.State == "open" && decided.Valid
	return it, nil
}

const cols = `id,kind,resource,resource_id,title,summary,created_at,state,undo,decided_at,decided_by,
	resource='pilot' AND EXISTS(SELECT 1 FROM pilot_actions a WHERE a.id=CAST(resource_id AS INTEGER) AND a.action='command.run')`

// List returns open items (approvals first, then newest), or every item of
// the last 30 days with all.
func (s *Store) List(ctx context.Context, all bool) ([]Item, error) {
	q := `SELECT ` + cols + ` FROM review_items WHERE state='open' ORDER BY kind='approval' DESC, id DESC LIMIT 500`
	var args []any
	if all {
		q = `SELECT ` + cols + ` FROM review_items WHERE created_at>=? ORDER BY id DESC LIMIT 500`
		args = append(args, time.Now().Add(-30*24*time.Hour).UnixMilli())
	}
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Item{}
	for rows.Next() {
		it, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *Store) Get(ctx context.Context, id int64) (Item, *Action, error) {
	var raw sql.NullString
	it, err := scan(s.DB.QueryRowContext(ctx, `SELECT `+cols+` FROM review_items WHERE id=?`, id))
	if err != nil {
		return it, nil, err
	}
	s.DB.QueryRowContext(ctx, `SELECT undo FROM review_items WHERE id=?`, id).Scan(&raw)
	var a *Action
	if raw.Valid {
		a = &Action{}
		json.Unmarshal([]byte(raw.String), a)
	}
	return it, a, nil
}

// Last is the newest item about a resource, open or closed; sql.ErrNoRows if
// there was none.
func (s *Store) Last(ctx context.Context, resource, resourceID string) (Item, *Action, error) {
	var id int64
	if err := s.DB.QueryRowContext(ctx, `SELECT id FROM review_items WHERE resource=? AND resource_id=? ORDER BY id DESC LIMIT 1`, resource, resourceID).Scan(&id); err != nil {
		return Item{}, nil, err
	}
	return s.Get(ctx, id)
}

// AlreadyDecided is what a handler returns when the thing was decided
// elsewhere meanwhile (By, as State): the item closes with that decision, not
// this one, and Decide answers ErrDecided.
type AlreadyDecided struct{ State, By string }

func (e AlreadyDecided) Error() string { return "already decided: " + e.State }

var (
	ErrDecided   = errors.New("already resolved")
	ErrWrongKind = errors.New("this action does not apply to this item")
)

// Decide runs ack, undo, approve or reject on an open item.
func (s *Store) Decide(ctx context.Context, id int64, verb, actor string) (Item, error) {
	it, act, err := s.Get(ctx, id)
	if err != nil {
		return it, err
	}
	if it.State != "open" {
		return it, ErrDecided
	}
	state := ""
	var h Handler
	s.mu.Lock()
	switch verb {
	case "ack":
		if it.Kind != "added" {
			s.mu.Unlock()
			return it, ErrWrongKind
		}
		state = "acked"
	case "undo":
		if it.Kind != "added" || act == nil {
			s.mu.Unlock()
			return it, ErrWrongKind
		}
		state, h = "undone", s.undo[act.Kind]
	case "approve", "reject":
		if it.Kind != "approval" || act == nil {
			s.mu.Unlock()
			return it, ErrWrongKind
		}
		if verb == "approve" {
			state, h = "approved", s.approve[act.Kind]
		} else {
			state, h = "rejected", s.reject[act.Kind]
		}
	default:
		s.mu.Unlock()
		return it, ErrWrongKind
	}
	s.mu.Unlock()
	if state != "acked" && h == nil {
		return it, fmt.Errorf("no handler for %s", act.Kind)
	}
	// Claim the item first: a double click, or the web and ntfy at once,
	// must not run its handler twice. While the handler runs the item stays
	// open with decided_at set, so a hub that stops halfway reopens it (Reopen).
	claim := state
	if h != nil {
		claim = "open"
	}
	now := time.Now()
	res, err := s.DB.ExecContext(ctx, `UPDATE review_items SET state=?, decided_at=?, decided_by=? WHERE id=? AND state='open' AND decided_at IS NULL`, claim, now.UnixMilli(), actor, id)
	if err != nil {
		return it, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return it, ErrDecided
	}
	if h != nil {
		// Both writes only touch the item while it is still this claim.
		const ours = `WHERE id=? AND state='open' AND decided_at=? AND decided_by=?`
		bg := context.WithoutCancel(ctx)
		if err := h(context.WithValue(ctx, decidedByKey{}, actor), act.Data); err != nil {
			var other AlreadyDecided
			if !errors.As(err, &other) {
				s.DB.ExecContext(bg, `UPDATE review_items SET decided_at=NULL, decided_by=NULL `+ours, id, now.UnixMilli(), actor)
				return it, err
			}
			res, err := s.DB.ExecContext(bg, `UPDATE review_items SET state=?, decided_by=? `+ours, other.State, other.By, id, now.UnixMilli(), actor)
			if err != nil {
				return it, err
			}
			if n, _ := res.RowsAffected(); n == 1 {
				s.Hub.Publish("review", map[string]any{"id": id, "state": other.State})
			}
			cur, _, _ := s.Get(bg, id)
			return cur, ErrDecided
		}
		res, err := s.DB.ExecContext(bg, `UPDATE review_items SET state=? `+ours, state, id, now.UnixMilli(), actor)
		if err != nil {
			return it, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			// Someone else closed it while the handler ran: theirs stays.
			cur, _, err := s.Get(bg, id)
			return cur, err
		}
	}
	it.State, it.DecidedAt, it.DecidedBy, it.Undoable = state, &now, actor, false
	s.Hub.Publish("review", map[string]any{"id": id, "state": state})
	return it, nil
}

// Withdraw closes an open item nobody has to decide any more. One a Decide is
// working on is left to it.
func (s *Store) Withdraw(ctx context.Context, id int64) {
	res, err := s.DB.ExecContext(ctx, `UPDATE review_items SET state='acked', decided_at=?, decided_by='system' WHERE id=? AND state='open' AND NOT `+Claimed, time.Now().UnixMilli(), id)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		s.Hub.Publish("review", map[string]any{"id": id, "state": "acked"})
	}
}

// Claimed is the SQL condition for an open item a Decide is working on:
// other code that closes open items must skip it (AND NOT …).
const Claimed = `decided_at IS NOT NULL`

// Reopen runs at start: an open item with decided_at set is one whose handler
// the hub never saw finish, so its effect may not exist. It goes back to open
// for a person to decide again. Deciding again doesn't repeat what was done:
// Updates.Apply returns the run already going for that container, and
// Fleet.Approve on an approved machine only approves it again, with no
// effect. The pilot closes, before this runs, its own items whose action no
// longer waits (Pilot.recoverInterrupted).
func (s *Store) Reopen(ctx context.Context) {
	res, err := s.DB.ExecContext(ctx, `UPDATE review_items SET decided_at=NULL, decided_by=NULL WHERE state='open' AND decided_at IS NOT NULL`)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		s.Hub.Publish("review", map[string]any{"reopened": n})
	}
}

// AckAll acknowledges every open addition (approvals stay open).
func (s *Store) AckAll(ctx context.Context, actor string) int64 {
	res, err := s.DB.ExecContext(ctx, `UPDATE review_items SET state='acked', decided_at=?, decided_by=? WHERE state='open' AND kind='added' AND NOT `+Claimed, time.Now().UnixMilli(), actor)
	if err != nil {
		return 0
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		s.Hub.Publish("review", map[string]any{"acked": n})
	}
	return n
}

// Ignore remembers that a person removed something so Farranest won't re-add it.
func Ignore(ctx context.Context, db *sql.DB, resource, ref string) {
	db.ExecContext(ctx, `INSERT OR IGNORE INTO ignored(resource,ref,at) VALUES(?,?,?)`, resource, ref, time.Now().UnixMilli())
}

func Ignored(ctx context.Context, db *sql.DB, resource, ref string) bool {
	var n int
	db.QueryRowContext(ctx, `SELECT count(*) FROM ignored WHERE resource=? AND ref=?`, resource, ref).Scan(&n)
	return n > 0
}

type decidedByKey struct{}

// DecidedBy is who approved or rejected, inside a review handler.
func DecidedBy(ctx context.Context) string {
	if v, ok := ctx.Value(decidedByKey{}).(string); ok && v != "" {
		return v
	}
	return "system"
}
