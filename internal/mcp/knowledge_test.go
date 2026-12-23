package mcp

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/knowledge"
)

var namedTool = regexp.MustCompile(`\b[a-z]+(_[a-z]+)+\b`)

// notTools are the words with an underscore in the skills that are not tools.
var notTools = map[string]bool{"network_mode": true, "mem_limit": true}

func TestSkillsNameRealTools(t *testing.T) {
	know := &knowledge.Store{Dir: filepath.Join(t.TempDir(), "none")}
	skills := map[string]bool{}
	for _, k := range know.Skills() {
		skills[k.Name] = true
	}
	for _, k := range know.Skills() {
		names := namedTool.FindAllString(k.Text, -1)
		for _, n := range names {
			if find(n) == nil && !notTools[n] {
				t.Errorf("%s names %s, which is not a tool", k.Name, n)
			}
		}
		if len(names) == 0 {
			t.Errorf("%s names no tool", k.Name)
		}
		for _, m := range regexp.MustCompile(`[Rr]ead the skill ([a-z-]+)( or ([a-z-]+))?`).FindAllStringSubmatch(k.Text, -1) {
			if !skills[m[1]] || m[3] != "" && !skills[m[3]] {
				t.Errorf("%s: %q is not there", k.Name, m[0])
			}
		}
	}
}

// What a skill says of the tools and of the other skills, where it was once wrong.
func TestSkillsSendToWhatCanAnswer(t *testing.T) {
	know := &knowledge.Store{Dir: filepath.Join(t.TempDir(), "none")}
	text := map[string]string{}
	for _, k := range know.Skills() {
		text[k.Name] = k.Text
	}
	// list_units has services only: a timer is in search_units.
	if s := text["overdue-backup"]; strings.Contains(s, "list_units") || !strings.Contains(s, "search_units with type `timer`") {
		t.Error("overdue-backup does not look for the timer where it is")
	}
	if !strings.Contains(fmt.Sprint(find("search_units").Params), "timer") {
		t.Error("search_units has no type timer")
	}
	if s := text["app-down"]; !strings.Contains(s, "except for the fix of a failed update") || !strings.Contains(text["failed-update"], "propose_update_fix") {
		t.Error("app-down and failed-update disagree on who edits a compose file")
	}
}

func TestCatalogIsInTheToolThatReadsSkills(t *testing.T) {
	s := &Server{Doer: &fakeDoer{}, Catalog: func() string { return "Skills:\n- app-down: x" }}
	for _, ti := range s.ToolsFor(readKey) {
		if has := strings.Contains(ti.Description, "- app-down: x"); has != (ti.Name == "read_knowledge") {
			t.Errorf("%s: catalog %v", ti.Name, has)
		}
	}
}

func TestOnlyKnowledgeIsGuidance(t *testing.T) {
	for _, tl := range Tools {
		if tl.Trusted && !strings.HasSuffix(tl.Name, "_knowledge") {
			t.Errorf("%s is trusted", tl.Name)
		}
	}
	status := 200
	s := &Server{Doer: &fakeDoer{handle: func(string, string, any) (int, any) {
		return status, map[string]any{"text": "Look at the log.", "error": "x", "message": "bad"}
	}}}
	read := func(name string, params map[string]any) string {
		res, err := s.Invoke(context.Background(), readKey, name, params)
		if err != nil {
			t.Fatal(err)
		}
		return res.ForModel(name)
	}
	if got := read("read_knowledge", map[string]any{"ref": "app-down"}); got != "Look at the log." {
		t.Fatalf("read as %q", got)
	}
	if got := read("list_machines", nil); !strings.HasPrefix(got, "<<<untrusted_data") {
		t.Fatalf("not marked: %q", got)
	}
	status = 404
	if got := read("read_knowledge", map[string]any{"ref": "app-down"}); !strings.HasPrefix(got, "<<<untrusted_data") {
		t.Fatalf("an error as guidance: %q", got)
	}
}
