package main

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/store"
)

// Keys and users from before the name rules are named at start.
func TestWarnAmbiguousActors(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.DB.Exec(`INSERT INTO api_keys(name,prefix,secret_hash,scopes,created_at,created_by) VALUES('a, approved by admin','p1','h','["read"]',1,'admin'),('hermes','p2','h','["read"]',1,'admin')`)
	st.DB.Exec(`INSERT INTO users(username,password_hash,role,scopes,created_at) VALUES('key:hermes','','viewer','["read"]',1),('alex','','viewer','["read"]',1)`)
	var out strings.Builder
	if err := warnAmbiguousActors(ctx, st.DB, slog.New(slog.NewTextHandler(&out, nil))); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, `keys="[a, approved by admin]"`) || !strings.Contains(got, "users=[key:hermes]") {
		t.Fatalf("log:\n%s", got)
	}
}
