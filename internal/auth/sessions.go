package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/farravid/farranest/internal/secrets"
)

type User struct {
	ID       int64    `json:"id"`
	Username string   `json:"username"`
	Role     string   `json:"role"`
	TOTP     bool     `json:"totp"`
	Language string   `json:"language"`
	Theme    string   `json:"theme"`
	Scopes   []string `json:"scopes"`
}

func (u *User) Has(scope string) bool { return u != nil && slices.Contains(u.Scopes, scope) }
func (u *User) Admin() bool           { return u.Has(ScopeAdmin) }

type SessionInfo struct {
	ID        int64     `json:"id"`
	CreatedAt time.Time `json:"createdAt"`
	LastSeen  time.Time `json:"lastSeen"`
	IP        string    `json:"ip"`
	UserAgent string    `json:"userAgent"`
	Current   bool      `json:"current"`
}

// Manager owns users and sessions.
type Manager struct {
	DB      *sql.DB
	Box     *secrets.Box
	Secure  bool
	Limiter *Limiter
	// settling makes the look at the limiter and its update one step. It is
	// never held while hashing or querying.
	settling sync.Mutex
	key      [32]byte // HMAC key for stateless CSRF tokens (trusted-header sign-in)
	TTL      time.Duration
	Idle     time.Duration
}

func NewManager(db *sql.DB, box *secrets.Box, secure bool, key [32]byte) *Manager {
	return &Manager{DB: db, Box: box, Secure: secure, Limiter: NewLimiter(), key: key, TTL: 30 * 24 * time.Hour, Idle: 7 * 24 * time.Hour}
}

func (m *Manager) CookieName() string {
	if m.Secure {
		return "__Host-farranest_session" // __Host- forces Secure, Path=/ and no Domain
	}
	return "farranest_session"
}

var ErrNoSession = errors.New("no session")

func randToken(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashToken(tok string) []byte {
	h := sha256.Sum256([]byte(tok))
	return h[:]
}

func (m *Manager) UserCount(ctx context.Context) (int, error) {
	var n int
	err := m.DB.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&n)
	return n, err
}

const userCols = `id, username, role, totp_enabled, language, theme, scopes`

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	var scopes string
	if err := row.Scan(&u.ID, &u.Username, &u.Role, &u.TOTP, &u.Language, &u.Theme, &scopes); err != nil {
		return nil, err
	}
	u.Scopes = decodeScopes(scopes)
	return &u, nil
}

func (m *Manager) UserByID(ctx context.Context, id int64) (*User, error) {
	return scanUser(m.DB.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id=?`, id))
}

func (m *Manager) UserByName(ctx context.Context, name string) (*User, error) {
	return scanUser(m.DB.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE username=?`, name))
}

func (m *Manager) Users(ctx context.Context) ([]User, error) {
	rows, err := m.DB.QueryContext(ctx, `SELECT `+userCols+` FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

var ErrSetupDone = errors.New("setup_done")

// CreateFirstAdmin creates the administrator only while no user exists.
func (m *Manager) CreateFirstAdmin(ctx context.Context, username, password, lang string) (*User, error) {
	if !ActorSafeName(username) {
		return nil, ErrUsername
	}
	if err := CheckPasswordPolicy(password, username); err != nil {
		return nil, err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return nil, err
	}
	tx, err := m.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&n); err != nil {
		return nil, err
	}
	if n > 0 {
		return nil, ErrSetupDone
	}
	if lang != "en" {
		lang = "es"
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO users(username,password_hash,role,language,scopes,created_at) VALUES(?,?,?,?,?,?)`, username, hash, "admin", lang, encodeScopes(RoleScopes("admin")), time.Now().UnixMilli())
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return m.UserByID(ctx, id)
}

