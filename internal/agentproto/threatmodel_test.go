package agentproto

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
)

// S41: the threat model lists every command the hub may send to an agent, so
// whoever decides on tasks.enabled or compose.roots reads the real list.
func TestThreatModelListsAllAgentCommands(t *testing.T) {
	b, err := os.ReadFile("../../docs/threat-model.md")
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("docs/ is not in the image build context")
	}
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for name := range Commands {
		if !strings.Contains(doc, "`"+name+"`") {
			t.Errorf("agent command %s missing from docs/threat-model.md", name)
		}
	}
}
