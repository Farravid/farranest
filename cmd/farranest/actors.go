package main

import (
	"context"
	"database/sql"
	"log/slog"

	"github.com/farravid/farranest/internal/auth"
)

// warnAmbiguousActors names the API keys and users made before their names
// were restricted whose actor could pass for another one: a key "a, approved
// by b" for an approved run of key "a", a user "key:a" for key "a", a user
// "sam (chat IA)" for sam in the chat. They keep working, external sign-in
// included; replacing them with a new key or user removes the doubt.
func warnAmbiguousActors(ctx context.Context, db *sql.DB, log *slog.Logger) error {
	var keys, users []string
	rows, err := db.QueryContext(ctx, `SELECT name FROM api_keys WHERE instr(name, ',') > 0`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		keys = append(keys, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = db.QueryContext(ctx, `SELECT username FROM users`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		if !auth.ActorSafeName(n) {
			users = append(users, n)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(keys) > 0 {
		log.Warn("API keys with a comma in the name can pass for another key's approved runbook run; replace them with keys named without one", "keys", keys)
	}
	if len(users) > 0 {
		log.Warn("users whose name can pass for another actor (a comma, a closing parenthesis, \"system\", or a key: or agent: prefix); replace them with users named otherwise", "users", users)
	}
	return nil
}
