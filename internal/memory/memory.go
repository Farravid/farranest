// Package memory keeps what fixed each problem: a note per problem of a
// monitor, written when the pilot verified the fix and handed back by the
// diagnosis the next time (docs/architecture/knowledge.md).
//
// The code writes the symptom, the fix and the check; the agent only the cause
// and which log line proves it. So nothing a log says becomes the note's advice,
// and a note is only text: it gives no permission and no class to any action.
package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/redact"
)

const (
	// MaxText is the size of a whole note.
	MaxText = 600
	// keepGone is how long the notes of a deleted monitor are kept.
	keepGone = 30 * 24 * time.Hour

	Active    = "active"
	Proposed  = "proposed" // waits for a person
	Doubtful  = "doubtful" // its fix failed the last time
	discarded = "discarded"
)

// Sizes of each part, which with their labels fit in MaxText.
const (
	maxSymptom = 100
	maxCause   = 140
	maxProof   = 120
	maxFix     = 100
	maxChecked = 50
)

var (
	ErrNotFound = errors.New("not_found")
	ErrEmpty    = errors.New("The note is empty")
	ErrTooLong  = fmt.Errorf("The note is longer than %d characters", MaxText)
	ErrMonitor  = errors.New("That monitor does not exist")
	ErrState    = errors.New("The note is no longer waiting for an answer")
)

type Memory struct {
	DB *sql.DB
	// Agents writes the cause of a verified fix. With the AI off, the note keeps
	// the cause of the diagnosis, if there was one.
	Agents  perfiles.Runner
	Publish func(topic string, v any)
	Now     func() time.Time
	Log     *slog.Logger

	mu sync.Mutex // one writer looks for the note of a problem at a time
}

