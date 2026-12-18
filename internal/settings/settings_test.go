package settings

import (
	"testing"

	"github.com/farravid/farranest/internal/secrets"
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
