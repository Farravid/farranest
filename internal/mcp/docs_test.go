package mcp

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// The page lists every tool with the permissions that allow it.
func TestDocsListEveryTool(t *testing.T) {
	b, err := os.ReadFile("../../website/src/content/docs/mcp-tools.md")
	if err != nil {
		t.Fatal(err)
	}
	page := string(b)
	for _, tool := range Tools {
		who := "`" + strings.Join(tool.Scopes, "` or `") + "`"
		if tool.PersonOnly {
			who = "signed-in administrator"
		}
		row := fmt.Sprintf("| `%s` | %s | %s |", tool.Name, tool.Title, who)
		if !strings.Contains(page, row+"\n") {
			t.Errorf("mcp-tools.md lacks this row:\n%s", row)
		}
	}
	if rows := strings.Count(page, "\n| `"); rows != len(Tools) {
		t.Errorf("mcp-tools.md has %d rows and there are %d tools", rows, len(Tools))
	}
}
