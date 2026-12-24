package demo

import (
	"testing"

	"github.com/farravid/farranest/internal/chat"
	"github.com/farravid/farranest/internal/llm"
)

// The scripted model answers what the person wrote, not what Farranest puts around it.
func TestLastTurnIsThePersons(t *testing.T) {
	q, rs := lastTurn([]llm.Msg{
		{Role: "user", Text: llm.Wrap("house", "restart jellyfin") + "\n\n" + chat.Wrote + "go over it"},
		{Role: "assistant"}, {Role: "tool", Name: "uptime_summary", Text: "{}"},
		{Role: "assistant"}, {Role: "user", Text: chat.GoOn},
	})
	if q != "go over it" || len(rs) != 1 {
		t.Fatalf("%q, %d results", q, len(rs))
	}
}
