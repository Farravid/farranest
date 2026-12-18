package auth

import (
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"hash"
	"strconv"
	"testing"
	"time"
)

func TestArgon2Verify(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyPassword("correct horse battery", h) || VerifyPassword("wrong", h) || VerifyPassword("x", "garbage") {
		t.Fatal("argon2id verification")
	}
}

// RFC 6238 appendix B test vectors (8 digits).
func TestTOTPVectors(t *testing.T) {
	cases := []struct {
		unix int64
		h    func() hash.Hash
		key  string
		want string
	}{
		{59, sha1.New, "12345678901234567890", "94287082"},
		{1111111109, sha1.New, "12345678901234567890", "07081804"},
		{1234567890, sha1.New, "12345678901234567890", "89005924"},
		{20000000000, sha1.New, "12345678901234567890", "65353130"},
		{59, sha256.New, "12345678901234567890123456789012", "46119246"},
		{59, sha512.New, "1234567890123456789012345678901234567890123456789012345678901234", "90693936"},
	}
	for _, c := range cases {
		if got := TOTPCode([]byte(c.key), time.Unix(c.unix, 0), 30, 8, c.h); got != c.want {
			t.Errorf("T=%d: got %s want %s", c.unix, got, c.want)
		}
	}
}

func TestValidateTOTPWindow(t *testing.T) {
	secret := NewTOTPSecret()
	raw, _ := b32.DecodeString(secret)
	now := time.Unix(1_800_000_000, 0)
	code := TOTPCode(raw, now.Add(-30*time.Second), 30, 6, sha1.New)
	if !ValidateTOTP(secret, code, now) {
		t.Fatal("previous step must be accepted")
	}
	if ValidateTOTP(secret, TOTPCode(raw, now.Add(-2*time.Minute), 30, 6, sha1.New), now) {
		t.Fatal("old code accepted")
	}
}

func TestLimiterLocksAndDoubles(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewLimiter()
	l.Now = func() time.Time { return now }
	for i := 0; i < 4; i++ {
		l.Fail("u:a")
	}
	if ok, _ := l.Check("u:a"); !ok {
		t.Fatal("locked too early")
	}
	l.Fail("u:a")
	ok, wait := l.Check("u:a")
	if ok || wait != time.Minute {
		t.Fatalf("first lock: ok=%v wait=%v", ok, wait)
	}
	now = now.Add(2 * time.Minute)
	for i := 0; i < 5; i++ {
		l.Fail("u:a")
	}
	if _, wait := l.Check("u:a"); wait != 2*time.Minute {
		t.Fatalf("second lock should double: %v", wait)
	}
	l.Success("u:a")
	if ok, _ := l.Check("u:a"); !ok {
		t.Fatal("success must clear")
	}
}

func TestPasswordPolicy(t *testing.T) {
	if CheckPasswordPolicy("short", "a") == nil || CheckPasswordPolicy("administrador", "administrador") == nil || CheckPasswordPolicy("una frase larga", "admin") != nil {
		t.Fatal("policy")
	}
}

// Keys that failed once and never came back are dropped once their window is
// over, so a spray of names can't grow the limiter without bound.
func TestLimiterPrunesStaleKeys(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewLimiter()
	l.Now = func() time.Time { return now }
	for i := range 10001 {
		l.Fail("u:" + strconv.Itoa(i))
	}
	now = now.Add(l.Window + time.Second)
	l.Fail("u:other")
	if n := len(l.m); n != 1 {
		t.Fatalf("stale keys kept: %d", n)
	}
}
