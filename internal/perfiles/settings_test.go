package perfiles

import (
	"context"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/llm"
)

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
	if err := s.SaveSettings(ctx, "diagrams", Settings{DailyAt: "05:30", Reasoning: llm.ReasoningHigh}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if err := s.SaveSettings(ctx, "diagrams", Settings{DailyAt: "05:30", Reasoning: llm.ReasoningLow}); err != nil {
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
	s2.SaveSettings(ctx, "diagrams", Settings{})
	if s2.Daily("diagrams", time.UTC).On() || s2.Current("diagrams").Version != 0 {
		t.Fatal("right away, and no version")
	}
	if err := s.SaveSettings(ctx, "nobody", Settings{}); err != ErrUnknown {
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

// The person's level beats the mode's, and reasoning a lot gets more time.
func TestReasoningOfTheAgent(t *testing.T) {
	s := openStore(t)
	own := mustMode("updates", "risk").Reasoning
	if s.Reasoning("updates", "risk") != own {
		t.Fatal("the mode's")
	}
	s.SaveSettings(context.Background(), "updates", Settings{Reasoning: llm.ReasoningHigh})
	if s.Reasoning("updates", "risk") != llm.ReasoningHigh || s.Reasoning("watchdog", "diagnosis") != mustMode("watchdog", "diagnosis").Reasoning {
		t.Fatal("the person's, for that agent only")
	}
	if TimeToReason(time.Minute, llm.ReasoningHigh) != 7*time.Minute || TimeToReason(20*time.Minute, llm.ReasoningHigh) != 40*time.Minute || TimeToReason(time.Minute, own) != time.Minute {
		t.Fatal("time")
	}
}
