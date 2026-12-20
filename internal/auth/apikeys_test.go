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
	for _, n := range []string{"key:hermes", "KEY:hermes", "agent:vm", "system", "a, approved by admin"} {
		if _, err := m.CreateUser(ctx, n, "", "viewer", nil, false); err != ErrUsername {
			t.Errorf("%q: %v", n, err)
		}
		if ValidExternalName(n) {
			t.Errorf("%q accepted from the IdP", n)
		}
	}
	if _, err := m.CreateUser(ctx, "alex", "", "viewer", nil, false); err != nil {
		t.Fatal(err)
	}
}
