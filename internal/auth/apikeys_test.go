package auth

import (
	"context"
	"strings"
	"testing"
)

// Keys with the legacy prefix "faro" keep working.
func TestLookupKeyOldPrefix(t *testing.T) {
	m := newTestManager(t)
	ctx := context.Background()
	k, tok, err := m.CreateKey(ctx, "ha", []string{"read"}, false, nil, "admin")
	if err != nil || !strings.HasPrefix(tok, "farranest_") {
		t.Fatalf("%q %v", tok, err)
	}
	for _, tk := range []string{tok, strings.Replace(tok, "farranest", "faro", 1)} {
		got, err := m.LookupKey(ctx, tk)
		if err != nil || got.ID != k.ID {
			t.Fatalf("%q: %+v %v", tk, got, err)
		}
	}
	if _, err := m.LookupKey(ctx, "other_"+strings.TrimPrefix(tok, "farranest_")); err == nil {
		t.Fatal("unknown prefix accepted")
	}
}

// A comma would let a name pass for "key:x, approved by y", the actor of a
// run a person approved for another key.
func TestKeyNameWithoutComma(t *testing.T) {
	m := newTestManager(t)
	if _, _, err := m.CreateKey(context.Background(), "a, approved by admin", []string{"read"}, false, nil, "admin"); err != ErrKeyName {
		t.Fatalf("comma in name: %v", err)
	}
}

// A user name that reads as another actor ("key:a", a comma) could take a
// key's runbook run or pass for it in the audit log.
func TestUsernameCannotPassForAnotherActor(t *testing.T) {
	m := newTestManager(t)
	ctx := context.Background()
	for _, n := range []string{"key:hermes", "KEY:hermes", "agent:vm", "system", "a, approved by admin", "sam (chat IA)"} {
		if _, err := m.CreateUser(ctx, n, "", "viewer", nil, false); err != ErrUsername {
			t.Errorf("%q: %v", n, err)
		}
		if _, err := m.EnsureExternalUser(ctx, n, ""); err != ErrExternalName {
			t.Errorf("%q: new account from the proxy: %v", n, err)
		}
	}
	if _, err := m.CreateUser(ctx, "alex", "", "viewer", nil, false); err != nil {
		t.Fatal(err)
	}
}

// Accounts made before the name rules keep signing in from the proxy or a
// first OIDC sign-in: refusing them could lock out the only admin. Only new
// accounts follow the rules.
func TestExistingExternalUserKeepsSigningIn(t *testing.T) {
	m := newTestManager(t)
	ctx := context.Background()
	for _, n := range []string{"Doe, John", "key:hermes"} {
		if _, err := m.DB.Exec(`INSERT INTO users(username,password_hash,role,scopes,created_at) VALUES(?,'','admin','["admin"]',1)`, n); err != nil {
			t.Fatal(err)
		}
	}
	if u, err := m.EnsureExternalUser(ctx, "Doe, John", ""); err != nil || u.Username != "Doe, John" {
		t.Fatalf("proxy: %+v %v", u, err)
	}
	if u, err := m.EnsureExternalUser(ctx, "key:hermes", "oidc-subject-1"); err != nil || u.Username != "key:hermes" {
		t.Fatalf("oidc, not linked yet: %+v %v", u, err)
	}
	if _, err := m.EnsureExternalUser(ctx, "Roe, Jane", ""); err != ErrExternalName {
		t.Fatalf("new account with a comma: %v", err)
	}
}
