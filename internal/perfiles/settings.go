package perfiles

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/schedule"
)

// settings are those of an agent nobody has set.
func (p Profile) settings() Settings { return Settings{DailyAt: p.DailyAt, Reasoning: p.Reasoning} }

// Settings are when an agent works and how much its model reasons
// (agent_settings). They are not part of a version.
type Settings struct {
	// DailyAt is the time of day ("06:00") an agent that can wait works at;
	// "": as soon as there is something to do.
	DailyAt string
	// DailySet is when a person chose DailyAt (zero: nobody did).
	DailySet time.Time
	// Reasoning is "" (the server decides), llm.ReasoningLow or
	// llm.ReasoningHigh.
	Reasoning string
}

// CheckSettings validates the settings of agent p.
func CheckSettings(p Profile, v Settings) error {
	switch {
	case v.DailyAt != "" && !p.CanWait:
		return ErrInvalid{"This agent answers something that has just happened, so it cannot wait for a time of day"}
	case v.DailyAt != "" && !schedule.Valid(v.DailyAt):
		return ErrInvalid{"The time of day must be HH:MM, like 06:00, or empty to work right away"}
	case v.Reasoning != "" && v.Reasoning != llm.ReasoningLow && v.Reasoning != llm.ReasoningHigh:
		return ErrInvalid{"The reasoning must be \"low\", \"high\" or empty (the server decides)"}
	}
	return nil
}

func (s *Store) loadSettings(ctx context.Context) (map[string]Settings, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT agent,daily_at,daily_set,reasoning FROM agent_settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Settings{}
	for rows.Next() {
		var id string
		v, err := scanSettings(rows, &id)
		if err != nil {
			return nil, err
		}
		out[id] = v
	}
	return out, rows.Err()
}

func scanSettings(row interface{ Scan(...any) error }, id *string) (Settings, error) {
	var v Settings
	var set int64
	err := row.Scan(id, &v.DailyAt, &set, &v.Reasoning)
	if set > 0 {
		v.DailySet = time.UnixMilli(set)
	}
	return v, err
}

// Settings are those of agent id, or its profile's when nobody changed them.
func (s *Store) Settings(id string) Settings {
	p, _ := Get(id)
	if s == nil {
		return p.settings()
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if v, ok := s.set[id]; ok {
		return v
	}
	return p.settings()
}

// SettingsChange is what a request changes of an agent's settings (nil: it
// stays).
type SettingsChange struct{ DailyAt, Reasoning *string }

// Over is v with the change made.
func (c SettingsChange) Over(v Settings) Settings {
	if c.DailyAt != nil {
		v.DailyAt = *c.DailyAt
	}
	if c.Reasoning != nil {
		v.Reasoning = *c.Reasoning
	}
	return v
}

// ChangeSettings makes the change in agent id's settings and returns them
// before and after. What another request changed meanwhile stays. It doesn't
// validate: CheckSettings.
func (s *Store) ChangeSettings(ctx context.Context, id string, c SettingsChange) (was, now Settings, err error) {
	p, ok := Get(id)
	if !ok {
		return was, now, ErrUnknown
	}
	at := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return was, now, err
	}
	defer tx.Rollback()
	was, err = scanSettings(tx.QueryRowContext(ctx, `SELECT agent,daily_at,daily_set,reasoning FROM agent_settings WHERE agent=?`, id), new(string))
	if errors.Is(err, sql.ErrNoRows) {
		was, err = p.settings(), nil
	}
	if err != nil {
		return was, now, err
	}
	now = c.Over(was)
	if now == was {
		return was, now, nil
	}
	if now.DailyAt != was.DailyAt {
		now.DailySet = at
	}
	var set int64
	if !now.DailySet.IsZero() {
		set = now.DailySet.UnixMilli()
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO agent_settings(agent,daily_at,daily_set,reasoning) VALUES(?,?,?,?)
		ON CONFLICT(agent) DO UPDATE SET daily_at=excluded.daily_at,daily_set=excluded.daily_set,reasoning=excluded.reasoning`,
		id, now.DailyAt, set, now.Reasoning); err != nil {
		return was, now, err
	}
	if err := tx.Commit(); err != nil {
		return was, now, err
	}
	if s.set == nil {
		s.set = map[string]Settings{}
	}
	s.set[id] = now
	return was, now, nil
}

// Daily is agent id's time of day in loc.
func (s *Store) Daily(id string, loc *time.Location) schedule.Daily {
	v := s.Settings(id)
	return schedule.Daily{At: v.DailyAt, Loc: loc, Since: v.DailySet}
}

// Reasoning is how much the model of an agent may reason; "" is as much as its
// server says.
func (s *Store) Reasoning(agent string) string { return s.Settings(agent).Reasoning }

// TimeToReason is how long a call that may take t gets at a reasoning level:
// when the model reasons a lot, twice as long and never less than 6 minutes more.
func TimeToReason(t time.Duration, reasoning string) time.Duration {
	if reasoning != llm.ReasoningHigh {
		return t
	}
	return t + max(t, 6*time.Minute)
}
