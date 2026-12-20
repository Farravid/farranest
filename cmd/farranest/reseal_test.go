package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

func sealV1(key [32]byte, plain string) string {
	block, _ := aes.NewCipher(key[:])
	aead, _ := cipher.NewGCM(block)
	nonce := make([]byte, aead.NonceSize())
	rand.Read(nonce)
	return "v1:" + base64.StdEncoding.EncodeToString(aead.Seal(nonce, nonce, []byte(plain), nil))
}

// An install of 0.x (v1 secrets) starts with the same key: everything is
// resealed as v2, keeps working, and a v1 value put back later is refused.
func TestResealSecretsMigratesV1Install(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	k := secrets.KeysFrom("an-install-of-version-zero-key-0001")
	hub, _ := json.Marshal(sealV1(k.Legacy, strings.Repeat("s", 32)))
	st.DB.Exec(`INSERT INTO kv(key,value) VALUES(?,?)`, fleet.KeyKV, string(hub))
	all := settings.Defaults("")
	all.Notifications.Ntfy.Token = sealV1(k.Legacy, "tk_ntfy")
	all.Updates.Git.Token = sealV1(k.Legacy, "tk_git")
	st.PutJSON(ctx, "settings", all)

	box, _ := secrets.New(k)
	set, err := settings.Load(ctx, st, box, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := resealSecrets(ctx, st, box, set, false, log); err != nil {
		t.Fatal(err)
	}
	got := set.Get()
	if set.Reveal(settings.FieldNtfyToken, got.Notifications.Ntfy.Token) != "tk_ntfy" || secrets.IsLegacy(got.Notifications.Ntfy.Token) {
		t.Fatalf("ntfy token: %q", got.Notifications.Ntfy.Token)
	}
	s, _ := hubKey(ctx, st.DB)
	if secrets.IsLegacy(s) {
		t.Fatal("hub key not resealed")
	}

	// Next start: someone puts a v1 value (an old git token) in the ntfy field.
	set.Update(ctx, func(a *settings.All) error { a.Notifications.Ntfy.Token = sealV1(k.Legacy, "tk_git"); return nil })
	box2, _ := secrets.New(k)
	set2, _ := settings.Load(ctx, st, box2, "")
	if err := resealSecrets(ctx, st, box2, set2, false, log); err != nil {
		t.Fatal(err)
	}
	if v := set2.Reveal(settings.FieldNtfyToken, set2.Get().Notifications.Ntfy.Token); v != "" {
		t.Fatalf("a v1 value opened after the migration: %q", v)
	}
}

// S31: a wrong key does not start.
func TestResealSecretsRefusesWrongKey(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	right, _ := secrets.New(secrets.KeysFrom("the-right-key-of-this-install-00001"))
	s, _ := right.Seal(fleet.KeyField, strings.Repeat("s", 32))
	b, _ := json.Marshal(s)
	st.DB.Exec(`INSERT INTO kv(key,value) VALUES(?,?)`, fleet.KeyKV, string(b))
	wrong, _ := secrets.New(secrets.KeysFrom("a-wrong-key-typed-by-mistake-000002"))
	set, _ := settings.Load(ctx, st, wrong, "")
	if err := resealSecrets(ctx, st, wrong, set, false, log); !errors.Is(err, fleet.ErrWrongKey) {
		t.Fatalf("wrong key: %v", err)
	}
	// Changing keys: the old one as previous reseals, and the new one starts.
	next, _ := secrets.New(secrets.KeysFrom("a-wrong-key-typed-by-mistake-000002"), secrets.KeysFrom("the-right-key-of-this-install-00001"))
	set, _ = settings.Load(ctx, st, next, "")
	if err := resealSecrets(ctx, st, next, set, false, log); err != nil {
		t.Fatalf("rotation: %v", err)
	}
	if err := checkHubKey(ctx, st.DB, wrong); err != nil {
		t.Fatalf("after rotation the new key opens the hub key: %v", err)
	}
}
