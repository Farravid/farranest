package bench

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/diagnose"
	"github.com/farravid/farranest/internal/llm"
)

// TestDiagnose breaks each homelab and asks the diagnose tool about it, without
// a model: what it returns must have the proof that points at the cause, and
// say that nothing is wrong when nothing is.
func TestDiagnose(t *testing.T) {
	proofs := map[string][]string{
		"recipes.yaml":   {"archived: nothing checks it", "by alex · Monitor “Recipes” archived"},
		"search.yaml":    {"lack of memory", "its memory limit is 24 MiB", "compose.yaml was modified"},
		"library.yaml":   {"401", "expects status 200", "by alex · Monitor “Library” edited"},
		"notes.yaml":     {"container 1:notes-cache · depends on: exited, exit code 137", "notes-cache · stopped, killed from outside", "can't connect to notes-cache:6379"},
		"wiki.yaml":      {"config.yaml: ", "cannot unmarshal", "wiki.yaml was modified"},
		"photos.yaml":    {"no space left on device"},
		"bookmarks.yaml": {"bookmarks · stopped, killed from outside"},
		"budget.yaml":    {"“Budget” · up since then", "budget · running"},
		"forecast.yaml":  {"402 Payment Required", "subscription ended on 2026-11-30"},
		"tickets.yaml":   {"every worker is busy"},
	}
	for _, c := range checked(t) {
		proof := proofs[c.Scene]
		if proof == nil {
			continue // another case has asked about the same homelab
		}
		delete(proofs, c.Scene)
		t.Run(c.Scene, func(t *testing.T) {
			t.Parallel()
			s, err := c.scene()
			if err != nil {
				t.Fatal(err)
			}
			model := pretend(lines{Text: teapot})
			defer model.Close()
			w := newWorld(t, s, llm.Conn{Provider: llm.OpenAI, BaseURL: model.URL + "/v1", Model: "script"}, "never")
			for _, f := range s.Fault {
				w.step(f)
			}
			var asks []string
			if s.Quiet {
				asks = append(asks, fmt.Sprintf("monitor=%d", w.monitors[s.Monitors[0].Name]))
			} else {
				if !eventually(90*time.Second, func() bool { return len(w.open()) > 0 }) {
					t.Fatal("the fault opens no incident")
				}
				asks = append(asks, fmt.Sprintf("incident=%d", w.open()[0].ID))
			}
			asks = append(asks, "container="+machine+":"+s.Monitors[0].Service)
			for i, ask := range asks {
				var rep diagnose.Report
				w.call("GET", "diagnose?"+ask, nil, &rep)
				b, _ := json.MarshalIndent(rep, "", "  ")
				t.Logf("%s\n%s", ask, b)
				if len([]rune(string(b))) > diagnose.MaxChars {
					t.Errorf("%d characters", len([]rune(string(b))))
				}
				if s.Quiet != (len(rep.Abnormal) == 0) {
					t.Errorf("%s: abnormal %q", ask, rep.Abnormal)
				}
				all := strings.Join(append(append(append(append(rep.Abnormal, rep.About...), rep.Logs...), rep.Changes...), rep.Working), "\n")
				for _, p := range proof {
					// The archived monitor is not the container's any more.
					if !strings.Contains(all, p) && !(i > 0 && c.Scene == "recipes.yaml") {
						t.Errorf("%s: without %q", ask, p)
					}
				}
			}
		})
	}
	if len(proofs) > 0 {
		t.Errorf("without a case: %v", proofs)
	}
}
