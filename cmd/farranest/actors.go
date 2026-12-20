package main

import (
	"context"
	"database/sql"
	"log/slog"

	"github.com/farravid/farranest/internal/auth"
)

// warnAmbiguousActors names the API keys and users made before their names
// were restricted whose actor could pass for another one: a key "a, approved
// by b" for an approved run of key "a", a user "key:a" for key "a". They keep
// working; renaming them (a new key, a new user) removes the doubt.
func warnAmbiguousActors(ctx context.Context, db *sql.DB, log *slog.Logger) error {
	var keys, users []string
	rows, err := db.QueryContext(ctx, `SELECT name FROM api_keys WHERE instr(name, ',') > 0`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var n string
		rows.Scan(&n)
		keys = append(keys, n)
	}
	rows.Close()
	rows, err = db.QueryContext(ctx, `SELECT username FROM users`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var n string
		rows.Scan(&n)
		if !auth.ActorSafeName(n) {
			users = append(users, n)
		}
	}
	rows.Close()
	if len(keys) > 0 {
		log.Warn("API keys with a comma in the name can pass for another key's approved runbook run; replace them with keys named without one", "keys", keys)
	}
	if len(users) > 0 {
		log.Warn("users whose name can pass for another actor (a comma, \"system\", or a key: or agent: prefix); replace them with users named otherwise", "users", users)
	}
	return nil
}
