package vigilante

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/llm"
)

// diagnosed is what the diagnose tool answers for the first incidents: the
// evidence a small model does not think of asking for. The rest it can ask for.
func (v *Vigilante) diagnosed(ctx context.Context, incs []*incident) string {
	ctx, cancel := context.WithTimeout(ctx, 75*time.Second) // what three slow ones take
	defer cancel()
	var b strings.Builder
	got := 0
	for _, in := range incs {
		if got == 3 || ctx.Err() != nil {
			break
		}
		var rep json.RawMessage
		if v.get(ctx, fmt.Sprintf("/api/v1/diagnose?incident=%d", in.ID), &rep) != nil {
			continue
		}
		got++
		b.WriteString("\n" + llm.Wrap(fmt.Sprintf("diagnose, incident %d", in.ID), string(rep)) + "\n")
	}
	if b.Len() == 0 {
		return ""
	}
	return "\nWhat the diagnose tool found; \"abnormal\" is what points at the cause, \"unread\" what could not be read, so an empty \"abnormal\" with it does not mean healthy:" + b.String()
}
