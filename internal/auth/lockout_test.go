package auth_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/farravid/farranest/internal/auth"
)

// S33: someone failing on purpose from another LAN address locks the admin's
// name for unknown addresses, not for the computer the admin signs in from.
func TestUserLockoutSparesKnownIP(t *testing.T) {
	ctx := context.Background()
	m := newManager(t)
	if _, err := m.CreateFirstAdmin(ctx, "admin", "a-long-password", "en"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Authenticate(ctx, "admin", "a-long-password", "", "192.0.2.10"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		m.Authenticate(ctx, "admin", "wrong-password", "", "192.0.2.66")
	}
	var rl *auth.RateLimitError
	if _, err := m.Authenticate(ctx, "admin", "a-long-password", "", "192.0.2.67"); !errors.As(err, &rl) {
		t.Fatalf("an unknown address must stay locked: %v", err)
	}
	if _, err := m.Authenticate(ctx, "admin", "a-long-password", "", "192.0.2.10"); err != nil {
		t.Fatalf("the admin's own address was locked out: %v", err)
	}
	// The known address still has its own per-IP limit.
	for i := 0; i < 5; i++ {
		m.Authenticate(ctx, "admin", "wrong-password", "", "192.0.2.10")
	}
	if _, err := m.Authenticate(ctx, "admin", "a-long-password", "", "192.0.2.10"); !errors.As(err, &rl) {
		t.Fatalf("the known address lost its per-IP limit: %v", err)
	}
}

// S34: the password asked inside a session (turn TOTP off, change password)
// has the same attempt limit as a login.
func TestDisableTOTPRateLimited(t *testing.T) {
	ctx := context.Background()
	m := newManager(t)
	u, err := m.CreateFirstAdmin(ctx, "admin", "a-long-password", "en")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if err := m.DisableTOTP(ctx, u.ID, "wrong-password"); !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	var rl *auth.RateLimitError
	if err := m.DisableTOTP(ctx, u.ID, "a-long-password"); !errors.As(err, &rl) {
		t.Fatalf("no limit on DisableTOTP: %v", err)
	}
	if err := m.ChangePassword(ctx, u.ID, 0, "a-long-password", "another-long-password"); !errors.As(err, &rl) {
		t.Fatalf("no limit on ChangePassword: %v", err)
	}
	// The login is not locked by guesses made inside a session.
	if _, err := m.Authenticate(ctx, "admin", "a-long-password", "", "192.0.2.20"); err != nil {
		t.Fatalf("login locked by session guesses: %v", err)
	}
}

// Guesses sent all at once get the same 5 tries as guesses sent one by one,
// at the login and inside a session.
func TestSimultaneousGuessesShareTheLimit(t *testing.T) {
	ctx := context.Background()
	m := newManager(t)
	u, err := m.CreateFirstAdmin(ctx, "admin", "a-long-password", "en")
	if err != nil {
		t.Fatal(err)
	}
	for name, guess := range map[string]func() error{
		"login": func() error {
			_, err := m.Authenticate(ctx, "admin", "wrong-password", "", "192.0.2.66")
			return err
		},
		"session": func() error { return m.DisableTOTP(ctx, u.ID, "wrong-password") },
	} {
		errs := make([]error, 20)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() { errs[i] = guess() })
		}
		wg.Wait()
		tried := 0
		for _, err := range errs {
			var rl *auth.RateLimitError
			if errors.Is(err, auth.ErrInvalidCredentials) {
				tried++
			} else if !errors.As(err, &rl) {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if tried != 5 {
			t.Errorf("%s: %d guesses were answered, want 5", name, tried)
		}
	}
}
