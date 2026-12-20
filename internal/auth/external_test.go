package auth_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/auth"
	"github.com/farravid/farranest/internal/secrets"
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
	if _, err := m.CreateFirstAdmin(ctx, "admin", "a-long-password", "es"); err != nil {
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
}

// The trusted header can come from any local process when the proxy runs on
// the same host: it must not sign in an account that has a local password.
func TestProxyHeaderCannotSignInLocalPassword(t *testing.T) {
	ctx := context.Background()
	m := newManager(t)
	if _, err := m.CreateFirstAdmin(ctx, "admin", "a-long-password", "es"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.EnsureExternalUser(ctx, "admin", ""); !errors.Is(err, auth.ErrExternalNameTaken) {
		t.Fatalf("header signed in the local admin: %v", err)
	}
	// An account made without a password is for external sign-in.
	if _, err := m.CreateUser(ctx, "ana", "", "admin", nil, false); err != nil {
		t.Fatal(err)
	}
	if u, err := m.EnsureExternalUser(ctx, "ana", ""); err != nil || !u.Admin() {
		t.Fatalf("header sign-in of an external account: %v", err)
	}
	if u, err := m.EnsureExternalUser(ctx, "new", ""); err != nil || u.Admin() {
		t.Fatalf("header provisioning: %v %+v", err, u)
	}
}

// An OIDC or header account has no password; setting one from its session
// would keep it signing in after it is removed from the IdP.
func TestExternalUserCannotSetPassword(t *testing.T) {
	ctx := context.Background()
	m := newManager(t)
	u, err := m.EnsureExternalUser(ctx, "sam", "https://idp|2")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.ChangePassword(ctx, u.ID, 0, "", "another-long-password"); !errors.Is(err, auth.ErrExternalAccount) {
		t.Fatalf("external account set a password: %v", err)
	}
	if _, err := m.Authenticate(ctx, "sam", "another-long-password", "", "192.0.2.1"); err == nil {
		t.Fatal("password sign-in works for the external account")
	}
}

func newManager(t *testing.T) *auth.Manager {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _ := secrets.New(secrets.Keys{Seal: [32]byte{1}})
	return auth.NewManager(st.DB, box, false, [32]byte{})
}

// S36: a name from the IdP or the trusted header has the length of a local
// one and no control characters, because it goes to the audit log.
func TestExternalUsernameValidated(t *testing.T) {
	ctx := context.Background()
	m := newManager(t)
	for _, bad := range []string{"", strings.Repeat("a", 65), "eve\nadmin", "eve\x1b[31m", "ev\u200be", " eve"} {
		if _, err := m.EnsureExternalUser(ctx, bad, "https://idp|"+bad); !errors.Is(err, auth.ErrExternalName) {
			t.Errorf("%q accepted: %v", bad, err)
		}
	}
	for _, good := range []string{"eve", "Ωmega.user", strings.Repeat("a", 64)} {
		if _, err := m.EnsureExternalUser(ctx, good, "https://idp|"+good); err != nil {
			t.Errorf("%q refused: %v", good, err)
		}
	}
}
