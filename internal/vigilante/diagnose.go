package vigilante

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/farravid/farranest/internal/llm"
)

// diagnosed is what the diagnose tool answers for the first incidents: the
// evidence a small model does not think of asking for. The rest it can ask for.
func (v *Vigilante) diagnosed(ctx context.Context, incs []*incident) string {
	var b strings.Builder
	for i, in := range incs {
		var rep json.RawMessage
		if i == 3 || v.get(ctx, fmt.Sprintf("/api/v1/diagnose?incident=%d", in.ID), &rep) != nil {
			break
		}
		b.WriteString("\n" + llm.Wrap(fmt.Sprintf("diagnose, incident %d", in.ID), string(rep)) + "\n")
	}
	if b.Len() == 0 {
		return ""
	}
	return "\nWhat the diagnose tool found; \"abnormal\" is what points at the cause, \"unread\" what could not be read:" + b.String()
}
