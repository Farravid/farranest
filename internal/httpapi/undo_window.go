package httpapi

import (
	"context"
	"encoding/json"

	"github.com/farravid/farranest/internal/uptime"
)

// windowSnap keeps when the window was created: what tells it from another
// that takes its number.
type windowSnap struct {
	uptime.Window
	CreatedAt int64 `json:"createdAt"`
}

func (s *Server) restoreWindow(ctx context.Context, data json.RawMessage) error {
	var w windowSnap
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	w.Window.CreatedAt = w.CreatedAt
	_, err := s.Engine.OpenWindow(ctx, w.Window)
	return err
}
