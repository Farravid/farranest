package perfiles

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/llm"
)

func change(at, reasoning string) SettingsChange { return SettingsChange{&at, &reasoning} }

func TestSettings(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	if v := s.Settings("diagrams"); v != (Settings{DailyAt: "06:00"}) {
		t.Fatalf("nobody changed them: %+v", v)
	}
	if v := (*Store)(nil).Settings("inventory"); v != (Settings{}) {
		t.Fatalf("%+v", v)
	}
	if _, _, err := s.ChangeSettings(ctx, "diagrams", change("05:30", llm.ReasoningHigh)); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if _, _, err := s.ChangeSettings(ctx, "diagrams", change("05:30", llm.ReasoningLow)); err != nil {
		t.Fatal(err)
	}
	// A new Store reads them back; another reasoning does not move the time.
	s2 := &Store{DB: s.DB}
	if err := s2.Load(ctx); err != nil {
		t.Fatal(err)
	}
	d := s2.Daily("diagrams", time.UTC)
	if d.At != "05:30" || !d.Since.Equal(now.Add(-time.Hour)) || s2.Settings("diagrams").Reasoning != llm.ReasoningLow {
		t.Fatalf("%+v", s2.Settings("diagrams"))
	}
	// Right away is a choice too, not a return to the default.
	s2.ChangeSettings(ctx, "diagrams", change("", ""))
	if s2.Daily("diagrams", time.UTC).On() || s2.Current("diagrams").Version != 0 {
		t.Fatal("right away, and no version")
	}
	if _, _, err := s.ChangeSettings(ctx, "nobody", SettingsChange{}); err != ErrUnknown {
		t.Fatal(err)
	}
}

func TestCheckSettings(t *testing.T) {
	for _, c := range []struct {
		agent string
		v     Settings
		ok    bool
	}{
		{"diagrams", Settings{DailyAt: "06:00", Reasoning: "high"}, true},
		{"inventory", Settings{DailyAt: "23:59", Reasoning: "low"}, true},
		{"watchdog", Settings{Reasoning: "high"}, true},
		{"watchdog", Settings{DailyAt: "06:00"}, false},
		{"updates", Settings{DailyAt: "06:00"}, false},
		{"assistant", Settings{DailyAt: "06:00"}, false},
		{"diagrams", Settings{DailyAt: "6"}, false},
		{"diagrams", Settings{Reasoning: "off"}, false},
	} {
		p, _ := Get(c.agent)
		if err := CheckSettings(p, c.v); (err == nil) != c.ok {
			t.Errorf("%s %+v: %v", c.agent, c.v, err)
		}
	}
}

// Two people who change one setting each at the same time do not undo each
// other's.
func TestSettingsChangedAtOnce(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	for i := range 30 {
		at, level := fmt.Sprintf("05:%02d", i), []string{llm.ReasoningLow, llm.ReasoningHigh}[i%2]
		var wg sync.WaitGroup
		for _, c := range []SettingsChange{{DailyAt: &at}, {Reasoning: &level}} {
			wg.Go(func() {
				if _, _, err := s.ChangeSettings(ctx, "diagrams", c); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if v := s.Settings("diagrams"); v.DailyAt != at || v.Reasoning != level {
			t.Fatalf("%+v, expected %s and %s", v, at, level)
		}
	}
}

// The person's level beats the mode's, and reasoning a lot gets more time.
func TestReasoningOfTheAgent(t *testing.T) {
	s := openStore(t)
	mode := &mustGet("updates").Modes[0]
	was := mode.Reasoning
	mode.Reasoning = llm.ReasoningLow
	t.Cleanup(func() { mode.Reasoning = was })
	if got := s.Reasoning("updates", mode.ID); got != llm.ReasoningLow {
		t.Fatalf("nobody chose: %q, expected the mode's", got)
	}
	high := llm.ReasoningHigh
	s.ChangeSettings(context.Background(), "updates", SettingsChange{Reasoning: &high})
	if s.Reasoning("updates", mode.ID) != high || s.Reasoning("watchdog", "diagnosis") != mustMode("watchdog", "diagnosis").Reasoning {
		t.Fatal("the person's, for that agent only")
	}
	if TimeToReason(time.Minute, high) != 7*time.Minute || TimeToReason(20*time.Minute, high) != 40*time.Minute || TimeToReason(time.Minute, llm.ReasoningLow) != time.Minute {
		t.Fatal("time")
	}
}
