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
