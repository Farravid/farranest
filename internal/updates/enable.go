package updates

import (
	"context"
	"encoding/json"

	"github.com/farravid/farranest/internal/review"
)

// askToEnable leaves «¿Buscar actualizaciones?» in the review list on the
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
	m.Review.NeedsApproval(ctx, "updates", "enable", "¿Buscar actualizaciones?",
		"Farranest puede consultar los registros de imágenes (Docker Hub, ghcr.io…) para avisarte de versiones nuevas de tus contenedores. "+
			"Es la única conexión hacia fuera que hace por esto, y no aplica nada de riesgo sin preguntarte. Puedes cambiarlo en Ajustes → Actualizaciones.",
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