// Note is one problem of one monitor.
type Note struct {
	ID          int64      `json:"id"`
	MonitorID   int64      `json:"monitorId"`
	MonitorName string     `json:"monitorName"`
	Symptom     string     `json:"symptom"`
	Cause       string     `json:"cause"`
	Proof       string     `json:"proof"`
	Fix         string     `json:"fix"`
	Checked     string     `json:"checked"`
	Text        string     `json:"text"`
	Origin      string     `json:"origin"`
	State       string     `json:"state"`
	IncidentID  *int64     `json:"incidentId"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
	UsedAt      *time.Time `json:"usedAt"`
	Uses        int        `json:"uses"`

	symptomKey, fixKey string
	thing              string // see thingOf
}

// Body is the note in words.
func (n *Note) Body() string {
	if n.Text != "" {
		return n.Text
	}
	var b strings.Builder
	line := func(label, text string) {
		if text != "" {
			fmt.Fprintf(&b, "%s: %s\n", label, text)
		}
	}
	line("Symptom", n.Symptom)
	if n.Cause != "" {
		line("Cause (the agent's guess, not checked)", "“"+n.Cause+"”")
	}
	if n.Proof != "" {
		line("Log quote", "“"+n.Proof+"”")
	}
	line("Done", n.Fix)
	line("Checked", n.Checked)
	return strings.TrimSpace(b.String())
}

const columns = `n.id, n.monitor_id, coalesce((SELECT json_extract(m.config,'$.name') FROM monitors m WHERE m.id=n.monitor_id),''),
	n.symptom, n.cause, n.proof, n.fix, n.checked, n.text, n.origin, n.state, n.incident_id, n.created_at, n.updated_at, n.used_at, n.uses, n.symptom_key, n.fix_key, n.thing`

func (m *Memory) query(ctx context.Context, where string, args ...any) ([]Note, error) {
	rows, err := m.DB.QueryContext(ctx, `SELECT `+columns+` FROM notes n WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Note{}
	for rows.Next() {
		var n Note
		var created, updated int64
		var used *int64
		if err := rows.Scan(&n.ID, &n.MonitorID, &n.MonitorName, &n.Symptom, &n.Cause, &n.Proof, &n.Fix, &n.Checked, &n.Text,
			&n.Origin, &n.State, &n.IncidentID, &created, &updated, &used, &n.Uses, &n.symptomKey, &n.fixKey, &n.thing); err != nil {
			return nil, err
		}
		n.CreatedAt, n.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
		if used != nil {
			t := time.UnixMilli(*used)
			n.UsedAt = &t
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// List is every note but the discarded ones, those that wait for a person first.
func (m *Memory) List(ctx context.Context) ([]Note, error) {
	return m.query(ctx, `n.state<>'discarded' ORDER BY n.state<>'proposed', n.updated_at DESC, n.id DESC`)
}

func (m *Memory) Get(ctx context.Context, id int64) (Note, error) {
	ns, err := m.query(ctx, `n.id=? AND n.state<>'discarded'`, id)
	if err != nil {
		return Note{}, err
	}
	if len(ns) == 0 {
		return Note{}, ErrNotFound
	}
	return ns[0], nil
}

// Add keeps a person's own note.
func (m *Memory) Add(ctx context.Context, monitorID int64, text string) (Note, error) {
	text, err := person(text)
	if err != nil {
		return Note{}, err
	}
	var there bool
	if err := m.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM monitors WHERE id=? AND deleted_at IS NULL)`, monitorID).Scan(&there); err != nil {
		return Note{}, err
	}
	if !there {
		return Note{}, ErrMonitor
	}
	now := m.now().UnixMilli()
	res, err := m.DB.ExecContext(ctx, `INSERT INTO notes(monitor_id,text,origin,state,created_at,updated_at) VALUES(?,?,'person','active',?,?)`, monitorID, text, now, now)
	if err != nil {
		return Note{}, err
	}
	id, _ := res.LastInsertId()
	m.changed()
	return m.Get(ctx, id)
}

// Edit puts a person's words in place of the note's and puts it in use: it is
// also how a proposal is corrected and a doubtful note is settled.
func (m *Memory) Edit(ctx context.Context, id int64, text string) (Note, error) {
	text, err := person(text)
	if err != nil {
		return Note{}, err
	}
	return m.set(ctx, id, `text=?, state='active', updated_at=?`, text, m.now().UnixMilli())
}

// Accept puts a proposal in use as it is.
func (m *Memory) Accept(ctx context.Context, id int64) (Note, error) {
	n, err := m.Get(ctx, id)
	if err != nil {
		return n, err
	}
	if n.State != Proposed {
		return n, ErrState
	}
	return m.set(ctx, id, `state='active', updated_at=?`, m.now().UnixMilli())
}

func (m *Memory) set(ctx context.Context, id int64, what string, args ...any) (Note, error) {
	if _, err := m.DB.ExecContext(ctx, `UPDATE notes SET `+what+` WHERE id=? AND state<>'discarded'`, append(args, id)...); err != nil {
		return Note{}, err
	}
	m.changed()
	return m.Get(ctx, id)
}

// Delete hides a note. The row stays until its monitor goes, so that the same
// incident is not proposed again and Restore can bring it back.
func (m *Memory) Delete(ctx context.Context, id int64) error {
	if _, err := m.Get(ctx, id); err != nil {
		return err
	}
	_, err := m.DB.ExecContext(ctx, `UPDATE notes SET state='discarded' WHERE id=?`, id)
	m.changed()
	return err
}

// Before is what Restore needs to leave a note as it was.
type Before struct {
	ID    int64  `json:"id"`
	Text  string `json:"text"`
	State string `json:"state"`
}

func (n *Note) Before() Before { return Before{n.ID, n.Text, n.State} }

func (m *Memory) Restore(ctx context.Context, b Before) error {
	res, err := m.DB.ExecContext(ctx, `UPDATE notes SET text=?, state=? WHERE id=?`, b.Text, b.State, b.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	m.changed()
	return nil
}

// Hint is a note as the diagnosis shows it.
type Hint struct {
	ID    int64     `json:"id"`
	At    time.Time `json:"at"`
	About string    `json:"about"` // the monitor, when it is another one's
	Text  string    `json:"text"`
}

// Brief is what is known about a monitor that shows this symptom (the text of
// its check): up to two notes of its own and one of another monitor with the
// same symptom. Without logs, whoever asks may not read them: no quotes.
func (m *Memory) Brief(ctx context.Context, monitorID int64, symptom string, logs bool) ([]Hint, error) {
	key, _ := symptomOf(symptom)
	own, err := m.query(ctx, `n.monitor_id=? AND n.state='active' AND n.gone_at IS NULL
		ORDER BY n.symptom_key=? DESC, n.origin='person' DESC, n.updated_at DESC, n.id DESC LIMIT 2`, monitorID, key)
	if err != nil {
		return nil, err
	}
	var others []Note
	if classed(key) {
		if others, err = m.query(ctx, `n.monitor_id<>? AND n.symptom_key=? AND n.state='active' AND n.gone_at IS NULL
			ORDER BY n.updated_at DESC, n.id DESC LIMIT 1`, monitorID, key); err != nil {
			return nil, err
		}
	}
	out := []Hint{}
	for i, n := range append(own, others...) {
		if !logs {
			n.Proof = ""
		}
		h := Hint{ID: n.ID, At: n.UpdatedAt, Text: n.Body()}
		if i >= len(own) {
			h.About = quoted(n.MonitorName, 60)
		}
		out = append(out, h)
	}
	return out, nil
}

// Used writes down that the diagnosis of an incident carried these notes.
func (m *Memory) Used(ctx context.Context, incidentID int64, ids []int64) {
	now := m.now().UnixMilli()
	for _, id := range ids {
		res, err := m.DB.ExecContext(ctx, `INSERT OR IGNORE INTO note_uses(note_id,incident_id,at) VALUES(?,?,?)`, id, incidentID, now)
		if err != nil {
			m.warn("memory: use not written", err)
			return
		}
		// The agent and a person may ask for the same incident many times.
		first, _ := res.RowsAffected()
		m.DB.ExecContext(ctx, `UPDATE notes SET used_at=?, uses=uses+? WHERE id=?`, now, first, id)
	}
}

// Start proposes notes and drops the ones of deleted monitors until ctx ends.
func (m *Memory) Start(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		m.Sweep(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (m *Memory) Sweep(ctx context.Context) {
	now := m.now()
	const gone = `NOT EXISTS (SELECT 1 FROM monitors m WHERE m.id=notes.monitor_id AND m.deleted_at IS NULL)`
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE notes SET gone_at=NULL WHERE gone_at IS NOT NULL AND NOT ` + gone, nil},
		{`UPDATE notes SET gone_at=? WHERE gone_at IS NULL AND ` + gone, []any{now.UnixMilli()}},
		{`DELETE FROM notes WHERE gone_at<?`, []any{now.Add(-keepGone).UnixMilli()}},
	} {
		if _, err := m.DB.ExecContext(ctx, q.sql, q.args...); err != nil && ctx.Err() == nil {
			m.warn("memory: notes of deleted monitors", err)
		}
	}
	if err := m.propose(ctx); err != nil && ctx.Err() == nil {
		m.warn("memory: proposals", err)
	}
}

