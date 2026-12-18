package auth_test

import (
	"context"
	"errors"
	"testing"

	"github.com/farravid/farranest/internal/auth"
	"github.com/farravid/farranest/internal/store"
)

// An OIDC account whose preferred_username matches the local admin must not
// sign in as that admin.
func TestOIDCNameCannotClaimLocalAccount(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	m := auth.NewManager(st.DB, nil, true, [32]byte{})
	if _, err := m.CreateFirstAdmin(ctx, "admin", "una-clave-larga", "es"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.EnsureExternalUser(ctx, "admin", "https://idp|1"); !errors.Is(err, auth.ErrExternalNameTaken) {
		t.Fatalf("local admin claimed by OIDC: %v", err)
	}
	// A new name is provisioned and linked; a second subject can't take it.
	u, err := m.EnsureExternalUser(ctx, "sam", "https://idp|2")
	if err != nil || u.Admin() {
		t.Fatalf("new OIDC user: %v %+v", err, u)
	}
	if again, err := m.EnsureExternalUser(ctx, "sam", "https://idp|2"); err != nil || again.ID != u.ID {
		t.Fatalf("same subject signs in again: %v", err)
	}
	if _, err := m.EnsureExternalUser(ctx, "sam", "https://idp|3"); !errors.Is(err, auth.ErrExternalNameTaken) {
		t.Fatalf("another subject took sam: %v", err)
	}
	// The trusted proxy header (no subject) keeps matching by name.
	if u, err := m.EnsureExternalUser(ctx, "admin", ""); err != nil || !u.Admin() {
		t.Fatalf("proxy header sign-in: %v", err)
	}
}