// CreateUser adds a user (admin action). Password may be empty for OIDC/proxy users.
// scopes nil applies the role preset; an explicit list is validated with NormalizeScopes.
func (m *Manager) CreateUser(ctx context.Context, username, password, role string, scopes []string, allowBoth bool) (*User, error) {
	if !ActorSafeName(username) {
		return nil, ErrUsername
	}
	if scopes == nil {
		if role != "admin" && role != "viewer" {
			return nil, errors.New("invalid_role")
		}
		scopes = RoleScopes(role)
	} else {
		var err error
		if scopes, err = NormalizeScopes(scopes, allowBoth); err != nil {
			return nil, err
		}
		role = "viewer"
		if slices.Contains(scopes, ScopeAdmin) {
			role = "admin"
		}
	}
	hash := ""
	if password != "" {
		if err := CheckPasswordPolicy(password, username); err != nil {
			return nil, err
		}
		var err error
		if hash, err = HashPassword(password); err != nil {
			return nil, err
		}
	}
	res, err := m.DB.ExecContext(ctx, `INSERT INTO users(username,password_hash,role,scopes,created_at) VALUES(?,?,?,?,?)`, username, hash, role, encodeScopes(scopes), time.Now().UnixMilli())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, errors.New("username_taken")
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	return m.UserByID(ctx, id)
}

var (
	ErrInvalidCredentials = errors.New("invalid_credentials")
	ErrTOTPRequired       = errors.New("totp_required")
	ErrExternalNameTaken  = errors.New("external_name_taken")
	ErrExternalAccount    = errors.New("external_account")
	ErrExternalName       = errors.New("external_name_invalid")
	ErrExternalNoAccount  = errors.New("external_no_account")
)

type RateLimitError struct{ RetryAfter time.Duration }

func (e *RateLimitError) Error() string { return "rate_limited" }

// Authenticate checks a password (and TOTP when enabled), throttling per user and IP.
//
// The per-user lock is skipped from an IP where this user has signed in
// before (an open session from it, or a login since the hub started):
// someone else on the LAN failing on purpose must not lock the admin out of
// their own computer during an incident. The per-IP lock still applies.
func (m *Manager) Authenticate(ctx context.Context, username, password, totp, ip string) (*User, error) {
	keys := []string{"ip:" + ip}
	if !m.knownIP(ctx, username, ip) {
		keys = append(keys, "u:"+strings.ToLower(username))
	}
	if err := m.locked(keys); err != nil {
		return nil, err
	}
	var id int64
	var hash, secret string
	var totpOn bool
	err := m.DB.QueryRowContext(ctx, `SELECT id,password_hash,totp_secret,totp_enabled FROM users WHERE username=?`, username).Scan(&id, &hash, &secret, &totpOn)
	if errors.Is(err, sql.ErrNoRows) || hash == "" {
		VerifyPassword(password, dummyHash())
		return nil, m.settle(keys, ErrInvalidCredentials)
	}
	if err != nil {
		return nil, err
	}
	if !VerifyPassword(password, hash) {
		return nil, m.settle(keys, ErrInvalidCredentials)
	}
	if totpOn {
		if totp == "" {
			return nil, m.settle(keys, ErrTOTPRequired)
		}
		plain, err := m.Box.Open(TOTPField, secret)
		step, ok := TOTPStep(plain, totp, time.Now())
		if err == nil && ok {
			// Claim the step: a code seen over a shoulder or replayed by a
			// proxy is no good once used, even inside its ±30 s window.
			res, err := m.DB.ExecContext(ctx, `UPDATE users SET totp_last_step=? WHERE id=? AND totp_last_step<?`, step, id, step)
			if err != nil {
				return nil, err
			}
			n, _ := res.RowsAffected()
			ok = n == 1
		}
		if err != nil || !ok {
			return nil, m.settle(keys, ErrInvalidCredentials)
		}
	}
	if err := m.settle(keys, nil); err != nil {
		return nil, err
	}
	m.Limiter.Remember(strings.ToLower(username) + "|" + ip)
	return m.UserByID(ctx, id)
}

// locked is the refusal while one of the keys is locked.
func (m *Manager) locked(keys []string) error {
	for _, k := range keys {
		if ok, wait := m.Limiter.Check(k); !ok {
			return &RateLimitError{RetryAfter: wait}
		}
	}
	return nil
}

// settle records how an attempt ended and returns that outcome. Attempts sent
// at once all pass the first look at the limiter, so it looks again here, in
// one step with the record: one that finds a key locked by then is refused
// without saying whether it was right.
func (m *Manager) settle(keys []string, outcome error) error {
	m.settling.Lock()
	defer m.settling.Unlock()
	if err := m.locked(keys); err != nil {
		return err
	}
	for _, k := range keys {
		switch outcome {
		case nil:
			m.Limiter.Success(k)
		case ErrInvalidCredentials:
			m.Limiter.Fail(k)
		}
	}
	return outcome
}

