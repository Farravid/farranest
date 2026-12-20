package uptime

import (
	"context"
	"database/sql"
	"encoding/json"
)

// ResealLegacy rewrites, with reseal, the sealed secrets of every monitor
// that are not in the current format and key. It edits the stored JSON in
// place, so fields this version does not know survive. Values reseal cannot
// open stay as they are and are counted. Call it before Start.
func ResealLegacy(ctx context.Context, db *sql.DB, reseal func(field, sealed string) (string, bool, error)) (unreadable int, err error) {
	rows, err := db.QueryContext(ctx, `SELECT id, config FROM monitors WHERE config LIKE '%"authSecret"%' OR config LIKE '%"secret":true%'`)
	if err != nil {
		return 0, err
	}
	type row struct {
		id  int64
		cfg string
	}
	var todo []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.cfg); err != nil {
			rows.Close()
			return 0, err
		}
		todo = append(todo, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, r := range todo {
		var m map[string]json.RawMessage
		if json.Unmarshal([]byte(r.cfg), &m) != nil {
			continue
		}
		changed := false
		one := func(field string, raw json.RawMessage) json.RawMessage {
			var v string
			if json.Unmarshal(raw, &v) != nil || v == "" {
				return raw
			}
			out, ch, err := reseal(field, v)
			if err != nil {
				unreadable++
				return raw
			}
			if !ch {
				return raw
			}
			changed = true
			b, _ := json.Marshal(out)
			return b
		}
		if raw, ok := m["authSecret"]; ok {
			m["authSecret"] = one(FieldAuthSecret, raw)
		}
		var hs []map[string]json.RawMessage
		if raw, ok := m["headers"]; ok && json.Unmarshal(raw, &hs) == nil {
			for _, h := range hs {
				if string(h["secret"]) == "true" {
					h["value"] = one(FieldHeader, h["value"])
				}
			}
			m["headers"], _ = json.Marshal(hs)
		}
		if !changed {
			continue
		}
		b, err := json.Marshal(m)
		if err != nil {
			return unreadable, err
		}
		if _, err := db.ExecContext(ctx, `UPDATE monitors SET config=? WHERE id=?`, string(b), r.id); err != nil {
			return unreadable, err
		}
	}
	return unreadable, nil
}

// LiftStoredURLCredentials moves the user and password of stored HTTP
// targets (saved before 1.0) to basic auth, sealed for FieldAuthSecret. It
// edits the stored JSON in place. Call it before Start.
func LiftStoredURLCredentials(ctx context.Context, db *sql.DB, seal func(field, plain string) (string, error)) error {
	rows, err := db.QueryContext(ctx, `SELECT id, config FROM monitors WHERE config LIKE '%"target":"%@%'`)
	if err != nil {
		return err
	}
	type row struct {
		id  int64
		cfg string
	}
	var todo []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.cfg); err != nil {
			rows.Close()
			return err
		}
		todo = append(todo, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range todo {
		var c Config
		var m map[string]json.RawMessage
		if json.Unmarshal([]byte(r.cfg), &c) != nil || json.Unmarshal([]byte(r.cfg), &m) != nil {
			continue
		}
		before := c
		c.AuthSecret = ""
		c.liftURLCredentials()
		if c.Target == before.Target {
			continue
		}
		set := func(k string, v any) { m[k], _ = json.Marshal(v) }
		set("target", c.Target)
		if c.Auth != before.Auth || c.AuthUser != before.AuthUser || c.AuthSecret != "" {
			set("auth", c.Auth)
			set("authUser", c.AuthUser)
			if c.AuthSecret != "" {
				s, err := seal(FieldAuthSecret, c.AuthSecret)
				if err != nil {
					return err
				}
				set("authSecret", s)
			}
		}
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `UPDATE monitors SET config=? WHERE id=?`, string(b), r.id); err != nil {
			return err
		}
	}
	return nil
}
