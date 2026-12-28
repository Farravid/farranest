package housereview

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/farravid/farranest/internal/store"
)

// Verdicts of the agent on a finding; "" is not judged yet.
const (
	Tell  = "tell"
	Aside = "aside"
)

// Finding is something odd that a review found and that is still there (or
// was, when EndedAt is set).
type Finding struct {
	ID         int64      `json:"id"`
	Kind       string     `json:"kind"`
	Resource   string     `json:"resource"`
	MachineID  int64      `json:"machineId,omitempty"`
	Name       string     `json:"name"`
	Link       string     `json:"link"`
	Level      int        `json:"level"`
	Title      string     `json:"title"`
	Detail     string     `json:"detail"`
	Proof      string     `json:"proof,omitempty"`
	Pattern    string     `json:"-"`
	Probe      string     `json:"-"`
	Base       int64      `json:"-"`
	Verdict    string     `json:"verdict"`
	Why        string     `json:"why,omitempty"`
	Todo       string     `json:"todo,omitempty"`
	Action     string     `json:"action,omitempty"`
	ActionID   int64      `json:"actionId,omitempty"`
	FirstSeen  time.Time  `json:"firstSeen"`
	LastSeen   time.Time  `json:"lastSeen"`
	NotifiedAt *time.Time `json:"notifiedAt,omitempty"`
	KnownAt    *time.Time `json:"knownAt,omitempty"`
	KnownBy    string     `json:"knownBy,omitempty"`
	EndedAt    *time.Time `json:"endedAt,omitempty"`
	// NeedsScope is the permission that whoever asked lacks to read the rest.
	NeedsScope string `json:"needsScope,omitempty"`

	notifiedLevel int
	command       bool // Action runs one
}

func (f Finding) id() string { return identity(f.Kind, f.Resource, f.Pattern) }

// FromLog says whether it was read in a log, so that its proof and the agent's
// words may repeat what the log says.
func (f Finding) FromLog() bool { return f.Pattern != "" || f.Proof != "" }

// news: the person has not been told of it as it is now.
func (f Finding) news() bool {
	return f.Verdict != Aside && f.KnownAt == nil && (f.NotifiedAt == nil || f.Level > f.notifiedLevel)
}

const stateKey = "house-review"

// Run is how a review went.
type Run struct {
	At         time.Time `json:"at"`
	DurationMs int64     `json:"durationMs"`
	By         string    `json:"by"` // schedule | person
	Machines   int       `json:"machines"`
	Containers int       `json:"containers"`
	// Unread is what could not be looked at, and why.
	Unread []Unread `json:"unread"`
	// Parts are the calls to the model, and Failed those with no valid answer.
	Parts  int `json:"parts"`
	Failed int `json:"failed"`
	// Found is what is open after it, and New what was not there before.
	Found int `json:"found"`
	New   int `json:"new"`
	// Discarded are the findings of the agent with no proof.
	Discarded int    `json:"discarded"`
	Tokens    int    `json:"tokens"`
	Model     string `json:"model,omitempty"`
	Error     string `json:"error,omitempty"`
}

type state struct {
	LastDaily time.Time `json:"lastDaily"`
	RetryAt   time.Time `json:"retryAt"`
	// Fails are the reviews in a row that the model answered nothing to.
	Fails int  `json:"fails"`
	Last  *Run `json:"last"`
	// Restarts are the containers' counts at RestartsAt.
	Restarts   map[string]restarts `json:"restarts"`
	RestartsAt time.Time           `json:"restartsAt"`
}

// restarts is a container's count, and when Docker created it: another one with
// its name counts from zero.
type restarts struct {
	Count   int    `json:"count"`
	Created string `json:"created,omitempty"`
}

// Store keeps the findings and how the last review went.
type Store struct{ S *store.Store }

func (s Store) state(ctx context.Context) (st state) {
	s.S.GetJSON(ctx, stateKey, &st)
	return st
}

func (s Store) setState(ctx context.Context, st state) error { return s.S.PutJSON(ctx, stateKey, st) }

const columns = `id,kind,resource,pattern,base,machine_id,name,link,level,title,detail,proof,probe,verdict,why,todo,action,coalesce(action_id,0),first_seen,last_seen,notified_at,notified_level,known_at,known_by,ended_at,
	EXISTS(SELECT 1 FROM pilot_actions a WHERE a.id=house_findings.action_id AND a.action='command.run')`

