package uptime

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// ErrManaged: the configuration file manages the monitor, so nothing else
// changes, pauses, archives or deletes it.
var ErrManaged = errors.New("managed")

// ManagedItem is one monitor of the configuration file.
type ManagedItem struct {
	Key string
	// Config carries the secrets in plain; ParentIDs holds the parents that
	// are not in the file.
	Config    Config
	DependsOn []string // keys of the file
	// Adopt is the monitor this entry takes over the first time it is
	// applied with that number; the one the entry had is archived. 0 keeps
	// the entry's own, or creates one.
	Adopt int64
	// RetriesUnset: the entry does not say its retries; Config has the default.
	RetriesUnset bool
}

// ManagedError is why one entry can't be applied.
type ManagedError struct {
	Key string
	Err error
}

func (e *ManagedError) Error() string { return e.Key + ": " + e.Err.Error() }
func (e *ManagedError) Unwrap() error { return e.Err }

var (
	// ErrAdoptOther: the id to adopt belongs to a different check.
	ErrAdoptOther = errors.New("adopt_other")
	// ErrAdoptTaken: another entry of the file already has that monitor.
	ErrAdoptTaken = errors.New("adopt_taken")
)

// ManagedWith is what else changes in the transaction of ApplyManaged. Begin
// runs before the transaction starts, so a lock it takes is never waited for
// with the database held; End releases it.
type ManagedWith interface {
	Begin() error
	Write(context.Context, *sql.Tx) error
	End(committed bool)
}

// ManagedResult names the monitors an apply touched.
type ManagedResult struct {
	Created, Updated, Retired []string
}

func (r ManagedResult) Empty() bool { return len(r.Created)+len(r.Updated)+len(r.Retired) == 0 }

// Managed reports whether the configuration file manages the monitor.
func (e *Engine) Managed(id int64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.mons[id]
	return r != nil && r.configKey != ""
}

// ManagedCount is how many monitors the configuration file manages.
func (e *Engine) ManagedCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, r := range e.mons {
		if r.configKey != "" {
			n++
		}
	}
	return n
}

func (e *Engine) loadManaged(ctx context.Context) error {
	rows, err := e.DB.QueryContext(ctx, `SELECT key, monitor_id FROM config_monitors WHERE active=1`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var id int64
		if err := rows.Scan(&key, &id); err != nil {
			return err
		}
		if r := e.mons[id]; r != nil {
			r.configKey = key
		}
	}
	return rows.Err()
}

// ReleaseManaged hands every managed monitor back to the web as it is: the
// person stopped using a configuration file.
func (e *Engine) ReleaseManaged(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := e.DB.ExecContext(ctx, `UPDATE config_monitors SET active=0`); err != nil {
		return err
	}
	for _, r := range e.mons {
		r.configKey = ""
	}
	return nil
}

