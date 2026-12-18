package farranest

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The AI workflows read text written by outsiders and run tests with a write
// token. They may push only their own branches, and the ones that run code
// read issue comments only from maintainers.
func TestAIWorkflowsPushOnlyOwnBranches(t *testing.T) {
	files, _ := filepath.Glob(".github/workflows/*.yml")
	if len(files) == 0 {
		t.Fatal("no workflows found")
	}
	push := regexp.MustCompile(`Bash\(git push[^)]*\)`)
	own := regexp.MustCompile(`^Bash\(git push (-u )?origin (claude/\*|ai/(issue|repro)-\$\{\{ github\.event\.issue\.number \}\})\)$`)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		for _, m := range push.FindAllString(s, -1) {
			if !own.MatchString(m) {
				t.Errorf("%s allows %s", f, m)
			}
		}
		// claude.yml (mention mode) gets its context from the action itself;
		// only maintainers can start it.
		ai := strings.HasPrefix(filepath.Base(f), "ai-")
		if ai && strings.Contains(s, "contents: write") && (strings.Contains(s, "gh issue view:*") || strings.Contains(s, "--comments")) {
			t.Errorf("%s runs code with a write token and reads every issue comment", f)
		}
	}
}
