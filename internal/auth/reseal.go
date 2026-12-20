package auth

import "context"

// TOTPField is the secrets field of users.totp_secret and users.totp_pending:
// ConfirmTOTP moves the pending value into the secret as it is.
const TOTPField = "users.totp"

// ResealLegacy rewrites the users' TOTP secrets that are not in the current
// format and key. Values it cannot open stay as they were and are counted.
func (m *Manager) ResealLegacy(ctx context.Context) (unreadable int, err error) {
	type row struct {
		id              int64
		secret, pending string
	}
	rows, err := m.DB.QueryContext(ctx, `SELECT id, totp_secret, totp_pending FROM users WHERE totp_secret<>'' OR totp_pending<>''`)
	if err != nil {
		return 0, err
	}
	var todo []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.secret, &r.pending); err != nil {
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
		s, ch1, err := m.Box.Reseal(TOTPField, r.secret)
		if err != nil {
			unreadable++
		}
		p, ch2, err := m.Box.Reseal(TOTPField, r.pending)
		if err != nil {
			unreadable++
		}
		if !ch1 && !ch2 {
			continue
		}
		if _, err := m.DB.ExecContext(ctx, `UPDATE users SET totp_secret=?, totp_pending=? WHERE id=?`, s, p, r.id); err != nil {
			return unreadable, err
		}
	}
	return unreadable, nil
}