func (m *Manager) setCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: m.CookieName(), Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true, Secure: m.Secure, SameSite: http.SameSiteStrictMode})
}

// knownIP says whether username has signed in from ip: a session of theirs
// from it, or a login remembered since the hub started.
func (m *Manager) knownIP(ctx context.Context, username, ip string) bool {
	if ip == "" {
		return false
	}
	if m.Limiter.Remembered(strings.ToLower(username) + "|" + ip) {
		return true
	}
	var one int
	err := m.DB.QueryRowContext(ctx, `SELECT 1 FROM sessions s JOIN users u ON u.id=s.user_id WHERE u.username=? AND s.ip=? LIMIT 1`, username, ip).Scan(&one)
	return err == nil
}

// Create starts a session and returns its CSRF token.
func (m *Manager) Create(ctx context.Context, w http.ResponseWriter, userID int64, ip, ua string) (string, error) {
	tok, csrf := randToken(32), randToken(24)
	now := time.Now()
	if len(ua) > 200 {
		ua = ua[:200]
	}
	_, err := m.DB.ExecContext(ctx, `INSERT INTO sessions(token_hash,user_id,csrf,created_at,last_seen,expires_at,ip,user_agent) VALUES(?,?,?,?,?,?,?,?)`,
		hashToken(tok), userID, csrf, now.UnixMilli(), now.UnixMilli(), now.Add(m.TTL).UnixMilli(), ip, ua)
	if err != nil {
		return "", err
	}
	m.setCookie(w, tok, int(m.TTL.Seconds()))
	m.DB.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at<? OR last_seen<?`, now.UnixMilli(), now.Add(-m.Idle).UnixMilli())
	return csrf, nil
}

type Session struct {
	ID   int64
	CSRF string
	User *User
}

func (m *Manager) Lookup(ctx context.Context, r *http.Request) (*Session, error) {
	c, err := r.Cookie(m.CookieName())
	if err != nil || c.Value == "" {
		return nil, ErrNoSession
	}
	var s Session
	var uid, exp, last int64
	err = m.DB.QueryRowContext(ctx, `SELECT id,user_id,csrf,expires_at,last_seen FROM sessions WHERE token_hash=?`, hashToken(c.Value)).Scan(&s.ID, &uid, &s.CSRF, &exp, &last)
	if err != nil {
		return nil, ErrNoSession
	}
	now := time.Now()
	if now.UnixMilli() > exp || now.Sub(time.UnixMilli(last)) > m.Idle {
		m.DB.ExecContext(ctx, `DELETE FROM sessions WHERE id=?`, s.ID)
		return nil, ErrNoSession
	}
	if now.Sub(time.UnixMilli(last)) > time.Minute {
		m.DB.ExecContext(ctx, `UPDATE sessions SET last_seen=? WHERE id=?`, now.UnixMilli(), s.ID)
	}
	if s.User, err = m.UserByID(ctx, uid); err != nil {
		return nil, ErrNoSession
	}
	return &s, nil
}

// SessionLive says whether a session is still open.
func (m *Manager) SessionLive(ctx context.Context, id int64) bool {
	now := time.Now()
	var n int
	m.DB.QueryRowContext(ctx, `SELECT count(*) FROM sessions WHERE id=? AND expires_at>=? AND last_seen>=?`, id, now.UnixMilli(), now.Add(-m.Idle).UnixMilli()).Scan(&n)
	return n > 0
}

func (m *Manager) Destroy(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(m.CookieName()); err == nil {
		m.DB.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash=?`, hashToken(c.Value))
	}
	m.setCookie(w, "", -1)
}

