package auth

import (
	"context"
	"crypto/sha1"
	"errors"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/store"
)

const testPW = "a-fairly-long-password"

func newTestManager(t *testing.T) *Manager {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var key [32]byte
	box, _ := secrets.New(secrets.Keys{Seal: key})
	return NewManager(st.DB, box, false, key)
}

func codeFor(t *testing.T, secretB32 string, at time.Time) string {
	t.Helper()
	raw, err := b32.DecodeString(secretB32)
	if err != nil {
		t.Fatal(err)
	}
	return TOTPCode(raw, at, 30, 6, sha1.New)
}

// Starting the TOTP setup again and leaving keeps the second step that is in
// use: only a right code for the new secret replaces it.
func TestBeginTOTPKeepsActiveSecret(t *testing.T) {
	m := newTestManager(t)
	ctx := context.Background()
	u, err := m.CreateFirstAdmin(ctx, "sam", testPW, "es")
	if err != nil {
		t.Fatal(err)
	}
	awayFromStepEdge()
	first, _ := m.BeginTOTP(ctx, u.ID)
	if err := m.ConfirmTOTP(ctx, u.ID, codeFor(t, first, time.Now().Add(-30*time.Second))); err != nil {
		t.Fatal(err)
	}
	second, _ := m.BeginTOTP(ctx, u.ID)
	if _, err := m.Authenticate(ctx, "sam", testPW, "", "1.2.3.4"); !errors.Is(err, ErrTOTPRequired) {
		t.Fatalf("a new setup turned TOTP off: %v", err)
	}
	if got, _ := m.UserByID(ctx, u.ID); !got.TOTP {
		t.Fatal("user shows TOTP off during a new setup")
	}
	if _, err := m.Authenticate(ctx, "sam", testPW, codeFor(t, first, time.Now()), "1.2.3.4"); err != nil {
		t.Fatalf("the secret in use must still work: %v", err)
	}
	if err := m.ConfirmTOTP(ctx, u.ID, codeFor(t, second, time.Now())); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Authenticate(ctx, "sam", testPW, codeFor(t, second, time.Now().Add(30*time.Second)), "1.2.3.4"); err != nil {
		t.Fatalf("the confirmed secret must replace the old one: %v", err)
	}
}

// awayFromStepEdge waits out the last seconds of a 30 s step, so the codes a
// test computes and the ones Authenticate checks fall in the same step.
func awayFromStepEdge() {
	if time.Now().Unix()%30 >= 27 {
		time.Sleep(4 * time.Second)
	}
}

// A TOTP code works once: the same code again, or an older one still inside
// the ±30 s window, is refused.
func TestTOTPCodeWorksOnce(t *testing.T) {
	m := newTestManager(t)
	ctx := context.Background()
	u, err := m.CreateFirstAdmin(ctx, "sam", testPW, "es")
	if err != nil {
		t.Fatal(err)
	}
	awayFromStepEdge()
	secret, _ := m.BeginTOTP(ctx, u.ID)
	if err := m.ConfirmTOTP(ctx, u.ID, codeFor(t, secret, time.Now().Add(-30*time.Second))); err != nil {
		t.Fatal(err)
	}
	now := codeFor(t, secret, time.Now())
	if _, err := m.Authenticate(ctx, "sam", testPW, now, "1.2.3.4"); err != nil {
		t.Fatalf("first use: %v", err)
	}
	if _, err := m.Authenticate(ctx, "sam", testPW, now, "1.2.3.4"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("replayed code accepted: %v", err)
	}
	if _, err := m.Authenticate(ctx, "sam", testPW, codeFor(t, secret, time.Now().Add(-30*time.Second)), "1.2.3.4"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("older code accepted after a newer one: %v", err)
	}
	if _, err := m.Authenticate(ctx, "sam", testPW, codeFor(t, secret, time.Now().Add(30*time.Second)), "1.2.3.4"); err != nil {
		t.Fatalf("next code: %v", err)
	}
}
