package pilot

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// Action is one row of the pilot's journal, as the API shows it (PilotAction).
type Action struct {
	ID         int64           `json:"id"`
	Action     string          `json:"action"`
	Target     string          `json:"target"`
	Title      string          `json:"title"`
	Reason     string          `json:"reason"`
	Source     string          `json:"source"`
	Mode       string          `json:"mode"`
	State      string          `json:"state"`
	Note       *string         `json:"note"`
	Params     json.RawMessage `json:"-"`
	CreatedAt  time.Time       `json:"createdAt"`
	AppliedAt  *time.Time      `json:"appliedAt"`
	VerifiedAt *time.Time      `json:"verifiedAt"`
	Result     *string         `json:"result"`
	Undoable   bool            `json:"undoable"`
	ReviewID   *int64          `json:"reviewId"`
	Link       *string         `json:"link"`

	// undo is what the handler's Undo needs; handlers without Undo keep
	// their own bookkeeping there (the update run being verified).
	undo    []byte
	auditID int64
}

// param decodes the action's params into v.
func (a *Action) param(v any) error { return json.Unmarshal(a.Params, v) }

// memo decodes the stored undo data into v.
func (a *Action) memo(v any) bool { return len(a.undo) > 0 && json.Unmarshal(a.undo, v) == nil }

const actionCols = `id,action,target,title,reason,source,mode,state,note,params,undo,created_at,applied_at,verified_at,result,review_id,link,audit_id`

func (p *Pilot) scan(row interface{ Scan(...any) error }) (*Action, error) {
	var a Action
	var note, params, undo, result, link sql.NullString
	var created int64
	var applied, verified, review, auditID sql.NullInt64
	if err := row.Scan(&a.ID, &a.Action, &a.Target, &a.Title, &a.Reason, &a.Source, &a.Mode, &a.State, &note, &params, &undo,
		&created, &applied, &verified, &result, &review, &link, &auditID); err != nil {
		return nil, err
	}
	str := func(n sql.NullString) *string {
		if !n.Valid {
			return nil
		}
		s := n.String
		return &s
	}
	at := func(n sql.NullInt64) *time.Time {
		if !n.Valid {
			return nil
		}
		t := time.UnixMilli(n.Int64)
		return &t
	}
	a.Note, a.Result, a.Link = str(note), str(result), str(link)
	if params.Valid {
		a.Params = json.RawMessage(params.String)
	}
	if undo.Valid {
		a.undo = []byte(undo.String)
	}
	a.CreatedAt = time.UnixMilli(created)
	a.AppliedAt, a.VerifiedAt = at(applied), at(verified)
	if review.Valid {
		v := review.Int64
		a.ReviewID = &v
	}
	a.auditID = auditID.Int64
	h := p.handler(a.Action)
	a.Undoable = h != nil && h.Undo != nil && len(a.undo) > 0 && (a.State == "done" || a.State == "verifying" || a.State == "failed")
	return &a, nil
}

func (p *Pilot) get(ctx context.Context, id int64) (*Action, bool) {
	a, err := p.scan(p.DB.QueryRowContext(ctx, `SELECT `+actionCols+` FROM pilot_actions WHERE id=?`, id))
	if err != nil {
		return nil, false
	}
	return a, true
}

// List is the journal, newest first; state, action and origin filter when
// set. Origin "rules" is what a rule did alone; "agents", what an agent
// asked for or the AI shaped (source "ai" or "agent:<id>").
func (p *Pilot) List(ctx context.Context, state, action, origin string, limit int) ([]*Action, error) {
	return p.ListBefore(ctx, state, action, origin, limit, 0)
}

// actionTime is when an action last moved: verified, else applied, else created.
const actionTime = `coalesce(verified_at,applied_at,created_at)`

// ListBefore is List continuing after the action with id before (0: from the
// newest). Newest first by actionTime, the time Activity shows, then by id.
func (p *Pilot) ListBefore(ctx context.Context, state, action, origin string, limit int, before int64) ([]*Action, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	q := `SELECT ` + actionCols + ` FROM pilot_actions WHERE 1=1`
	var args []any
	if state != "" {
		q += ` AND state=?`
		args = append(args, state)
	}
	if action != "" {
		q += ` AND action=?`
		args = append(args, action)
	}
	switch origin {
	case "rules":
		q += ` AND source='rule'`
	case "agents":
		q += ` AND source<>'rule'`
	}
	if before > 0 {
		q += ` AND (` + actionTime + `,id) < (SELECT ` + actionTime + `,id FROM pilot_actions WHERE id=?)`
		args = append(args, before)
	}
	q += ` ORDER BY ` + actionTime + ` DESC, id DESC LIMIT ?`
	args = append(args, limit)
	return p.query(ctx, q, args...)
}

func (p *Pilot) query(ctx context.Context, q string, args ...any) ([]*Action, error) {
	rows, err := p.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Action{}
	for rows.Next() {
		a, err := p.scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
