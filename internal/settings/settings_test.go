package settings

import (
	"context"
	"testing"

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
