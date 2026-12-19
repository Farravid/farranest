package settings

import (
	"context"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/store"
)

func TestKeyCopiedWithNewlineStillWorks(t *testing.T) {
	box, err := secrets.New([32]byte{1})
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{Box: box}

	sealed, _ := s.Seal("clave\n")
	if got := s.Reveal(sealed); got != "clave" {
		t.Fatalf("Seal+Reveal = %q, want %q", got, "clave")
	}
	// Stored before Seal trimmed.
	old, _ := box.Seal(" clave\n")
	if got := s.Reveal(old); got != "clave" {
		t.Fatalf("Reveal(old) = %q, want %q", got, "clave")
	}
}

// A new install does nothing on its own: the pilot is paused with every
// rule on «ask», and the AI (the vigilante's switch) is off.
func TestNewInstallAutomationOff(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, _ := secrets.New([32]byte{1})
	s, err := Load(context.Background(), st, box, "")
	if err != nil {
		t.Fatal(err)
	}
	a := s.Get()
	if !a.Pilot.Paused {
		t.Fatal("the pilot starts running")
	}
	for _, id := range PilotActions {
		if m := a.Pilot.Mode(id); m != "ask" {
			t.Fatalf("%s: %s", id, m)
		}
	}
	if a.AI.Enabled || len(a.AI.Conns) != 0 {
		t.Fatalf("AI (and with it the vigilante) starts on: %+v", a.AI)
	}
}

func TestQuietHoursActive(t *testing.T) {
	at := func(s string) time.Time { v, _ := time.Parse(time.RFC3339, s); return v }
	night := QuietHours{Enabled: true, From: "22:00", To: "07:00"}
	for _, c := range []struct {
		q    QuietHours
		t    string
		tz   string
		want bool
	}{
		{night, "2026-12-19T23:30:00Z", "Etc/UTC", true},
		{night, "2026-12-19T06:59:00Z", "Etc/UTC", true},
		{night, "2026-12-19T07:00:00Z", "Etc/UTC", false},
		{night, "2026-12-19T12:00:00Z", "Etc/UTC", false},
		{night, "2026-12-19T13:30:00Z", "Asia/Tokyo", true}, // 22:30 in Tokyo
		{QuietHours{Enabled: true, From: "13:00", To: "15:00"}, "2026-12-19T14:00:00Z", "Etc/UTC", true},
		{QuietHours{Enabled: true, From: "13:00", To: "15:00"}, "2026-12-19T16:00:00Z", "Etc/UTC", false},
		{QuietHours{Enabled: false, From: "00:00", To: "23:59"}, "2026-12-19T12:00:00Z", "Etc/UTC", false},
		{QuietHours{Enabled: true, From: "08:00", To: "08:00"}, "2026-12-19T08:00:00Z", "Etc/UTC", false},
	} {
		if got := c.q.Active(at(c.t), c.tz); got != c.want {
			t.Errorf("%+v at %s in %s = %v, want %v", c.q, c.t, c.tz, got, c.want)
		}
	}
}
