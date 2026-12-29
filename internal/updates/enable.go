package updates

import (
	"context"
	"encoding/json"

	"github.com/farravid/farranest/internal/review"
)

// askToEnable leaves "Check for updates?" in the review list on the
// first start: checking registries is an outbound connection, so it is off
// until a person says yes. Asked once; the answer is remembered either way.
func (m *Manager) askToEnable(ctx context.Context) {
	if m.Review == nil || m.Enable == nil || m.Settings().Enabled || m.airgapped() {
		return
	}
	if review.Ignored(ctx, m.DB, "updates", "enable-asked") {
		return
	}
	review.Ignore(ctx, m.DB, "updates", "enable-asked")
	m.Review.NeedsApproval(ctx, "updates", "enable", "Check for updates?",
		"Farranest can query image registries (Docker Hub, ghcr.io…) to tell you about new versions of your containers. "+
			"It is the only outbound connection it makes for this, and it applies nothing risky without asking you. You can change it in Settings → Update policy.",
		review.NewAction("updates.enable", map[string]bool{"enabled": true}))
}

func (m *Manager) registerEnable() {
	m.Review.HandleApprove("updates.enable", func(ctx context.Context, _ json.RawMessage) error {
		if err := m.Enable(ctx, review.DecidedBy(ctx)); err != nil {
			return err
		}
		m.CheckNow()
		return nil
	})
	m.Review.HandleReject("updates.enable", func(context.Context, json.RawMessage) error { return nil })
}
