package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/farravid/farranest/internal/auth"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/uptime"
)

// formatKV marks a database whose secrets are all v2: from then on a v1
// value, which has no field bound to it, is not opened even at start.
const formatKV = "secrets_format"

// resealSecrets runs at start, before anything opens a secret. It checks the
// key against the hub's agent identity, rewrites every stored secret that is
// v1 (Farranest 0.x) or of FARRANEST_SECRET_KEY_PREVIOUS as v2 with the
// current key, and then leaves the box opening only that.
func resealSecrets(ctx context.Context, st *store.Store, box *secrets.Box, set *settings.Service, demo bool, log *slog.Logger) error {
	var format int
	if _, err := st.GetJSON(ctx, formatKV, &format); err != nil {
		return err
	}
	if format >= 2 {
		box.DropV1()
	}
	if err := checkHubKey(ctx, st.DB, box); err != nil {
		if !demo {
			return err
		}
		// The demo's key changes every run: fleet makes a new identity.
		log.Warn("demo: stored secrets do not open with this run's key")
	}
	hub, err := resealHubKey(ctx, st.DB, box)
	if err != nil {
		return err
	}
	n, err := set.ResealLegacy(ctx)
	if err != nil {
		return err
	}
	u, err := (&auth.Manager{DB: st.DB, Box: box}).ResealLegacy(ctx)
	if err != nil {
		return err
	}
	m, err := uptime.ResealLegacy(ctx, st.DB, box.Reseal)
	if err != nil {
		return err
	}
	if err := uptime.LiftStoredURLCredentials(ctx, st.DB, box.Seal); err != nil {
		return err
	}
	if lost := n + u + m + hub; lost > 0 && !demo {
		log.Warn("some stored secrets do not open with FARRANEST_SECRET_KEY and stay unreadable; enter them again where Farranest asks", "count", lost)
	}
	if err := st.PutJSON(ctx, formatKV, 2); err != nil {
		return err
	}
	box.CloseFallbacks()
	return nil
}

// checkHubKey fails when the hub's agent identity exists and does not open:
// a wrong FARRANEST_SECRET_KEY, which must not start and overwrite things.
func checkHubKey(ctx context.Context, db *sql.DB, box *secrets.Box) error {
	s, err := hubKey(ctx, db)
	if err != nil || s == "" {
		return err
	}
	if _, err := box.Open(fleet.KeyField, s); err != nil {
		return fleet.ErrWrongKey
	}
	return nil
}

func hubKey(ctx context.Context, db *sql.DB) (string, error) {
	var raw string
	err := db.QueryRowContext(ctx, `SELECT value FROM kv WHERE key=?`, fleet.KeyKV).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var s string
	if json.Unmarshal([]byte(raw), &s) != nil {
		return "", nil
	}
	return s, nil
}

func resealHubKey(ctx context.Context, db *sql.DB, box *secrets.Box) (unreadable int, err error) {
	s, err := hubKey(ctx, db)
	if err != nil || s == "" {
		return 0, err
	}
	out, changed, err := box.Reseal(fleet.KeyField, s)
	if err != nil {
		return 1, nil
	}
	if !changed {
		return 0, nil
	}
	b, _ := json.Marshal(out)
	_, err = db.ExecContext(ctx, `UPDATE kv SET value=? WHERE key=?`, string(b), fleet.KeyKV)
	return 0, err
}
