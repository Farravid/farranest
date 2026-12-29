package perfiles

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// Keep is how long the activity and the corrections last.
const Keep = 90 * 24 * time.Hour

// KeepCalls is how long the text of each call lasts.
const KeepCalls = 30 * 24 * time.Hour

// ByRules is the model of a decision Farranest's rules took without the AI.
const ByRules = "rules"

// Reused is the model of a call that gave back an earlier answer.
const Reused = "reused"

// Activity is one call of an agent (agent_activity).
type Activity struct {
	Agent, Mode   string
	At            time.Time
	Subject, Link string
	Ref           string
	Model         string // ByRules: no AI
	Duration      time.Duration
	Verdict       string
	Error         string
	// Tools the call used, in order, and the action it asked the pilot for.
	Tools    []ToolUse
	Action   string // Farranest's words: "restart gluetun: waits for a person"
	ActionID int64  // pilot_actions.id (0: none or refused)
	// Tokens the server reported, and whether the model is paid (they count
	// towards the agent's budget).
	Tokens int
	Paid   bool
	// Input (without the system prompt), the tool calls with their results
	// and the final answer, for agent_calls. Empty Input: not kept.
	Input  string
	Steps  []Step
	Output string
}

// Step is one tool call of a call: what the model asked and what it read.
type Step struct {
	Tool   string `json:"tool"`
	Args   string `json:"args"`
	Result string `json:"result"`
}

// CallLog is a call as it was said (GET /agent-calls/{id}).
type CallLog struct {
	ID      int64     `json:"id"` // agent_activity.id
	Agent   string    `json:"agent"`
	Mode    string    `json:"mode"`
	At      time.Time `json:"at"`
	Model   string    `json:"model"`
	Verdict string    `json:"verdict"`
	Error   string    `json:"error"`
	Input   string    `json:"input"`
	Steps   []Step    `json:"steps"`
	Output  string    `json:"output"`
}

// ToolUse is one tool a call used. Note is empty when it went well; else
// what went wrong ("error: ...", "rejected: not what failed").
type ToolUse struct {
	Tool string `json:"tool"`
	Note string `json:"note,omitempty"`
}

// Correction: a person overrode an agent's decision (agent_corrections).
// Ref finds the call it corrects, the newest of that agent and mode.
type Correction struct {
	Agent, Mode, Ref string
	By               string
	Kind             string // aplicada_en_espera | arreglo_descartado | accion_rechazada | accion_deshecha
	Summary          string // what the person did, in a line
	Link             string
}

// Entry is one line of an agent's activity for the API: a call or a
// correction, newest first.
type Entry struct {
	Type       string    `json:"type"` // call | correction
	ID         int64     `json:"id"`
	At         time.Time `json:"at"`
	Mode       string    `json:"mode"`
	Subject    string    `json:"subject"`
	Link       string    `json:"link"`
	Model      string    `json:"model"`
	DurationMs int64     `json:"durationMs"`
	Verdict    string    `json:"verdict"`
	Error      string    `json:"error"`
	Tools      []ToolUse `json:"tools"`
	Action     string    `json:"action"`
	// ActionID is the pilot's action, with its journal entry and approval.
	ActionID *int64 `json:"actionId"`
	// Tokens the call spent, as the API counted them (0: not told); Paid:
	// they count towards the agent's budget.
	Tokens int  `json:"tokens"`
	Paid   bool `json:"paid"`
	// A call a person corrected later.
	Corrected bool `json:"corrected"`
	// Corrections: who, what they did, and the call (nil: not found).
	By         string `json:"by"`
	Kind       string `json:"kind"`
	ActivityID *int64 `json:"activityId"`
}

// Counts sums up an agent's activity for its card.
type Counts struct {
	Today       int `json:"today"`
	Week        int `json:"week"` // calls in the last 7 days
	Errors      int `json:"errors"`
	Corrections int `json:"corrections"`
	// Actions: calls today that asked the pilot for an action.
	Actions int    `json:"actions"`
	Last    *Entry `json:"last"`
}