// ApplyManaged makes the managed monitors be exactly items, in one
// transaction. An entry the file no longer has is archived: it keeps its
// history and the web can bring it back or delete it. with takes part in the
// same transaction.
func (e *Engine) ApplyManaged(ctx context.Context, items []ManagedItem, with ManagedWith) (res ManagedResult, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	committed := false
	if err := with.Begin(); err != nil {
		return res, err
	}
	defer func() { with.End(committed) }()
	tx, err := e.DB.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer func() {
		if !committed {
			tx.Rollback()
		}
	}()

	known, err := managedRows(ctx, tx)
	if err != nil {
		return res, err
	}
	inFile := map[string]bool{}
	for _, it := range items {
		inFile[it.Key] = true
	}

	// Who each entry is, before anything else: they depend on each other.
	next := map[int64]*runner{}
	prev := map[int64]*runner{} // nil: new
	revived := map[int64]bool{}
	ids := map[string]int64{}
	now := time.Now()
	for _, it := range items {
		was := known[it.Key]
		id := was.id
		// A number already acted on is not looked at again: in another
		// Farranest it may by now be the number of an unrelated monitor.
		if it.Adopt != 0 && it.Adopt != was.id && it.Adopt != was.adopt {
			r := e.mons[it.Adopt]
			switch {
			case r == nil:
				// Not here: the file came to another Farranest.
			case r.cfg.IsSystem() || r.cfg.Type != it.Config.Type || (r.cfg.Name != it.Config.Name && r.cfg.Target != it.Config.Target):
				return res, &ManagedError{it.Key, ErrAdoptOther}
			case r.configKey != "" && inFile[r.configKey] || next[it.Adopt] != nil:
				return res, &ManagedError{it.Key, ErrAdoptTaken}
			default:
				id = it.Adopt
			}
		}
		if id == 0 {
			r, err := tx.ExecContext(ctx, `INSERT INTO monitors(config,created_at) VALUES('{}',?)`, now.UnixMilli())
			if err != nil {
				return res, err
			}
			id, _ = r.LastInsertId()
		} else if prev[id] = e.mons[id]; prev[id] == nil {
			// Deleted from the web while the entry was out of the file.
			r, err := scanRunner(tx.QueryRowContext(ctx, `SELECT id, config, state, coalesce(push_token,''), created_at FROM monitors WHERE id=?`, id))
			if err != nil {
				return res, err
			}
			if r.state.Status.Bad() {
				r.state = NewState() // its incident ended when it was deleted
			}
			prev[id], revived[id] = r, true
		}
		if next[id] != nil {
			return res, &ManagedError{it.Key, ErrAdoptTaken}
		}
		ids[it.Key], next[id] = id, &runner{configKey: it.Key, created: now}
	}

	changed := map[int64]bool{}
	for _, it := range items {
		id := ids[it.Key]
		old, n := prev[id], next[id]
		cfg := it.Config
		cfg.ID, cfg.ArchivedAt = id, nil
		cfg.ParentIDs = slices.Clone(cfg.ParentIDs)
		for _, k := range it.DependsOn {
			cfg.ParentIDs = append(cfg.ParentIDs, ids[k])
		}
		if cfg.Type == "push" && it.RetriesUnset && old != nil && old.cfg.Type == "push" && old.cfg.Retries == 3 {
			cfg.Retries = 3 // from when that was the default
		}
		cfg.ApplyDefaults()
		var oldCfg *Config
		if old != nil {
			cfg.ServiceID, oldCfg = old.cfg.ServiceID, &old.cfg
		}
		if err := e.sealManaged(&cfg, oldCfg); err != nil {
			return res, &ManagedError{it.Key, err}
		}
		if err := cfg.Validate(); err != nil {
			return res, &ManagedError{it.Key, err}
		}
		n.cfg, n.state = cfg, NewState()
		reason := ""
		if old != nil {
			n.pushToken = old.pushToken
			n.state, reason = configTransition(old.cfg, cfg, old.state)
			if old.cfg.ArchivedAt != nil && n.state.Status == StatusRetired {
				n.state.Since = now // as in SetArchived
			}
			if !revived[id] && old.cfg.Inactive() == cfg.Inactive() && old.cfg.Type == cfg.Type && old.cfg.Target == cfg.Target {
				n.created = old.created
			}
			if reason == "" {
				n.openIncident, n.closedIncident = old.openIncident, old.closedIncident
			}
		}
		if revived[id] {
			n.state = pushWait(nil, cfg, n.state, now)
		} else {
			n.state = pushWait(old, cfg, n.state, now)
		}
		if cfg.Type == "push" && n.pushToken == "" {
			n.pushToken = newToken()
		}
		cfgJSON, _ := json.Marshal(cfg)
		if old != nil && !revived[id] {
			if was, _ := json.Marshal(old.cfg); string(was) == string(cfgJSON) {
				if old.configKey != it.Key || known[it.Key].adopt != it.Adopt {
					if err := claim(ctx, tx, it, id); err != nil {
						return res, err
					}
				}
				continue
			}
		}
		changed[id] = true
		stJSON, _ := json.Marshal(n.state)
		var tok any
		if n.pushToken != "" {
			tok = n.pushToken
		}
		if _, err := tx.ExecContext(ctx, `UPDATE monitors SET config=?, state=?, push_token=?, deleted_at=NULL WHERE id=?`, string(cfgJSON), string(stJSON), tok, id); err != nil {
			return res, err
		}
		if err := claim(ctx, tx, it, id); err != nil {
			return res, err
		}
		if reason != "" {
			if _, err := endIncidents(ctx, tx, id, reason); err != nil {
				return res, err
			}
		}
		if old == nil {
			res.Created = append(res.Created, cfg.Name)
		} else {
			res.Updated = append(res.Updated, cfg.Name)
		}
	}
	if key := e.managedCycle(items, ids, next); key != "" {
		return res, &ManagedError{key, errors.New("dependency_cycle")}
	}

	for id, r := range e.mons {
		if r.configKey == "" || next[id] != nil {
			continue
		}
		n := &runner{cfg: r.cfg, state: r.state, pushToken: r.pushToken, created: r.created}
		at := now.UTC().Truncate(time.Second)
		n.cfg.ArchivedAt = &at
		if n.state.Status.Bad() {
			n.state = NewState()
		}
		cfgJSON, _ := json.Marshal(n.cfg)
		stJSON, _ := json.Marshal(n.state)
		if _, err := tx.ExecContext(ctx, `UPDATE monitors SET config=?, state=? WHERE id=?`, string(cfgJSON), string(stJSON), id); err != nil {
			return res, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE config_monitors SET active=0 WHERE monitor_id=?`, id); err != nil {
			return res, err
		}
		if _, err := endIncidents(ctx, tx, id, reasonArchived); err != nil {
			return res, err
		}
		next[id], changed[id] = n, true
		res.Retired = append(res.Retired, n.cfg.Name)
	}
	slices.Sort(res.Retired)

	if err := with.Write(ctx, tx); err != nil {
		return res, err
	}
	if err := tx.Commit(); err != nil {
		return res, err
	}
	committed = true

	for id, n := range next {
		if !changed[id] {
			e.mons[id].configKey = n.configKey
			continue
		}
		e.stopLocked(id)
		e.putLocked(id, n)
		e.startLocked(id)
	}
	if !res.Empty() {
		e.Hub.Publish("monitor", map[string]any{})
		e.Hub.Publish("incident", map[string]any{})
	}
	return res, nil
}

// managedRow is what a key had the last time it was in the file.
type managedRow struct{ id, adopt int64 }

func managedRows(ctx context.Context, tx *sql.Tx) (map[string]managedRow, error) {
	rows, err := tx.QueryContext(ctx, `SELECT key, monitor_id, adopt FROM config_monitors`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]managedRow{}
	for rows.Next() {
		var key string
		var r managedRow
		if err := rows.Scan(&key, &r.id, &r.adopt); err != nil {
			return nil, err
		}
		out[key] = r
	}
	return out, rows.Err()
}

// claim records that it manages the monitor, taking it from the key that did.
func claim(ctx context.Context, tx *sql.Tx, it ManagedItem, id int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM config_monitors WHERE monitor_id=? AND key<>?`, id, it.Key); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO config_monitors(key,monitor_id,active,adopt) VALUES(?,?,1,?)
		ON CONFLICT(key) DO UPDATE SET monitor_id=excluded.monitor_id, active=1, adopt=excluded.adopt`, it.Key, id, it.Adopt)
	return err
}

// sealManaged seals the plain secrets of cfg. A secret equal to the one prev
// has keeps its sealed value, so an unchanged entry stays unchanged.
func (e *Engine) sealManaged(cfg, prev *Config) error {
	if !cfg.HasSecrets() {
		return nil
	}
	if e.Seal == nil {
		return errors.New("secrets_unavailable")
	}
	seal := func(field, plain, old string) (string, error) {
		if plain = strings.TrimSpace(plain); plain == "" {
			return "", nil
		}
		if old != "" && e.Reveal != nil && e.Reveal(field, old) == plain {
			return old, nil
		}
		return e.Seal(field, plain)
	}
	old := map[string]string{}
	oldAuth := ""
	if prev != nil {
		oldAuth = prev.AuthSecret
		for _, h := range prev.Headers {
			if h.Secret {
				old[strings.ToLower(h.Name)] = h.Value
			}
		}
	}
	var err error
	if cfg.AuthSecret, err = seal(FieldAuthSecret, cfg.AuthSecret, oldAuth); err != nil {
		return err
	}
	cfg.Headers = slices.Clone(cfg.Headers)
	for i := range cfg.Headers {
		if h := &cfg.Headers[i]; h.Secret {
			if h.Value, err = seal(FieldHeader, h.Value, old[strings.ToLower(h.Name)]); err != nil {
				return err
			}
		}
	}
	return nil
}

// managedCycle finds an entry that ends up depending on itself, also through
// monitors that are not in the file.
func (e *Engine) managedCycle(items []ManagedItem, ids map[string]int64, next map[int64]*runner) string {
	parents := func(id int64) []int64 {
		if r := next[id]; r != nil {
			return r.cfg.ParentIDs
		}
		if r := e.mons[id]; r != nil {
			return r.cfg.ParentIDs
		}
		return nil
	}
	for _, it := range items {
		id, seen := ids[it.Key], map[int64]bool{}
		todo := slices.Clone(parents(id))
		for len(todo) > 0 {
			p := todo[len(todo)-1]
			todo = todo[:len(todo)-1]
			if p == id {
				return it.Key
			}
			if !seen[p] {
				seen[p] = true
				todo = append(todo, parents(p)...)
			}
		}
	}
	return ""
}
