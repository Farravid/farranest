package settings

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/store"
)

// A new install refuses unknown OIDC identities and keeps doing so after the
// first save; one that saved its settings before knownOnly existed keeps
// creating accounts until someone turns that off.
func TestOIDCAccountCreationDefault(t *testing.T) {
	for _, c := range []struct {
		name, stored string
		knownOnly    bool
	}{
		{"new install", "", true},
		{"stored before the field", `{"general":{"publicUrl":"https://farranest.example.com"},"auth":{"oidc":{"enabled":true,"issuer":"https://auth.example.com","clientId":"farranest"}}}`, false},
		{"stored before, OIDC off", `{"auth":{"oidc":{"enabled":false}}}`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			if c.stored != "" {
				if err := st.PutJSON(ctx, key, json.RawMessage(c.stored)); err != nil {
					t.Fatal(err)
				}
			}
			box, _ := secrets.New(secrets.Keys{Seal: [32]byte{1}})
			s, err := Load(ctx, st, box, "")
			if err != nil {
				t.Fatal(err)
			}
			if got := s.Get().Auth.OIDC.KnownOnly; got != c.knownOnly {
				t.Fatalf("knownOnly = %v at first start, want %v", got, c.knownOnly)
			}
			if _, err := s.Update(ctx, func(a *All) error { a.General.Timezone = "Etc/UTC"; return nil }); err != nil {
				t.Fatal(err)
			}
			if s, err = Load(ctx, st, box, ""); err != nil {
				t.Fatal(err)
			}
			if got := s.Get().Auth.OIDC.KnownOnly; got != c.knownOnly {
				t.Fatalf("knownOnly = %v after a save and a restart, want %v", got, c.knownOnly)
			}
		})
	}
}
