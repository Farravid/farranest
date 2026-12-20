package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"
)

// APIKey is what the API shows about a key; the secret is never stored or returned again.
type APIKey struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	Scopes     []string   `json:"scopes"`
	CreatedAt  time.Time  `json:"createdAt"`
	CreatedBy  string     `json:"createdBy"`
	LastUsedAt *time.Time `json:"lastUsedAt"`
	ExpiresAt  *time.Time `json:"expiresAt"`
}

func (k *APIKey) Has(scope string) bool { return slices.Contains(k.Scopes, scope) }

var (
	ErrKeyName    = errors.New("invalid_name")
	ErrKeyTaken   = errors.New("name_taken")
	ErrKeyInvalid = errors.New("invalid_key")
)

const keyCols = `id,name,prefix,scopes,created_at,created_by,last_used_at,expires_at`

func scanKey(row interface{ Scan(...any) error }) (*APIKey, error) {
	var k APIKey
	var scopes string
	var created int64
	var last, exp sql.NullInt64
	if err := row.Scan(&k.ID, &k.Name, &k.Prefix, &scopes, &created, &k.CreatedBy, &last, &exp); err != nil {
		return nil, err
	}
	k.Scopes, k.CreatedAt = decodeScopes(scopes), time.UnixMilli(created)
	if last.Valid {
		t := time.UnixMilli(last.Int64)
		k.LastUsedAt = &t
	}
	if exp.Valid {
		t := time.UnixMilli(exp.Int64)
		k.ExpiresAt = &t
	}
	return &k, nil
}

// KeyHash is how a key's secret part is stored (used by the demo seed).
func KeyHash(secret string) []byte { return hashToken(secret) }

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// CreateKey returns the key and its token "farranest_<prefix>_<secret>", shown once.
func (m *Manager) CreateKey(ctx context.Context, name string, scopes []string, allowBoth bool, expires *time.Time, by string) (*APIKey, string, error) {
	name = strings.TrimSpace(name)
	// No comma: an approved run's actor is "key:<name>, approved by <user>",
	// and a name with one could pass for another key's approved run.
	if name == "" || len(name) > 64 || strings.Contains(name, ",") {
		return nil, "", ErrKeyName
	}
	scopes, err := NormalizeScopes(scopes, allowBoth)
	if err != nil {
		return nil, "", err
	}
	prefix, secret := randHex(4), randToken(32)
	var exp any
	if expires != nil {
		exp = expires.UnixMilli()
	}
	res, err := m.DB.ExecContext(ctx, `INSERT INTO api_keys(name,prefix,secret_hash,scopes,created_at,created_by,expires_at) VALUES(?,?,?,?,?,?,?)`,
		name, prefix, hashToken(secret), encodeScopes(scopes), time.Now().UnixMilli(), by, exp)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, "", ErrKeyTaken
		}
		return nil, "", err
	}
	id, _ := res.LastInsertId()
	k, err := scanKey(m.DB.QueryRowContext(ctx, `SELECT `+keyCols+` FROM api_keys WHERE id=?`, id))
	return k, "farranest_" + prefix + "_" + secret, err
}

func (m *Manager) Keys(ctx context.Context) ([]APIKey, error) {
	rows, err := m.DB.QueryContext(ctx, `SELECT `+keyCols+` FROM api_keys ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []APIKey{}
	for rows.Next() {
		k, err := scanKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *k)
	}
	return out, rows.Err()
}

func (m *Manager) KeyByID(ctx context.Context, id int64) (*APIKey, error) {
	return scanKey(m.DB.QueryRowContext(ctx, `SELECT `+keyCols+` FROM api_keys WHERE id=?`, id))
}

func (m *Manager) DeleteKey(ctx context.Context, id int64) error {
	_, err := m.DB.ExecContext(ctx, `DELETE FROM api_keys WHERE id=?`, id)
	return err
}

// LookupKey resolves an "Authorization: Bearer farranest_<prefix>_<secret>" token.
func (m *Manager) LookupKey(ctx context.Context, token string) (*APIKey, error) {
	parts := strings.SplitN(token, "_", 3)
	// Keys with the legacy prefix "faro" stay valid.
	if len(parts) != 3 || (parts[0] != "farranest" && parts[0] != "faro") || parts[1] == "" || parts[2] == "" {
		return nil, ErrKeyInvalid
	}
	var stored []byte
	row := m.DB.QueryRowContext(ctx, `SELECT `+keyCols+`,secret_hash FROM api_keys WHERE prefix=?`, parts[1])
	var k APIKey
	var scopes string
	var created int64
	var last, exp sql.NullInt64
	if err := row.Scan(&k.ID, &k.Name, &k.Prefix, &scopes, &created, &k.CreatedBy, &last, &exp, &stored); err != nil {
		hashToken(parts[2]) // keep timing similar for unknown prefixes
		return nil, ErrKeyInvalid
	}
	if subtle.ConstantTimeCompare(stored, hashToken(parts[2])) != 1 {
		return nil, ErrKeyInvalid
	}
	now := time.Now()
	if exp.Valid && now.UnixMilli() > exp.Int64 {
		return nil, ErrKeyInvalid
	}
	k.Scopes, k.CreatedAt = decodeScopes(scopes), time.UnixMilli(created)
	if exp.Valid {
		t := time.UnixMilli(exp.Int64)
		k.ExpiresAt = &t
	}
	if !last.Valid || now.Sub(time.UnixMilli(last.Int64)) > time.Minute {
		m.DB.ExecContext(ctx, `UPDATE api_keys SET last_used_at=? WHERE id=?`, now.UnixMilli(), k.ID)
		last = sql.NullInt64{Int64: now.UnixMilli(), Valid: true}
	}
	t := time.UnixMilli(last.Int64)
	k.LastUsedAt = &t
	return &k, nil
}
