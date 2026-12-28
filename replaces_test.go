package farranest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The list of tools Farranest replaces lives in one JSON file: the README must
// say the same, and each comparison table must earn it.
func TestReplacesList(t *testing.T) {
	read := func(path string) string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	var list []struct{ Name, Does, Feature, Page string }
	if err := json.Unmarshal([]byte(read("website/src/data/replaces.json")), &list); err != nil {
		t.Fatal(err)
	}

	var want, pages []string
	for _, r := range list {
		want = append(want, r.Name+"|"+r.Does+"|"+r.Page)
		pages = append(pages, r.Page)
	}
	_, section, _ := strings.Cut(read("README.md"), "## What it replaces")
	section, _, _ = strings.Cut(section, "\n## ")
	var got []string
	for _, m := range regexp.MustCompile(`(?m)^\| ([^|]+) \| ([^|]+) \| \[Comparison\]\([^)]*/compare/([a-z-]+)/\)`).FindAllStringSubmatch(section, -1) {
		got = append(got, m[1]+"|"+m[2]+"|"+m[3])
	}
	if !slices.Equal(got, want) {
		t.Errorf("README table:\n%q\nreplaces.json:\n%q", got, want)
	}

	files, err := filepath.Glob("website/src/content/docs/compare/*.md")
	if err != nil {
		t.Fatal(err)
	}
	row := regexp.MustCompile(`(?m)^\|[^|]+\| (Yes|Partial|No) \|`)
	for _, f := range files {
		page, body := strings.TrimSuffix(filepath.Base(f), ".md"), read(f)
		says, listed := strings.Contains(body, "\n**Replaces ["), slices.Contains(pages, page)
		if says != listed {
			t.Errorf("%s: says it replaces = %v, listed in replaces.json = %v", f, says, listed)
		}
		if !listed {
			continue
		}
		does, all := 0, row.FindAllStringSubmatch(body, -1)
		for _, m := range all {
			if m[1] != "No" {
				does++
			}
		}
		if 2*does <= len(all) {
			t.Errorf("%s: %d of %d rows are Yes or Partial, not a majority", f, does, len(all))
		}
		pages = slices.DeleteFunc(pages, func(p string) bool { return p == page })
	}
	if len(pages) > 0 {
		t.Errorf("no comparison page for %q", pages)
	}
}
