package updates

import (
	"context"
	"encoding/json"

	"github.com/farravid/farranest/internal/audit"
)

// RegisterUndo teaches the audit log to put back a skipped version and a
// discarded proposal.
func (m *Manager) RegisterUndo(l *audit.Log) {
	l.HandleBack("update.skip", m.skipNow, m.restoreSkip)
	l.HandleBack("update.fix.state", m.fixNow, m.restoreFix)
}

type skipUndo struct {
	Container string `json:"container"`
	Tag       string `json:"tag"` // "": none was skipped
	// Set is what the change being undone left. nil: an entry from before it
	// was written down.
	Set *string `json:"set,omitempty"`
}

type fixUndo struct {
	Fix   int64  `json:"fix"`
	State string `json:"state"`
}

func (m *Manager) saveSkip(ctx context.Context, id, tag string) error {
	_, err := m.DB.ExecContext(ctx, `INSERT INTO update_policies(container_id,skip_tag) VALUES(?,?) ON CONFLICT(container_id) DO UPDATE SET skip_tag=excluded.skip_tag`, id, tag)
	return err
}

func (m *Manager) skipNow(ctx context.Context, data json.RawMessage) *audit.Undo {
	var d skipUndo
	json.Unmarshal(data, &d)
	return audit.NewUndo("update.skip", skipUndo{d.Container, m.policy(ctx, d.Container).SkipTag, &d.Tag})
}

func (m *Manager) restoreSkip(ctx context.Context, data json.RawMessage) error {
	var d skipUndo
	if err := json.Unmarshal(data, &d); err != nil {
		return err
	}
	if d.Set != nil && m.policy(ctx, d.Container).SkipTag != *d.Set {
		return &ApplyError{"skip_changed", "The skipped version was changed again since: undo that change first"}
	}
	if err := m.saveSkip(ctx, d.Container, d.Tag); err != nil {
		return err
	}
	m.recheck(ctx, d.Container)
	return nil
}

func (m *Manager) fixNow(ctx context.Context, data json.RawMessage) *audit.Undo {
	var d fixUndo
	json.Unmarshal(data, &d)
	f, err := m.loadFix(ctx, `WHERE id=?`, d.Fix)
	if err != nil {
		return nil
	}
	return audit.NewUndo("update.fix.state", fixUndo{d.Fix, f.State})
}

// restoreFix discards a proposal again or brings a discarded one back, unless
// the update has a newer one since.
func (m *Manager) restoreFix(ctx context.Context, data json.RawMessage) error {
	var d fixUndo
	if err := json.Unmarshal(data, &d); err != nil {
		return err
	}
	f, err := m.loadFix(ctx, `WHERE id=?`, d.Fix)
	if err != nil {
		return err
	}
	pending := f.State == FixProposed || f.State == FixFailed
	if d.State != FixDiscarded {
		newest, err := m.loadFix(ctx, `WHERE run_id=?`, f.RunID)
		if err != nil {
			return err
		}
		pending = f.State == FixDiscarded && newest.ID == f.ID
	}
	if !pending {
		return &ApplyError{"fix_state", "This proposal is no longer pending"}
	}
	f.State = d.State
	return m.saveFix(ctx, f)
}
