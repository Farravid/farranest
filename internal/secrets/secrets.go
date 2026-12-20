// Package secrets encrypts values at rest (tokens, API keys) with AES-256-GCM.
//
// A value is sealed for one field: the field name is the GCM additional data,
// so a value copied into another field of the database does not open there.
//
// Formats:
//   - "v2:" (current): key from Keys.Seal (argon2id over FARRANEST_SECRET_KEY),
//     the field name as additional data.
//   - "v1:" (Farranest 0.x): key from Keys.Legacy (one SHA-256), no
//     additional data, so it could be moved to any field.
//
// A Box opens v1 values and values of the previous key
// (FARRANEST_SECRET_KEY_PREVIOUS) only until the hub has resealed everything
// with the current key at start; then CloseFallbacks leaves only v2 with the
// current key.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"sync/atomic"

	"golang.org/x/crypto/argon2"
)

// Keys are what one FARRANEST_SECRET_KEY gives.
type Keys struct {
	Seal   [32]byte // v2
	Legacy [32]byte // v1 only
}

// KeysFrom derives the keys of a FARRANEST_SECRET_KEY. Seal goes through
// argon2id, so a copy of the database does not let anyone try weak keys fast.
// The salt is fixed: there is nowhere else to keep one before the database is
// open, and what protects a weak key is the cost of each guess.
func KeysFrom(passphrase string) Keys {
	var k Keys
	copy(k.Seal[:], argon2.IDKey([]byte(passphrase), []byte("farranest/secrets/v2"), 3, 64*1024, 2, 32))
	k.Legacy = sha256.Sum256([]byte(passphrase))
	return k
}

// MAC is the HMAC key of short-lived tokens (scoped tokens, the trusted
// header's CSRF), derived from the argon2id key so it inherits its cost.
func (k Keys) MAC() [32]byte {
	m := hmac.New(sha256.New, k.Seal[:])
	m.Write([]byte("farranest/mac/v1"))
	var out [32]byte
	copy(out[:], m.Sum(nil))
	return out
}

// RandomKeys are for the demo, which keeps nothing between runs.
func RandomKeys() (Keys, error) {
	var k Keys
	if _, err := rand.Read(k.Seal[:]); err != nil {
		return k, err
	}
	_, err := rand.Read(k.Legacy[:])
	return k, err
}

// Box seals and opens values; it is safe for concurrent use.
type Box struct {
	cur    cipher.AEAD
	legacy cipher.AEAD // v1 with the current key: only to check a copy's key
	// fallbacks open values not yet resealed: v1 (current and previous key)
	// and v2 of the previous key. Nil once closed.
	fallbacks atomic.Pointer[[]fallback]
}

type fallback struct {
	aead cipher.AEAD
	v1   bool
}

func gcm(key [32]byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// New builds a box that seals with cur. Until CloseFallbacks it also opens
// v1 values of cur and of previous, and v2 values of previous.
func New(cur Keys, previous ...Keys) (*Box, error) {
	b := &Box{}
	var err error
	if b.cur, err = gcm(cur.Seal); err != nil {
		return nil, err
	}
	if b.legacy, err = gcm(cur.Legacy); err != nil {
		return nil, err
	}
	fb := []fallback{{b.legacy, true}}
	for _, p := range previous {
		s, err := gcm(p.Seal)
		if err != nil {
			return nil, err
		}
		l, err := gcm(p.Legacy)
		if err != nil {
			return nil, err
		}
		fb = append(fb, fallback{s, false}, fallback{l, true})
	}
	b.fallbacks.Store(&fb)
	return b, nil
}

// CloseFallbacks stops opening v1 values and values of the previous key.
// Call it once everything stored has been resealed.
func (b *Box) CloseFallbacks() { b.fallbacks.Store(nil) }

// DropV1 stops opening v1 values: a database already resealed has none, and
// one put back in it could be moved to any field.
func (b *Box) DropV1() {
	fb := b.fallbacks.Load()
	if fb == nil {
		return
	}
	var keep []fallback
	for _, f := range *fb {
		if !f.v1 {
			keep = append(keep, f)
		}
	}
	b.fallbacks.Store(&keep)
}

const (
	v1 = "v1:"
	v2 = "v2:"
)

// IsLegacy says whether sealed is in the v1 format.
func IsLegacy(sealed string) bool { return strings.HasPrefix(sealed, v1) }

var errFormat = errors.New("secrets: unknown format")

// Seal returns "" for an empty value so "not set" stays distinguishable.
func (b *Box) Seal(field, plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	nonce := make([]byte, b.cur.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	out := b.cur.Seal(nonce, nonce, []byte(plain), []byte(field))
	return v2 + base64.StdEncoding.EncodeToString(out), nil
}

func split(sealed string) (raw []byte, isV1 bool, err error) {
	switch {
	case strings.HasPrefix(sealed, v2):
	case strings.HasPrefix(sealed, v1):
		isV1 = true
	default:
		return nil, false, errFormat
	}
	raw, err = base64.StdEncoding.DecodeString(sealed[len(v2):])
	return raw, isV1, err
}

func open(aead cipher.AEAD, raw, ad []byte) (string, bool) {
	n := aead.NonceSize()
	if len(raw) < n {
		return "", false
	}
	p, err := aead.Open(nil, raw[:n], raw[n:], ad)
	return string(p), err == nil
}

var errOpen = errors.New("secrets: cannot decrypt (wrong FARRANEST_SECRET_KEY?)")

// Open opens a value sealed for field.
func (b *Box) Open(field, sealed string) (string, error) {
	p, _, err := b.open(field, sealed)
	return p, err
}

// open also says whether the value is current (v2, current key).
func (b *Box) open(field, sealed string) (string, bool, error) {
	if sealed == "" {
		return "", true, nil
	}
	raw, isV1, err := split(sealed)
	if err != nil {
		return "", false, err
	}
	if !isV1 {
		if p, ok := open(b.cur, raw, []byte(field)); ok {
			return p, true, nil
		}
	}
	if fb := b.fallbacks.Load(); fb != nil {
		for _, f := range *fb {
			if f.v1 != isV1 {
				continue
			}
			var ad []byte
			if !f.v1 {
				ad = []byte(field)
			}
			if p, ok := open(f.aead, raw, ad); ok {
				return p, false, nil
			}
		}
	}
	return "", false, errOpen
}

// Reseal returns sealed rewritten as v2 with the current key when it is not
// already; changed says whether it was.
func (b *Box) Reseal(field, sealed string) (out string, changed bool, err error) {
	plain, current, err := b.open(field, sealed)
	if err != nil || current {
		return sealed, false, err
	}
	out, err = b.Seal(field, plain)
	return out, err == nil, err
}

// HasKey says whether sealed was made with the current key, in either format,
// even after CloseFallbacks. It checks the key of a self-backup, whose probe
// may come from an older version.
func (b *Box) HasKey(field, sealed string) bool {
	raw, isV1, err := split(sealed)
	if err != nil {
		return false
	}
	if isV1 {
		_, ok := open(b.legacy, raw, nil)
		return ok
	}
	_, ok := open(b.cur, raw, []byte(field))
	return ok
}
