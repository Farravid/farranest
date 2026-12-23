package llm

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// cutJSON reads what fit left of an object, and the note after it.
func cutJSON(t *testing.T, w string) (map[string]any, string) {
	t.Helper()
	var out map[string]any
	d := json.NewDecoder(strings.NewReader(w))
	if err := d.Decode(&out); err != nil {
		t.Fatalf("not JSON any more: %v\n%.300s", err, w)
	}
	return out, w[d.InputOffset():]
}

func TestFitKeepsTheEndOfALog(t *testing.T) {
	var lines []string
	for i := range 200 {
		lines = append(lines, fmt.Sprintf(`{"t":%d,"line":"line %d %s"}`, i, i, strings.Repeat("x", 100)))
	}
	w := fit(`{"lines":[` + strings.Join(lines, ",") + `],"truncated":true,"note":"older ones left out"}`)
	out, note := cutJSON(t, w)
	got := out["lines"].([]any)
	if len(w) > maxToolText+300 || len(got) < 50 || len(got) == 200 || out["truncated"] != true || out["note"] != "older ones left out" {
		t.Fatalf("%d bytes, %d lines, %v", len(w), len(got), note)
	}
	if last := got[len(got)-1].(map[string]any)["line"].(string); !strings.HasPrefix(last, "line 199 ") {
		t.Errorf("the newest line is gone: %.20s", last)
	}
	if want := fmt.Sprintf("the last %d of 200", len(got)); !strings.Contains(note, want) {
		t.Errorf("%q does not say %q", note, want)
	}
}

func TestFitSharesTheRoomAmongLists(t *testing.T) {
	list := func(n int) string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf(`{"pid":%d,"command":"%s"}`, i, strings.Repeat("c", 400)))
		}
		return "[" + strings.Join(out, ",") + "]"
	}
	out, note := cutJSON(t, fit(`{"total":90,"byCpu":`+list(40)+`,"byMemory":`+list(40)+`,"blocked":`+list(2)+`,"n":{"deep":`+list(40)+`},"id":12345678901234567890}`))
	cpu, mem, blocked, deep := out["byCpu"].([]any), out["byMemory"].([]any), out["blocked"].([]any), out["n"].(map[string]any)["deep"].([]any)
	if len(cpu) < 5 || len(mem) < 5 || len(deep) < 5 || len(blocked) != 2 || out["total"] != 90.0 {
		t.Errorf("%d, %d, %d, %d", len(cpu), len(mem), len(deep), len(blocked))
	}
	if cpu[0].(map[string]any)["pid"] != 0.0 || !strings.Contains(note, fmt.Sprintf("byCpu: the first %d of 40", len(cpu))) || strings.Contains(note, "blocked") {
		t.Error(note)
	}
}

func TestFitCutsALongText(t *testing.T) {
	file, _ := json.Marshal(map[string]any{"path": "/srv/a.yml", "content": strings.Repeat("a: \"ž\"\n", 9000), "zz": 1})
	w := fit(string(file))
	out, note := cutJSON(t, w)
	if c := out["content"].(string); len(w) > maxToolText+300 || len(c) < 5000 || !strings.HasPrefix(c, "a: \"ž\"\n") || out["path"] != "/srv/a.yml" || out["zz"] != 1.0 || !strings.Contains(note, "content: the first") {
		t.Errorf("%d bytes, %d of content, %q", len(w), len(c), note)
	}
	// Nothing to shorten: cut as text, never longer than the limit.
	var b strings.Builder
	b.WriteString(`{"a":0`)
	for i := range 3000 {
		fmt.Fprintf(&b, `,"key%d":%d`, i, i)
	}
	if w := fit(b.String() + "}"); len(w) > maxToolText+20 || !strings.HasSuffix(w, "(cut)") {
		t.Errorf("%d bytes, %q", len(w), w[len(w)-20:])
	}
}
