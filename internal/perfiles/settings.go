package perfiles

import (
	"context"
	"time"

	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/schedule"
)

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
		var v Settings
		var set int64
		if err := rows.Scan(&id, &v.DailyAt, &set, &v.Reasoning); err != nil {
			return nil, err
		}
		if set > 0 {
			v.DailySet = time.UnixMilli(set)
		}
		out[id] = v
	}
	return out, rows.Err()
}

// Settings are those of agent id, or its profile's when nobody changed them.
func (s *Store) Settings(id string) Settings {
	p, _ := Get(id)
	if s == nil {
		return Settings{DailyAt: p.DailyAt}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if v, ok := s.set[id]; ok {
		return v
	}
	return Settings{DailyAt: p.DailyAt}
}

// SaveSettings keeps v for agent id. It doesn't validate: CheckSettings.
func (s *Store) SaveSettings(ctx context.Context, id string, v Settings) error {
	if _, ok := Get(id); !ok {
		return ErrUnknown
	}
	cur := s.Settings(id)
	if v.DailySet = cur.DailySet; v.DailyAt != cur.DailyAt {
		v.DailySet = s.now()
	}
	var set int64
	if !v.DailySet.IsZero() {
		set = v.DailySet.UnixMilli()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO agent_settings(agent,daily_at,daily_set,reasoning) VALUES(?,?,?,?)
		ON CONFLICT(agent) DO UPDATE SET daily_at=excluded.daily_at,daily_set=excluded.daily_set,reasoning=excluded.reasoning`,
		id, v.DailyAt, set, v.Reasoning); err != nil {
		return err
	}
	if s.set == nil {
		s.set = map[string]Settings{}
	}
	s.set[id] = v
	return nil
}

// Daily is agent id's time of day in loc.
func (s *Store) Daily(id string, loc *time.Location) schedule.Daily {
	v := s.Settings(id)
	return schedule.Daily{At: v.DailyAt, Loc: loc, Since: v.DailySet}
}

// Reasoning is how much the model may reason in a mode: what the person chose
// for the agent, else the mode's.
func (s *Store) Reasoning(agent, mode string) string {
	if r := s.Settings(agent).Reasoning; r != "" {
		return r
	}
	return mustMode(agent, mode).Reasoning
}

// TimeToReason is how long a call that may take t gets at a reasoning level:
// when the model reasons a lot, twice as long and never less than 6 minutes more.
func TimeToReason(t time.Duration, reasoning string) time.Duration {
	if reasoning != llm.ReasoningHigh {
		return t
	}
	return t + max(t, 6*time.Minute)
}
