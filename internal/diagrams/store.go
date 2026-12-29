package diagrams

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/farravid/farranest/internal/store"
)

// Diagram is one stored diagram.
type Diagram struct {
	Name        string    `json:"name"`
	Type        string    `json:"type"`
	Title       string    `json:"title"`
	IR          string    `json:"-"`
	HTML        string    `json:"-"`
	Story       string    `json:"-"`
	Stage       string    `json:"-"`
	GeneratedAt time.Time `json:"generatedAt"`
	By          string    `json:"by"` // rules | ai
	Model       string    `json:"model,omitempty"`
	Position    int       `json:"-"`
}

// Run is what the last generation did, for the page.
type Run struct {
	At       time.Time `json:"at"`
	Scope    string    `json:"scope"` // auto | changed | one | all
	By       string    `json:"by"`    // rules | ai
	Model    string    `json:"model,omitempty"`
	Tokens   int       `json:"tokens"`
	Duration int64     `json:"durationMs"`
	Affected []string  `json:"affected,omitempty"`
	Redone   []string  `json:"redone,omitempty"`
	Summary  string    `json:"summary,omitempty"`
	Error    string    `json:"error,omitempty"`
	// Instructions a person gave, kept to offer them again.
	Instructions string `json:"instructions,omitempty"`
	// answered: the model gave some answer, kept or not.
	answered bool
	// failed: the diagrams left out of a run that kept the others.
	failed []Failure
}

// Failure is a diagram that could not be redrawn while others were kept.
type Failure struct {
	Name  string `json:"name"`
	Title string `json:"title,omitempty"`
	// Reason: refused (by archify, after the repairs), model (the repair got no
	// answer), renderer (archify could not draw it) rejected (by archify, as
	// the rules draw it) or noAi (only the AI draws it, and there is none).
	Reason string `json:"reason"`
	// Kept: the diagram existed, and what is shown is from before.
	Kept bool `json:"kept"`
}

// State is kept in kv (map.state): the facts the diagrams in force were
// drawn from, and the last run.
type State struct {
	Facts       *Facts `json:"facts,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Lang        string `json:"lang,omitempty"`
	// Changed is when the facts first differed from Fingerprint (zero when
	// they don't), Seen their fingerprint at the last look and SeenAt since
	// when it is that one: the debounce before regenerating.
	Changed time.Time `json:"changed,omitzero"`
	Seen    string    `json:"seen,omitempty"`
	SeenAt  time.Time `json:"seenAt,omitzero"`
	LastAI  time.Time `json:"lastAi,omitzero"`
	// NextAI is when an automatic AI pass may run again (aiWait).
	NextAI time.Time `json:"nextAi,omitzero"`
	// NextRules is when the rules may try again on their own after a failure.
	NextRules time.Time `json:"nextRules,omitzero"`
	// NoAnswer: the model gave no answer to the last AI pass, so NextAI also
	// holds back a daily one.
	NoAnswer bool `json:"noAnswer,omitempty"`
	// LastDaily is the last pass over the whole homelab the model answered, or
	// the last time of day at which there was nothing to do.
	LastDaily time.Time `json:"lastDaily,omitzero"`
	// LastAnalysis is the last AI pass over the whole homelab (analysisDue).
	LastAnalysis time.Time `json:"lastAnalysis,omitzero"`
	Last         *Run      `json:"last,omitempty"`
	// Failed are the diagrams that are not up to date because they failed, and
	// Missing what no diagram in force shows while there are any.
	Failed  []Failure `json:"failed,omitempty"`
	Missing []string  `json:"missing,omitempty"`
}

const stateKey = "map.state"

// lastDaily is when the day's pass was last settled. Before the first, any AI
// pass counts: an agent that starts to work once a day waits for its time.
func (st State) lastDaily() time.Time {
	if st.LastDaily.IsZero() {
		return st.LastAI
	}
	return st.LastDaily
}

func (st State) retryAt() time.Time {
	if st.NoAnswer {
		return st.NextAI
	}
	return time.Time{}
}

// Store keeps the diagrams in map_diagrams.
type Store struct{ S *store.Store }

func (s Store) State(ctx context.Context) State {
	var st State
	s.S.GetJSON(ctx, stateKey, &st)
	return st
}

func (s Store) SetState(ctx context.Context, st State) error { return s.S.PutJSON(ctx, stateKey, st) }

// List returns the diagrams without their pages, overview first.
func (s Store) List(ctx context.Context) ([]Diagram, error) {
	rows, err := s.S.DB.QueryContext(ctx, `SELECT name,type,title,story<>'',generated_at,by,model,position FROM map_diagrams ORDER BY position,name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Diagram
	for rows.Next() {
		var d Diagram
		var story bool
		var at int64
		if err := rows.Scan(&d.Name, &d.Type, &d.Title, &story, &at, &d.By, &d.Model, &d.Position); err != nil {
			return nil, err
		}
		if story {
			d.Story = "1"
		}
		d.GeneratedAt = time.UnixMilli(at)
		out = append(out, d)
	}
	return out, rows.Err()
}

// All returns every diagram with its IR, story and page.
func (s Store) All(ctx context.Context) (map[string]Diagram, error) {
	rows, err := s.S.DB.QueryContext(ctx, `SELECT name,type,title,ir,html,story,stage,generated_at,by,model,position FROM map_diagrams`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Diagram{}
	for rows.Next() {
		var d Diagram
		var at int64
		if err := rows.Scan(&d.Name, &d.Type, &d.Title, &d.IR, &d.HTML, &d.Story, &d.Stage, &at, &d.By, &d.Model, &d.Position); err != nil {
			return nil, err
		}
		d.GeneratedAt = time.UnixMilli(at)
		out[d.Name] = d
	}
	return out, rows.Err()
}

// Page returns a diagram's page, or its story page.
func (s Store) Page(ctx context.Context, name string, stage bool) (string, error) {
	col := "html"
	if stage {
		col = "stage"
	}
	var page string
	err := s.S.DB.QueryRowContext(ctx, `SELECT `+col+` FROM map_diagrams WHERE name=?`, name).Scan(&page)
	if err == sql.ErrNoRows || err == nil && page == "" {
		return "", sql.ErrNoRows
	}
	return page, err
}

// Save writes the delivered diagrams and removes the deleted ones in one
// transaction, so the page never shows half a generation.
func (s Store) Save(ctx context.Context, put []Diagram, deleted []string) error {
	tx, err := s.S.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, d := range put {
		if _, err := tx.ExecContext(ctx, `INSERT INTO map_diagrams(name,type,title,ir,html,story,stage,generated_at,by,model,position)
			VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(name) DO UPDATE SET type=excluded.type,title=excluded.title,ir=excluded.ir,html=excluded.html,
			story=excluded.story,stage=excluded.stage,generated_at=excluded.generated_at,by=excluded.by,model=excluded.model,position=excluded.position`,
			d.Name, d.Type, d.Title, d.IR, d.HTML, d.Story, d.Stage, d.GeneratedAt.UnixMilli(), d.By, d.Model, d.Position); err != nil {
			return err
		}
	}
	for _, n := range deleted {
		if _, err := tx.ExecContext(ctx, `DELETE FROM map_diagrams WHERE name=?`, n); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// title reads meta.title from an IR.
func title(ir []byte) string {
	var v struct {
		Meta struct {
			Title string `json:"title"`
		} `json:"meta"`
	}
	json.Unmarshal(ir, &v)
	return v.Meta.Title
}
