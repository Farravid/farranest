package httpapi

import (
	"context"
	"encoding/json"

	"github.com/farravid/farranest/internal/uptime"
)

func (s *Server) restoreWindow(ctx context.Context, data json.RawMessage) error {
	var w uptime.Window
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	_, err := s.Engine.OpenWindow(ctx, w)
	return err
}
