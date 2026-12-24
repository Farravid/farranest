package bench

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/diagnose"
	"github.com/farravid/farranest/internal/exam"
	"github.com/farravid/farranest/internal/llm"
)

// proof is what the report of a failure must say, and in which of its parts.
type proof struct {
	about, abnormal, logs, changes []string
}

// The cause goes in abnormal when Farranest can know that it is one. When only
// the app's own words tell it, it goes in logs.
var proofs = map[string]proof{
	"recipes.yaml": {about: []string{"archived: nothing checks it"}, changes: []string{"by alex · Monitor “Recipes” archived"}},
	"search.yaml":  {abnormal: []string{"lack of memory", "its memory limit is 24 MiB"}, changes: []string{"compose.yaml was modified"}},
	"library.yaml": {abnormal: []string{"401", "expects status 200"}, changes: []string{"by alex · Monitor “Library” edited"}},
	"notes.yaml": {abnormal: []string{"container 1:notes-cache · depends on: exited, exit code 137", "notes-cache · stopped, killed from outside"},
		logs: []string{"can't connect to notes-cache:6379"}},
	"wiki.yaml":      {abnormal: []string{"container 1:wiki · "}, logs: []string{"config.yaml: ", "cannot unmarshal"}, changes: []string{"wiki.yaml was modified"}},
	"photos.yaml":    {logs: []string{"no space left on device"}},
	"bookmarks.yaml": {abnormal: []string{"bookmarks · stopped, killed from outside"}},
	"budget.yaml":    {about: []string{"“Budget” · up since then", "budget · running"}},
	"forecast.yaml":  {logs: []string{"402 Payment Required", "subscription ended on 2026-11-30"}},
	"tickets.yaml":   {logs: []string{"every worker is busy"}},
}

// TestDiagnose breaks each homelab and asks the diagnose tool about it, without
// a model: what it returns must have the proof that points at the cause, and
// say that nothing is wrong when nothing is.
func TestDiagnose(t *testing.T) {
	asked := map[string]bool{}
	for _, c := range checked(t) {
		if asked[c.Scene] {
			continue
		}
		asked[c.Scene] = true
		t.Run(c.Scene, func(t *testing.T) {
			t.Parallel()
			want, ok := proofs[c.Scene]
			if !ok {
				t.Fatal("this failure has no proof in proofs")
			}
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
			asks := []string{fmt.Sprintf("monitor=%d", w.monitors[s.Monitors[0].Name]), "container=" + machine + ":" + s.Monitors[0].Service}
			if !s.Quiet {
				// An incident can take up to 105 seconds to open.
				if !eventually(2*time.Minute, func() bool { return len(w.open()) > 0 }) {
					t.Fatal("the fault opens no incident")
				}
				asks = append(asks, fmt.Sprintf("incident=%d", w.open()[0].ID))
			}
			for _, ask := range asks {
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
				room(t, w, rep.Working)
				if c.Scene == "recipes.yaml" && strings.HasPrefix(ask, "container") {
					continue // the archived monitor is not the container's any more
				}
				for _, part := range []struct {
					name       string
					want, said []string
				}{{"about", want.about, rep.About}, {"abnormal", want.abnormal, rep.Abnormal}, {"logs", want.logs, rep.Logs}, {"changes", want.changes, rep.Changes}} {
					for _, p := range part.want {
						if !strings.Contains(strings.Join(part.said, "\n"), p) {
							t.Errorf("%s: %s without %q", ask, part.name, p)
						}
					}
				}
			}
		})
	}
	for scene := range proofs {
		if !asked[scene] {
			t.Errorf("%s has a proof and no case", scene)
		}
	}
	// Those stay out of sight: only how many there are.
	reserved, err := exam.Load[Case](exam.Reserved, "bench")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d reserved cases are not checked here", len(reserved))
}

var withRoom = regexp.MustCompile(`room in the disk at ([^;]+?)(?: and (\d+) more)?(?:;|$)`)

// room checks that only the disks that could be read are said to have room. The
// one that is full in photos.yaml is one that the agent may not see.
func room(t *testing.T, w *world, working string) {
	t.Helper()
	said := withRoom.FindStringSubmatch(working)
	if said == nil {
		return
	}
	var d agentproto.LookDisk
	w.call("GET", "machines/"+machine+"/storage", nil, &d)
	read := map[string]bool{}
	for _, f := range d.Filesystems {
		if f.State == "ok" {
			read[f.Mount] = true
		}
	}
	names := strings.Split(said[1], ", ")
	more, _ := strconv.Atoi(said[2])
	if len(names)+more > len(read) {
		t.Errorf("%d disks with room and only %d could be read", len(names)+more, len(read))
	}
	for _, n := range names {
		if !read[n] {
			t.Errorf("it says there is room at %s, which could not be read", n)
		}
	}
}