func (m *Manager) Sessions(ctx context.Context, userID, current int64) ([]SessionInfo, error) {
	rows, err := m.DB.QueryContext(ctx, `SELECT id,created_at,last_seen,ip,user_agent FROM sessions WHERE user_id=? ORDER BY last_seen DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SessionInfo{}
	for rows.Next() {
		var s SessionInfo
		var c, l int64
		if err := rows.Scan(&s.ID, &c, &l, &s.IP, &s.UserAgent); err != nil {
			return nil, err
		}
		s.CreatedAt, s.LastSeen, s.Current = time.UnixMilli(c), time.UnixMilli(l), s.ID == current
		out = append(out, s)
	}
	return out, rows.Err()
}

func (m *Manager) RevokeSession(ctx context.Context, userID, id int64) error {
	_, err := m.DB.ExecContext(ctx, `DELETE FROM sessions WHERE id=? AND user_id=?`, id, userID)
	return err
}

// ProxyCSRF derives a CSRF token for a trusted-header user (no server session).
func (m *Manager) ProxyCSRF(username string) string {
	mac := hmac.New(sha256.New, m.key[:])
	mac.Write([]byte("proxy-csrf:" + username))
	return hex.EncodeToString(mac.Sum(nil))
}

// verifyInSession checks the password asked again inside a session (change
// password, turn TOTP off) under the same limits as a login. The key is its
// own, not the login's "u:": a stolen session guessing here must not lock the
// person out of signing in.
func (m *Manager) verifyInSession(userID int64, password, hash string) error {
	key := "session:" + strconv.FormatInt(userID, 10)
	keys := []string{key}
	if err := m.locked(keys); err != nil {
		return err
	}
	if !VerifyPassword(password, hash) {
		return m.settle(keys, ErrInvalidCredentials)
	}
	return m.settle(keys, nil)
}

// ChangePassword verifies the current password and revokes other sessions.
// An account without a password signs in through the IdP or the proxy: a
// password set from that session would outlive its removal from the IdP.
func (m *Manager) ChangePassword(ctx context.Context, userID, keepSession int64, current, next string) error {
	var hash, name string
	if err := m.DB.QueryRowContext(ctx, `SELECT password_hash, username FROM users WHERE id=?`, userID).Scan(&hash, &name); err != nil {
		return err
	}
	if hash == "" {
		return ErrExternalAccount
	}
	if err := m.verifyInSession(userID, current, hash); err != nil {
		return err
	}
	if err := CheckPasswordPolicy(next, name); err != nil {
		return err
	}
	nh, err := HashPassword(next)
	if err != nil {
		return err
	}
	if _, err := m.DB.ExecContext(ctx, `UPDATE users SET password_hash=? WHERE id=?`, nh, userID); err != nil {
		return err
	}
	_, err = m.DB.ExecContext(ctx, `DELETE FROM sessions WHERE user_id=? AND id<>?`, userID, keepSession)
	return err
}

// BeginTOTP stores a pending secret (sealed) and returns it for the QR code.
// The secret in use stays until ConfirmTOTP: starting over and leaving must
// not turn the second step off (turning it off asks for the password).
func (m *Manager) BeginTOTP(ctx context.Context, userID int64) (string, error) {
	secret := NewTOTPSecret()
	sealed, err := m.Box.Seal(TOTPField, secret)
	if err != nil {
		return "", err
	}
	_, err = m.DB.ExecContext(ctx, `UPDATE users SET totp_pending=? WHERE id=?`, sealed, userID)
	return secret, err
}

func (m *Manager) ConfirmTOTP(ctx context.Context, userID int64, code string) error {
	var sealed string
	if err := m.DB.QueryRowContext(ctx, `SELECT totp_pending FROM users WHERE id=?`, userID).Scan(&sealed); err != nil {
		return err
	}
	plain, err := m.Box.Open(TOTPField, sealed)
	step, ok := TOTPStep(plain, code, time.Now())
	if err != nil || plain == "" || !ok {
		return errors.New("invalid_code")
	}
	_, err = m.DB.ExecContext(ctx, `UPDATE users SET totp_secret=totp_pending, totp_pending='', totp_enabled=1, totp_last_step=max(totp_last_step, ?) WHERE id=? AND totp_pending=?`, step, userID, sealed)
	return err
}

func (m *Manager) DisableTOTP(ctx context.Context, userID int64, password string) error {
	var hash string
	if err := m.DB.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id=?`, userID).Scan(&hash); err != nil {
		return err
	}
	if err := m.verifyInSession(userID, password, hash); err != nil {
		return err
	}
	_, err := m.DB.ExecContext(ctx, `UPDATE users SET totp_enabled=0, totp_secret='', totp_pending='' WHERE id=?`, userID)
	return err
}

