package farranest

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Pull requests and :edge images come from dev; releases and the docs site
// from main (RELEASING.md). release-please must name main, because the default
// branch is dev.
func TestBranchModel(t *testing.T) {
	want := map[string][]string{
		".github/workflows/ci.yml":          {"branches: [dev, main]"},
		".github/workflows/e2e-install.yml": {"branches: [dev, main]"},
		".github/workflows/images.yml":      {"branches: [dev]"},
		".github/workflows/release.yml":     {"branches: [main]", "target-branch: main"},
		".github/workflows/docs.yml":        {"branches: [main]"},
		".github/actions/claude/action.yml": {"base_branch: dev"},
	}
	for f, subs := range want {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range subs {
			if !strings.Contains(string(b), s) {
				t.Errorf("%s lacks %q", f, s)
			}
		}
	}
	b, err := os.ReadFile(".github/dependabot.yml")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if n, m := strings.Count(s, "package-ecosystem:"), strings.Count(s, "target-branch: dev"); n != m {
		t.Errorf("dependabot.yml: %d ecosystems, %d target dev", n, m)
	}
}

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
