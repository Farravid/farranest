package fleet

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/store"
)

// S31: with the wrong FARRANEST_SECRET_KEY the hub stops instead of making a
// new agent identity over the stored one.
func TestLoadKeyDoesNotOverwriteOnWrongMasterKey(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	right, _ := secrets.New(secrets.Keys{Seal: [32]byte{1}})
	if err := (&Fleet{DB: st.DB, Box: right, Log: log}).loadKey(ctx); err != nil {
		t.Fatal(err)
	}
	var before string
	st.DB.QueryRow(`SELECT value FROM kv WHERE key=?`, KeyKV).Scan(&before)
	wrong, _ := secrets.New(secrets.Keys{Seal: [32]byte{2}})
	if err := (&Fleet{DB: st.DB, Box: wrong, Log: log}).loadKey(ctx); !errors.Is(err, ErrWrongKey) {
		t.Fatalf("wrong key: %v", err)
	}
	var after string
	st.DB.QueryRow(`SELECT value FROM kv WHERE key=?`, KeyKV).Scan(&after)
	if after != before {
		t.Fatal("the hub identity was overwritten")
	}
	// The demo's key changes every run: it may make a new one.
	if err := (&Fleet{DB: st.DB, Box: wrong, Log: log, Demo: true}).loadKey(ctx); err != nil {
		t.Fatal(err)
	}
}
