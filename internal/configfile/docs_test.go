package configfile

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
)

// The example people copy from the documentation is a valid file.
func TestDocsExample(t *testing.T) {
	if _, err := os.Stat("../../website"); errors.Is(err, fs.ErrNotExist) {
		t.Skip("the image build has no website/")
	}
	page, err := os.ReadFile("../../website/src/content/docs/configuration-as-code.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(page), "```yaml title=\"farranest.yaml\"\n")
	example, _, closed := strings.Cut(rest, "\n```")
	if !ok || !closed {
		t.Fatal("the page has no farranest.yaml example")
	}
	f, problems := Parse([]byte(example), nil)
	if len(problems) > 0 {
		t.Fatalf("%v", problems)
	}
	if len(f.Monitors) == 0 || f.Quiet == nil || f.Ntfy == nil || len(f.Channels) == 0 {
		t.Fatalf("the example no longer covers every section: %s", f.Summary())
	}
	// Every field the parser knows is in the tables of the page.
	for name := range only {
		if !strings.Contains(rest, "`"+name+"`") {
			t.Errorf("field %q is not documented", name)
		}
	}
}
