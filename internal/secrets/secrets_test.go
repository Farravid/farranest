package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"testing"
)

func box(t *testing.T, pass string) *Box {
	t.Helper()
	b, err := New(KeysFrom(pass))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// sealV1 writes a value the way Farranest 0.x did: SHA-256 key, no AAD.
func sealV1(t *testing.T, pass, plain string) string {
	t.Helper()
	k := KeysFrom(pass).Legacy
	block, _ := aes.NewCipher(k[:])
	aead, _ := cipher.NewGCM(block)
	nonce := make([]byte, aead.NonceSize())
	rand.Read(nonce)
	return "v1:" + base64.StdEncoding.EncodeToString(aead.Seal(nonce, nonce, []byte(plain), nil))
}

func TestRoundTrip(t *testing.T) {
	b := box(t, "a-long-random-key-for-the-tests-0001")
	s, err := b.Seal("ntfy.token", "tk_secret")
	if err != nil || s == "" || s == "tk_secret" || s[:3] != "v2:" {
		t.Fatalf("seal: %q %v", s, err)
	}
	p, err := b.Open("ntfy.token", s)
	if err != nil || p != "tk_secret" {
		t.Fatalf("open: %q %v", p, err)
	}
	if e, _ := b.Seal("ntfy.token", ""); e != "" {
		t.Fatal("empty value must stay empty")
	}
	if _, err := box(t, "another-long-random-key-for-tests-02").Open("ntfy.token", s); err == nil {
		t.Fatal("wrong key must fail")
	}
}

// S30: a value copied from one field into another must not open there.
func TestOpenRejectsSecretMovedToOtherField(t *testing.T) {
	b := box(t, "a-long-random-key-for-the-tests-0001")
	git, _ := b.Seal("updates.git.token", "git_token")
	if p, err := b.Open("notifications.ntfy.token", git); err == nil {
		t.Fatalf("the git token opened as the ntfy token: %q", p)
	}
}

func TestOpensAndResealsV1(t *testing.T) {
	const pass = "a-long-random-key-for-the-tests-0001"
	b := box(t, pass)
	old := sealV1(t, pass, "tk_old")
	if p, err := b.Open("notifications.ntfy.token", old); err != nil || p != "tk_old" {
		t.Fatalf("v1 open: %q %v", p, err)
	}
	if !IsLegacy(old) {
		t.Fatal("v1 not detected")
	}
	nv, changed, err := b.Reseal("notifications.ntfy.token", old)
	if err != nil || !changed || nv[:3] != "v2:" {
		t.Fatalf("reseal: %q %v %v", nv, changed, err)
	}
	if p, _ := b.Open("notifications.ntfy.token", nv); p != "tk_old" {
		t.Fatalf("resealed value: %q", p)
	}
	if same, changed, _ := b.Reseal("notifications.ntfy.token", nv); changed || same != nv {
		t.Fatal("a v2 value must stay as it is")
	}
	b.CloseFallbacks()
	if _, err := b.Open("notifications.ntfy.token", old); err == nil {
		t.Fatal("v1 must not open once closed")
	}
}

// S31: the sealing key is not a plain hash of the passphrase.
func TestKeyIsNotPlainSHA256(t *testing.T) {
	if k := KeysFrom("x"); k.Seal == k.Legacy {
		t.Fatal("the sealing key must not be one SHA-256")
	}
	if KeysFrom("x") != KeysFrom("x") || KeysFrom("x").Seal == KeysFrom("y").Seal {
		t.Fatal("Key must be deterministic and depend on the passphrase")
	}
}

// Changing FARRANEST_SECRET_KEY: values of the previous key open until
// resealed, then only the new key's.
func TestPreviousKeyReseal(t *testing.T) {
	oldPass, newPass := "the-old-key-of-this-install-000001", "the-new-key-of-this-install-000002"
	old := box(t, oldPass)
	sealed, _ := old.Seal("f", "tk")
	v1 := sealV1(t, oldPass, "tk1")
	b, _ := New(KeysFrom(newPass), KeysFrom(oldPass))
	out, changed, err := b.Reseal("f", sealed)
	if err != nil || !changed {
		t.Fatalf("reseal previous key: %v %v", changed, err)
	}
	out1, changed, err := b.Reseal("f", v1)
	if err != nil || !changed {
		t.Fatalf("reseal previous v1: %v %v", changed, err)
	}
	b.CloseFallbacks()
	if _, err := b.Open("f", sealed); err == nil {
		t.Fatal("the previous key must not open once closed")
	}
	if p, _ := b.Open("f", out); p != "tk" {
		t.Fatal("resealed value lost")
	}
	if p, _ := b.Open("f", out1); p != "tk1" {
		t.Fatal("resealed v1 value lost")
	}
}

func TestDropV1KeepsPrevious(t *testing.T) {
	oldPass, newPass := "the-old-key-of-this-install-000001", "the-new-key-of-this-install-000002"
	sealed, _ := box(t, oldPass).Seal("f", "tk")
	b, _ := New(KeysFrom(newPass), KeysFrom(oldPass))
	b.DropV1()
	if _, err := b.Open("f", sealV1(t, newPass, "x")); err == nil {
		t.Fatal("v1 must not open after DropV1")
	}
	if p, err := b.Open("f", sealed); err != nil || p != "tk" {
		t.Fatal("the previous key's v2 must still open")
	}
}

// A self-backup made by 0.x carries a v1 probe: its key is still recognised.
func TestHasKeyAcceptsV1Probe(t *testing.T) {
	const pass = "a-long-random-key-for-the-tests-0001"
	b := box(t, pass)
	b.CloseFallbacks()
	if !b.HasKey("backup.keycheck", sealV1(t, pass, "farranest-backup")) {
		t.Fatal("a v1 probe of the same key must pass")
	}
	if b.HasKey("backup.keycheck", sealV1(t, "another-long-random-key-for-tests-02", "farranest-backup")) {
		t.Fatal("a v1 probe of another key must fail")
	}
}

// The HMAC key of short-lived tokens comes from the argon2id key, not from
// the one-SHA-256 legacy key.
func TestMACFromArgon2Key(t *testing.T) {
	k := KeysFrom("a-long-random-key-for-the-tests-0001")
	if k.MAC() == k.Legacy || k.MAC() == k.Seal {
		t.Fatal("MAC must be its own key")
	}
	other := k
	other.Legacy = [32]byte{9}
	if other.MAC() != k.MAC() {
		t.Fatal("MAC must not depend on the legacy key")
	}
	other.Seal = [32]byte{9}
	if other.MAC() == k.MAC() {
		t.Fatal("MAC must depend on the argon2id key")
	}
}