func (m *Memory) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Memory) changed() {
	if m.Publish != nil {
		m.Publish("settings", map[string]string{"section": "memory"})
	}
}

func (m *Memory) warn(msg string, err error) {
	if m.Log != nil {
		m.Log.Warn(msg, "err", err)
	}
}

// person checks what a person wrote. It is redacted too: a note goes to the AI.
func person(text string) (string, error) {
	text = strings.TrimSpace(redact.Text(strings.ReplaceAll(text, "\r\n", "\n")))
	if text == "" {
		return "", ErrEmpty
	}
	if len([]rune(text)) > MaxText {
		return "", ErrTooLong
	}
	return text, nil
}

// labels are the names of a note's fields where they could pass for one.
var labels = regexp.MustCompile(`(?i)\b(symptom|cause(?:\s*\([^)]*\))?|log quote|done|checked)\s*[:：∶꞉]`)

// clean makes one line of text from outside, without its secrets and without
// what separates or names the fields of a note (the diagnosis joins them with
// "|"): a log cannot open a field of its own.
func clean(s string, limit int) string {
	s = redact.Text(s)
	s = strings.Join(strings.FieldsFunc(s, func(c rune) bool { return unicode.IsSpace(c) || !unicode.IsPrint(c) }), " ")
	s = strings.NewReplacer("|", "/", "¦", "/", "｜", "/", "│", "/").Replace(s)
	s = labels.ReplaceAllString(s, "$1 -")
	if r := []rune(s); len(r) > limit {
		s = strings.TrimSpace(string(r[:limit-1])) + "…"
	}
	return s
}

// quoted is clean for what goes between quotes: nothing in it closes them.
func quoted(s string, limit int) string {
	return strings.Map(func(c rune) rune {
		if c == '"' || c == '＂' || unicode.In(c, unicode.Pi, unicode.Pf) {
			return '\''
		}
		return c
	}, clean(s, limit))
}