func (s Store) list(ctx context.Context, where string, args ...any) ([]Finding, error) {
	rows, err := s.S.DB.QueryContext(ctx, `SELECT `+columns+` FROM house_findings WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Finding{}
	for rows.Next() {
		var f Finding
		var first, last int64
		var told, known, ended sql.NullInt64
		if err := rows.Scan(&f.ID, &f.Kind, &f.Resource, &f.Pattern, &f.Base, &f.MachineID, &f.Name, &f.Link, &f.Level, &f.Title, &f.Detail, &f.Proof, &f.Probe, &f.Verdict, &f.Why, &f.Todo,
			&f.Action, &f.ActionID, &first, &last, &told, &f.notifiedLevel, &known, &f.KnownBy, &ended, &f.command); err != nil {
			return nil, err
		}
		f.FirstSeen, f.LastSeen = time.UnixMilli(first), time.UnixMilli(last)
		f.NotifiedAt, f.KnownAt, f.EndedAt = timeOf(told), timeOf(known), timeOf(ended)
		out = append(out, f)
	}
	return out, rows.Err()
}

func timeOf(n sql.NullInt64) *time.Time {
	if !n.Valid {
		return nil
	}
	t := time.UnixMilli(n.Int64)
	return &t
}

// Open are the findings still there, the most serious and newest first.
func (s Store) Open(ctx context.Context) ([]Finding, error) {
	return s.list(ctx, `ended_at IS NULL ORDER BY level DESC, first_seen DESC, id`)
}

// Ended are those that went away since a moment.
func (s Store) Ended(ctx context.Context, since time.Time) ([]Finding, error) {
	return s.list(ctx, `ended_at>=? AND verdict!='aside' ORDER BY ended_at DESC, id LIMIT 50`, since.UnixMilli())
}

// put writes down a candidate and returns its row. The agent's words stay
// until it says others, but what it thought of something that is now more serious
// no longer counts.
func (s Store) put(ctx context.Context, c Candidate, now time.Time) (int64, error) {
	var id int64
	err := s.S.DB.QueryRowContext(ctx, `INSERT INTO house_findings(kind,resource,pattern,base,machine_id,name,link,level,title,detail,proof,probe,first_seen,last_seen)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(kind,resource,pattern) WHERE ended_at IS NULL DO UPDATE SET base=excluded.base,machine_id=excluded.machine_id,name=excluded.name,link=excluded.link,level=excluded.level,
			title=excluded.title,detail=excluded.detail,proof=excluded.proof,probe=excluded.probe,last_seen=excluded.last_seen,
			verdict=iif(excluded.level>level,'',verdict),why=iif(excluded.level>level,'',why),todo=iif(excluded.level>level,'',todo)
		RETURNING id`, c.Kind, c.Resource, c.Pattern, c.Base, c.MachineID, c.Name, c.Link, c.Level, c.Title, c.Detail, c.Proof, c.Probe, now.UnixMilli(), now.UnixMilli()).Scan(&id)
	return id, err
}

func (s Store) end(ctx context.Context, id int64, now time.Time) error {
	_, err := s.S.DB.ExecContext(ctx, `UPDATE house_findings SET ended_at=? WHERE id=? AND ended_at IS NULL`, now.UnixMilli(), id)
	return err
}

// keepEnded is how long a finding that ended is kept.
const keepEnded = 90 * day

func (s Store) prune(ctx context.Context, now time.Time) error {
	_, err := s.S.DB.ExecContext(ctx, `DELETE FROM house_findings WHERE ended_at<?`, now.Add(-keepEnded).UnixMilli())
	return err
}

func (s Store) judge(ctx context.Context, id int64, verdict, why, todo string) error {
	_, err := s.S.DB.ExecContext(ctx, `UPDATE house_findings SET verdict=?,why=?,todo=? WHERE id=?`, verdict, why, todo, id)
	return err
}

func (s Store) acted(ctx context.Context, id int64, action string, actionID int64) error {
	_, err := s.S.DB.ExecContext(ctx, `UPDATE house_findings SET action=?,action_id=nullif(?,0) WHERE id=?`, action, actionID, id)
	return err
}

func (s Store) told(ctx context.Context, f Finding, now time.Time) error {
	_, err := s.S.DB.ExecContext(ctx, `UPDATE house_findings SET notified_at=?,notified_level=? WHERE id=?`, now.UnixMilli(), f.Level, f.ID)
	return err
}

// ErrNotFound: there is no open finding with that number.
var ErrNotFound = errors.New("That finding is no longer there")

// Know writes down that a person knows about a finding, which is not told
// again while it lasts (or, with on false, that it counts again).
func (s Store) Know(ctx context.Context, id int64, by string, on bool, now time.Time) (Finding, error) {
	var at any
	if on {
		at = now.UnixMilli()
	} else {
		by = ""
	}
	if _, err := s.S.DB.ExecContext(ctx, `UPDATE house_findings SET known_at=?,known_by=? WHERE id=? AND ended_at IS NULL`, at, by, id); err != nil {
		return Finding{}, err
	}
	l, err := s.list(ctx, `id=? AND ended_at IS NULL`, id)
	if err != nil {
		return Finding{}, err
	}
	if len(l) == 0 {
		return Finding{}, ErrNotFound
	}
	return l[0], nil
}
