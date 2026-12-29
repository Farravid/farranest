package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/auth"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/outside"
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
	o, err := outside.Reseal(ctx, st.DB, box)
	if err != nil {
		return err
	}
	if err := notify.Reseal(ctx, st.DB, box); err != nil {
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
	a, err := resealAudit(ctx, st.DB, box)
	if err != nil {
		return err
	}
	if lost := n + u + m + hub + o; lost > 0 && !demo {
		log.Warn("some stored secrets do not open with FARRANEST_SECRET_KEY and stay unreadable; enter them again where Farranest asks", "count", lost)
	}
	if a > 0 && !demo {
		// Undo copies cannot be written again and an undo keeps the current
		// value of one that does not open: nothing for a person to do.
		log.Info("some secrets in audit undo copies do not open; undoing those changes keeps the current value", "count", a)
	}
	if err := st.PutJSON(ctx, formatKV, 2); err != nil {
		return err
	}
	box.CloseFallbacks()
	return nil
}

// errDowngraded: the database was migrated to v2 and then opened by a
// Farranest before 1.0, which could not read the migrated identity and made a
// new one in the old format. The key is right; the database is mixed.
var errDowngraded = errors.New("this database was opened by a Farranest older than 1.0 after its secrets were migrated: that version made a new agent identity and cannot read the migrated secrets. Restore the copy made before going back (farranest restore), with the same FARRANEST_SECRET_KEY")

// checkHubKey fails when the hub's agent identity exists and does not open:
// a wrong FARRANEST_SECRET_KEY, which must not start and overwrite things.
func checkHubKey(ctx context.Context, db *sql.DB, box *secrets.Box) error {
	s, err := hubKey(ctx, db)
	if err != nil || s == "" {
		return err
	}
	if _, err := box.Open(fleet.KeyField, s); err != nil {
		if secrets.IsLegacy(s) && box.HasKey(fleet.KeyField, s) {
			return errDowngraded
		}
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

// resealAudit reseals the copies of settings and monitors that the audit log
// keeps for undo, so an undo after the migration or a key change puts back
// values that still open. Credentials in a saved monitor target move to
// sealed basic auth, as in the live monitors.
func resealAudit(ctx context.Context, db *sql.DB, box *secrets.Box) (unreadable int, err error) {
	rows, err := db.QueryContext(ctx, `SELECT id, undo FROM audit WHERE undo IS NOT NULL AND undone_at IS NULL
		AND json_extract(undo, '$.kind') IN ('settings.restore', 'monitor.restore', 'service.restore')`)
	if err != nil {
		return 0, err
	}
	type row struct {
		id   int64
		undo string
	}
	var todo []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.undo); err != nil {
			rows.Close()
			return 0, err
		}
		todo = append(todo, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	monitor := func(raw json.RawMessage) (json.RawMessage, bool, error) {
		b, ch1, n := uptime.ResealConfigJSON(raw, box.Reseal)
		unreadable += n
		b, ch2, err := uptime.LiftConfigJSON(b, box.Seal)
		return b, ch1 || ch2, err
	}
	for _, r := range todo {
		var u audit.Undo
		if json.Unmarshal([]byte(r.undo), &u) != nil {
			continue
		}
		changed := false
		switch u.Kind {
		case "settings.restore":
			// The undo handler reads the copy into settings.All too, so the
			// round trip loses nothing it would use.
			var a settings.All
			if json.Unmarshal(u.Data, &a) != nil {
				continue
			}
			ch, n := settings.ResealAll(box, &a)
			unreadable += n
			if ch {
				u.Data, _ = json.Marshal(a)
				changed = true
			}
		case "monitor.restore", "service.restore":
			var m map[string]json.RawMessage
			if json.Unmarshal(u.Data, &m) != nil {
				continue
			}
			snap := m
			if u.Kind == "service.restore" {
				// A new map: decoding into snap while it is m would merge.
				snap = nil
				if json.Unmarshal(m["monitor"], &snap) != nil || snap == nil {
					continue
				}
			}
			cfg, ch, err := monitor(snap["config"])
			if err != nil {
				return unreadable, err
			}
			if !ch {
				continue
			}
			snap["config"] = cfg
			if u.Kind == "service.restore" {
				m["monitor"], _ = json.Marshal(snap)
			}
			u.Data, _ = json.Marshal(m)
			changed = true
		}
		if !changed {
			continue
		}
		b, _ := json.Marshal(u)
		if _, err := db.ExecContext(ctx, `UPDATE audit SET undo=? WHERE id=?`, string(b), r.id); err != nil {
			return unreadable, err
		}
	}
	return unreadable, nil
}