func (m *Manager) UpdatePrefs(ctx context.Context, userID int64, lang, theme *string) error {
	if lang != nil {
		if *lang != "es" && *lang != "en" {
			return errors.New("invalid_language")
		}
		m.DB.ExecContext(ctx, `UPDATE users SET language=? WHERE id=?`, *lang, userID)
	}
	if theme != nil {
		if *theme != "dark" && *theme != "light" && *theme != "system" {
			return errors.New("invalid_theme")
		}
		m.DB.ExecContext(ctx, `UPDATE users SET theme=? WHERE id=?`, *theme, userID)
	}
	return nil
}

// MaxUsername is the longest user name, local or external, in bytes.
const MaxUsername = 64

// ErrUsername: the name could pass for another kind of actor in the audit
// log and in the checks that compare actors ("key:x, approved by y").
var ErrUsername = errors.New("invalid_username")

// ActorSafeName says whether a user name cannot be read as another actor:
// no comma, not "system", no "key:" or "agent:" prefix, and no ending ")",
// which would read as the " (chat IA)" of a person acting through the chat.
func ActorSafeName(name string) bool {
	l := strings.ToLower(name)
	if strings.HasSuffix(name, ")") {
		return false
	}
	return !strings.Contains(name, ",") && l != "system" && !strings.HasPrefix(l, "key:") && !strings.HasPrefix(l, "agent:")
}

// ValidExternalName accepts a name from the IdP or the trusted header: it
// becomes a user name and lands in the audit log and the UI, so it has the
// length of a local one and no control or invisible formatting characters.
func ValidExternalName(name string) bool {
	if name == "" || len(name) > MaxUsername || !utf8.ValidString(name) || strings.TrimSpace(name) != name {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

// EnsureExternalUser finds or provisions (as viewer) a user signed in by OIDC or proxy header.
func (m *Manager) EnsureExternalUser(ctx context.Context, username, subject string) (*User, error) {
	return m.externalUser(ctx, username, subject, true)
}

// externalUser is EnsureExternalUser; without create, a user with no account
// gets ErrExternalNoAccount.
func (m *Manager) externalUser(ctx context.Context, username, subject string, create bool) (*User, error) {
	if subject != "" {
		var id int64
		if err := m.DB.QueryRowContext(ctx, `SELECT id FROM users WHERE oidc_subject=?`, subject).Scan(&id); err == nil {
			return m.UserByID(ctx, id)
		}
	}
	if !ValidExternalName(username) {
		return nil, ErrExternalName
	}
	u, err := m.UserByName(ctx, username)
	if errors.Is(err, sql.ErrNoRows) {
		if !create {
			return nil, fmt.Errorf("%w: %q", ErrExternalNoAccount, username)
		}
		// Only new accounts get the actor rule: one made before it keeps
		// signing in (the start-up log names it).
		if !ActorSafeName(username) {
			return nil, ErrExternalName
		}
		u, err = m.CreateUser(ctx, username, "", "viewer", nil, false)
	}
	if err != nil {
		return nil, err
	}
	if subject == "" {
		// The header is trusted from the proxy's IP, which with the proxy on
		// the same host is any local process: it may only sign in accounts
		// made for external sign-in, never one with a local password (the
		// first admin always has one).
		var local bool
		if err := m.DB.QueryRowContext(ctx, `SELECT password_hash<>'' FROM users WHERE id=?`, u.ID).Scan(&local); err != nil {
			return nil, err
		}
		if local {
			return nil, ErrExternalNameTaken
		}
	} else {
		// preferred_username is chosen by whoever controls the IdP account:
		// it may only claim an account made for external sign-in (no
		// password) that no other subject owns yet, never the local admin.
		res, err := m.DB.ExecContext(ctx, `UPDATE users SET oidc_subject=? WHERE id=? AND oidc_subject IS NULL AND password_hash=''`, subject, u.ID)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return nil, ErrExternalNameTaken
		}
	}
	return u, nil
}
