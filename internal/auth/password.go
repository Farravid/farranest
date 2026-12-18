// Package auth handles accounts, sessions, CSRF, TOTP, login throttling and
// the optional OIDC / trusted-header sign-in.
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"

	"golang.org/x/crypto/argon2"
)

// argon2id parameters (RFC 9106 second recommendation scaled for a homelab box).
const (
	argonTime    = 3
	argonMemory  = 64 * 1024 // KiB
	argonThreads = 2
	argonKeyLen  = 32
)

// One hash at a time keeps a burst of logins from multiplying the 64 MiB cost.
var hashSlot = make(chan struct{}, 1)

func HashPassword(pw string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	hashSlot <- struct{}{}
	key := argon2.IDKey([]byte(pw), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	<-hashSlot
	enc := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads, enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

func VerifyPassword(pw, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var m, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil {
		return false
	}
	enc := base64.RawStdEncoding
	salt, err1 := enc.DecodeString(parts[4])
	want, err2 := enc.DecodeString(parts[5])
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false
	}
	hashSlot <- struct{}{}
	got := argon2.IDKey([]byte(pw), salt, t, m, p, uint32(len(want)))
	<-hashSlot
	return subtle.ConstantTimeCompare(got, want) == 1
}

// dummyHash makes a login for a missing user cost the same as a real one.
var dummyHash = sync.OnceValue(func() string { h, _ := HashPassword("farranest-timing-equaliser"); return h })

var ErrWeakPassword = errors.New("weak_password")

// CheckPasswordPolicy asks for length rather than character classes (NIST 800-63B).
func CheckPasswordPolicy(pw, username string) error {
	if len([]rune(pw)) < 10 || strings.EqualFold(pw, username) {
		return ErrWeakPassword
	}
	return nil
}
