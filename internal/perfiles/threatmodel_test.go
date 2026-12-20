package perfiles

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
)

// S38: the threat model names every effect an AI agent has, so nobody
// reads there that the AI cannot launch tasks.
func TestThreatModelListsAgentEffects(t *testing.T) {
	b, err := os.ReadFile("../../docs/threat-model.md")
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("docs/ is not in the image build context")
	}
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for _, p := range All {
		for _, m := range p.Modes {
			for _, e := range m.Effects {
				if !strings.Contains(doc, "`"+e+"`") {
					t.Errorf("%s/%s: effect %s missing from docs/threat-model.md", p.ID, m.ID, e)
				}
			}
		}
	}
}