func clipText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// Record writes down one call and returns its id (0: not written). The
// same error for the same object as the last time is not repeated: loops
// that retry every few minutes (the review a day after) would fill the page
// while the AI is down. One that spent tokens is: Spent adds up the rows.
func (s *Store) Record(ctx context.Context, a Activity) int64 {
	if s == nil || s.DB == nil {
		return 0
	}
	ctx = context.WithoutCancel(ctx)
	if a.At.IsZero() {
		a.At = s.now()
	}
	a.Subject, a.Verdict, a.Error = clipText(a.Subject, 200), clipText(a.Verdict, 200), clipText(a.Error, 500)
	if a.Error != "" && a.Tokens == 0 {
		var last string
		if s.DB.QueryRowContext(ctx, `SELECT error FROM agent_activity WHERE agent=? AND mode=? AND subject=? AND link=? ORDER BY id DESC LIMIT 1`,
			a.Agent, a.Mode, a.Subject, a.Link).Scan(&last) == nil && last == a.Error && len(a.Tools) == 0 {
			return 0
		}
	}
	tools := ""
	if len(a.Tools) > 0 {
		for i := range a.Tools {
			a.Tools[i].Note = clipText(a.Tools[i].Note, 200)
		}
		b, _ := json.Marshal(a.Tools)
		tools = string(b)
	}
	var action any
	if a.ActionID != 0 {
		action = a.ActionID
	}
	res, err := s.DB.ExecContext(ctx, `INSERT INTO agent_activity(agent,mode,at,subject,link,ref,model,duration_ms,verdict,error,tools,action,action_id,tokens,paid) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		a.Agent, a.Mode, a.At.UnixMilli(), a.Subject, a.Link, a.Ref, a.Model, a.Duration.Milliseconds(), a.Verdict, a.Error, tools, clipText(a.Action, 200), action, a.Tokens, a.Paid)
	s.prune(ctx)
	if err != nil {
		return 0
	}
	id, _ := res.LastInsertId()
	if a.Input != "" {
		steps := []byte("[]")
		for i := range a.Steps {
			a.Steps[i].Args, a.Steps[i].Result = clipText(a.Steps[i].Args, 1000), clipText(a.Steps[i].Result, 4000)
		}
		if len(a.Steps) > 0 {
			steps, _ = json.Marshal(a.Steps)
		}
		s.DB.ExecContext(ctx, `INSERT INTO agent_calls(activity_id,at,input,steps,output) VALUES(?,?,?,?,?)`,
			id, a.At.UnixMilli(), clipText(a.Input, 50000), string(steps), clipText(a.Output, 20000))
	}
	return id
}

// Call is what the call with activity id said and read (sql.ErrNoRows: none
// kept, or older than KeepCalls).
func (s *Store) Call(ctx context.Context, id int64) (CallLog, error) {
	c := CallLog{ID: id}
	var at int64
	var steps string
	err := s.DB.QueryRowContext(ctx, `SELECT a.agent,a.mode,a.at,a.model,a.verdict,a.error,c.input,c.steps,c.output
		FROM agent_calls c JOIN agent_activity a ON a.id=c.activity_id WHERE c.activity_id=?`, id).
		Scan(&c.Agent, &c.Mode, &at, &c.Model, &c.Verdict, &c.Error, &c.Input, &steps, &c.Output)
	if err != nil {
		return c, err
	}
	c.At = time.UnixMilli(at)
	err = json.Unmarshal([]byte(steps), &c.Steps)
	return c, err
}

// Spent is the tokens agent took on paid models this calendar month (local
// time).
func (s *Store) Spent(ctx context.Context, agent string) int {
	if s == nil || s.DB == nil {
		return 0
	}
	now := s.now()
	y, m, _ := now.Date()
	from := time.Date(y, m, 1, 0, 0, 0, 0, now.Location()).UnixMilli()
	var n int
	s.DB.QueryRowContext(ctx, `SELECT coalesce(sum(tokens),0) FROM agent_activity WHERE agent=? AND paid=1 AND at>=?`, agent, from).Scan(&n)
	return n
}

// CorrectAction writes down that a person rejected or undid the pilot's
// action actionID, when an agent's call asked for it (else nothing).
func (s *Store) CorrectAction(ctx context.Context, actionID int64, kind, by, summary, link string) {
	if s == nil || s.DB == nil || actionID == 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	var id int64
	var agent, mode string
	if s.DB.QueryRowContext(ctx, `SELECT id,agent,mode FROM agent_activity WHERE action_id=? ORDER BY id DESC LIMIT 1`, actionID).Scan(&id, &agent, &mode) != nil {
		return
	}
	s.DB.ExecContext(ctx, `INSERT INTO agent_corrections(activity_id,agent,mode,at,by,kind,summary,link) VALUES(?,?,?,?,?,?,?,?)`,
		id, agent, mode, s.now().UnixMilli(), by, kind, clipText(summary, 300), link)
}

// Correct writes down a correction, linked to the newest call of that
// agent and mode about the same object.
func (s *Store) Correct(ctx context.Context, c Correction) {
	if s == nil || s.DB == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	var act sql.NullInt64
	if c.Ref != "" {
		s.DB.QueryRowContext(ctx, `SELECT id FROM agent_activity WHERE agent=? AND mode=? AND ref=? ORDER BY id DESC LIMIT 1`, c.Agent, c.Mode, c.Ref).Scan(&act)
	}
	s.DB.ExecContext(ctx, `INSERT INTO agent_corrections(activity_id,agent,mode,at,by,kind,summary,link) VALUES(?,?,?,?,?,?,?,?)`,
		act, c.Agent, c.Mode, s.now().UnixMilli(), c.By, c.Kind, clipText(c.Summary, 300), c.Link)
}

// prune drops what is older than Keep, once a day.
func (s *Store) prune(ctx context.Context) {
	now := s.now()
	s.mu.Lock()
	due := now.Sub(s.pruned) > 24*time.Hour
	if due {
		s.pruned = now
	}
	s.mu.Unlock()
	if !due {
		return
	}
	before := now.Add(-Keep).UnixMilli()
	s.DB.ExecContext(ctx, `DELETE FROM agent_activity WHERE at<?`, before)
	s.DB.ExecContext(ctx, `DELETE FROM agent_calls WHERE at<?`, now.Add(-KeepCalls).UnixMilli())
	s.DB.ExecContext(ctx, `DELETE FROM agent_corrections WHERE at<?`, before)
}

// Activity is an agent's latest calls and corrections, newest first.
func (s *Store) Activity(ctx context.Context, agent string, limit int) ([]Entry, error) {
	out := []Entry{}
	if s == nil || s.DB == nil {
		return out, nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT * FROM (
		SELECT 'call', a.id, a.at, a.mode, a.subject, a.link, a.model, a.duration_ms, a.verdict, a.error,
			EXISTS(SELECT 1 FROM agent_corrections c WHERE c.activity_id=a.id), '', '', NULL, a.tools, a.action, a.action_id, a.tokens, a.paid
		FROM agent_activity a WHERE a.agent=?
		UNION ALL
		SELECT 'correction', c.id, c.at, c.mode, c.summary, c.link, '', 0, '', '', 0, c.by, c.kind, c.activity_id, '', '', NULL, 0, 0
		FROM agent_corrections c WHERE c.agent=?
	) ORDER BY 3 DESC, 1 DESC, 2 DESC LIMIT ?`, agent, agent, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var e Entry
		var at int64
		var act, action sql.NullInt64
		var tools string
		if err := rows.Scan(&e.Type, &e.ID, &at, &e.Mode, &e.Subject, &e.Link, &e.Model, &e.DurationMs, &e.Verdict, &e.Error, &e.Corrected, &e.By, &e.Kind, &act,
			&tools, &e.Action, &action, &e.Tokens, &e.Paid); err != nil {
			return nil, err
		}
		e.At = time.UnixMilli(at)
		if act.Valid {
			e.ActivityID = &act.Int64
		}
		if action.Valid {
			e.ActionID = &action.Int64
		}
		e.Tools = []ToolUse{}
		if tools != "" {
			json.Unmarshal([]byte(tools), &e.Tools)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Count sums up an agent's activity: today (local time), the last 7 days,
// and its latest call.
func (s *Store) Count(ctx context.Context, agent string) Counts {
	var c Counts
	if s == nil || s.DB == nil {
		return c
	}
	now := s.now()
	y, m, d := now.Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, now.Location()).UnixMilli()
	week := now.Add(-7 * 24 * time.Hour).UnixMilli()
	s.DB.QueryRowContext(ctx, `SELECT coalesce(sum(at>=?),0), count(*), coalesce(sum(error<>''),0) FROM agent_activity WHERE agent=? AND at>=?`,
		today, agent, week).Scan(&c.Today, &c.Week, &c.Errors)
	s.DB.QueryRowContext(ctx, `SELECT count(*) FROM agent_corrections WHERE agent=? AND at>=?`, agent, week).Scan(&c.Corrections)
	s.DB.QueryRowContext(ctx, `SELECT count(*) FROM agent_activity WHERE agent=? AND at>=? AND action<>''`, agent, today).Scan(&c.Actions)
	var e Entry
	var at int64
	var action sql.NullInt64
	var tools string
	if s.DB.QueryRowContext(ctx, `SELECT id,at,mode,subject,link,model,duration_ms,verdict,error,tools,action,action_id FROM agent_activity WHERE agent=? ORDER BY at DESC, id DESC LIMIT 1`, agent).
		Scan(&e.ID, &at, &e.Mode, &e.Subject, &e.Link, &e.Model, &e.DurationMs, &e.Verdict, &e.Error, &tools, &e.Action, &action) == nil {
		e.Type, e.At = "call", time.UnixMilli(at)
		e.Tools = []ToolUse{}
		if tools != "" {
			json.Unmarshal([]byte(tools), &e.Tools)
		}
		if action.Valid {
			e.ActionID = &action.Int64
		}
		c.Last = &e
	}
	return c
}
