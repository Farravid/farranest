package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"hash"
	"net/url"
	"strings"
	"time"
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func NewTOTPSecret() string {
	b := make([]byte, 20)
	rand.Read(b)
	return b32.EncodeToString(b)
}

// TOTPCode implements RFC 6238 for any hash, step and digit count.
func TOTPCode(secret []byte, t time.Time, step int64, digits int, h func() hash.Hash) string {
	counter := uint64(t.Unix() / step)
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	mac := hmac.New(h, secret)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	bin := (uint32(sum[off])&0x7f)<<24 | uint32(sum[off+1])<<16 | uint32(sum[off+2])<<8 | uint32(sum[off+3])
	mod := uint32(1)
	for i := 0; i < digits; i++ {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", digits, bin%mod)
}

// ValidateTOTP accepts the current 30 s code and one step either side.
func ValidateTOTP(secretB32, code string, now time.Time) bool {
	_, ok := TOTPStep(secretB32, code, now)
	return ok
}

// TOTPStep is ValidateTOTP that also says which 30 s step the code belongs
// to, so a login can refuse a step it has already accepted (no replay).
func TOTPStep(secretB32, code string, now time.Time) (int64, bool) {
	secret, err := b32.DecodeString(strings.ToUpper(strings.TrimSpace(secretB32)))
	if err != nil {
		return 0, false
	}
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if len(code) != 6 {
		return 0, false
	}
	for _, d := range []time.Duration{0, -30 * time.Second, 30 * time.Second} {
		at := now.Add(d)
		if hmac.Equal([]byte(TOTPCode(secret, at, 30, 6, sha1.New)), []byte(code)) {
			return at.Unix() / 30, true
		}
	}
	return 0, false
}

func TOTPURI(secret, username string) string {
	v := url.Values{"secret": {secret}, "issuer": {"Farranest"}, "algorithm": {"SHA1"}, "digits": {"6"}, "period": {"30"}}
	return "otpauth://totp/" + url.PathEscape("Farranest:"+username) + "?" + v.Encode()
}
