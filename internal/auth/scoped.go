package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ErrBadToken: the token is missing, altered, expired or its session is gone.
var ErrBadToken = errors.New("token no válido")

// ScopedToken is a short-lived token for one narrow use (purpose), bound to
// the person and, when they came with a session, to that session: it stops
// working when the session ends. It lets a sandboxed page (an iframe with an
// opaque origin that cannot send the SameSite=Strict cookie) fetch what it
// needs from a URL that carries the token, and nothing else. Stateless:
// payload «v1|uid|sid|exp» and an HMAC over purpose and payload.
func (m *Manager) ScopedToken(purpose string, uid, sid int64, ttl time.Duration) (string, time.Time) {
	exp := time.Now().Add(ttl)
	payload := fmt.Sprintf("v1|%d|%d|%d", uid, sid, exp.Unix())
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + m.scopedMAC(purpose, payload), exp
}

func (m *Manager) scopedMAC(purpose, payload string) string {
	mac := hmac.New(sha256.New, m.key[:])
	mac.Write([]byte("scoped|" + purpose + "|" + payload))
	return hex.EncodeToString(mac.Sum(nil))
}

// CheckScopedToken verifies a token made for purpose and returns whom it was
// made for. A token with a session needs that session to still be alive.
func (m *Manager) CheckScopedToken(ctx context.Context, purpose, token string) (uid int64, err error) {
	enc, sum, ok := strings.Cut(token, ".")
	if !ok {
		return 0, ErrBadToken
	}
	raw, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		return 0, ErrBadToken
	}
	payload := string(raw)
	if !hmac.Equal([]byte(sum), []byte(m.scopedMAC(purpose, payload))) {
		return 0, ErrBadToken
	}
	f := strings.Split(payload, "|")
	if len(f) != 4 || f[0] != "v1" {
		return 0, ErrBadToken
	}
	uid, _ = strconv.ParseInt(f[1], 10, 64)
	sid, _ := strconv.ParseInt(f[2], 10, 64)
	exp, _ := strconv.ParseInt(f[3], 10, 64)
	if time.Now().Unix() > exp {
		return 0, ErrBadToken
	}
	if sid > 0 {
		var n int
		if m.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE id=? AND user_id=? AND expires_at>?`, sid, uid, time.Now().UnixMilli()).Scan(&n) != nil || n == 0 {
			return 0, ErrBadToken
		}
	}
	return uid, nil
}
