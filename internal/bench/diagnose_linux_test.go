package bench

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/diagnose"
	"github.com/farravid/farranest/internal/exam"
	"github.com/farravid/farranest/internal/llm"
)

// proof is what the report of a failure must say, and in which of its parts.
type proof struct {
	About    []string `yaml:"about"`
	Abnormal []string `yaml:"abnormal"`
	Logs     []string `yaml:"logs"`
	Changes  []string `yaml:"changes"`
	LastDay  []string `yaml:"lastDay"`
	// Container is the one to ask about, when it is not that of the first
	// monitor. That monitor is not asked about then.
	Container string `yaml:"container"`
	// ByMonitor: only the monitor's report has it. An archived monitor is not
	// its container's any more.
	ByMonitor bool `yaml:"byMonitor"`
}

// The cause goes in abnormal when Farranest can know that it is one. When only
// the app's own words tell it, it goes in logs.
var proofs = map[string]proof{
	"recipes.yaml": {ByMonitor: true, About: []string{"archived: nothing checks it"}, Changes: []string{"by alex · Monitor “Recipes” archived"}},
	"search.yaml":  {Abnormal: []string{"lack of memory", "its memory limit is 24 MiB"}, Changes: []string{"compose.yaml was modified"}},
	"library.yaml": {Abnormal: []string{"401", "expects status 200"}, Changes: []string{"by alex · Monitor “Library” edited"}},
	"notes.yaml": {Abnormal: []string{"container 1:notes-cache · depends on: exited, exit code 137", "notes-cache · stopped, killed from outside"},
		Logs: []string{"can't connect to notes-cache:6379"}},
	"wiki.yaml":      {Abnormal: []string{"container 1:wiki · "}, Logs: []string{"config.yaml: ", "cannot unmarshal"}, Changes: []string{"wiki.yaml was modified"}},
	"photos.yaml":    {Logs: []string{"no space left on device"}},
	"bookmarks.yaml": {Abnormal: []string{"bookmarks · stopped, killed from outside"}},
	"budget.yaml":    {About: []string{"“Budget” · up since then", "budget · running"}},
	"forecast.yaml":  {Logs: []string{"402 Payment Required", "subscription ended on 2026-11-30"}},
	"tickets.yaml":   {Logs: []string{"every worker is busy"}},
	"magazine.yaml":  {LastDay: []string{"15 times, the first at ", "[error] Import of issue ", "29 times, the first at ", "[warn] Download "}},
}

// TestDiagnose breaks each homelab and asks the diagnose tool about it, without
// a model: what it returns must have the proof that points at the cause, and
// say that nothing is wrong when nothing is.
//
// Of the reserved cases it only tells how many reports are right and which
// parts were wrong, and it does not fail for them: their proofs are next to
// them, and the reports go to FARRANEST_EVAL_OUT, for whoever writes them.
func TestDiagnose(t *testing.T) {
	cases, want, secret := checked(t), proofs, os.Getenv("FARRANEST_EVAL_GROUP") == exam.Reserved
	if secret {
		l, err := exam.Load[Case](exam.Reserved, "bench")
		if err != nil {
			t.Fatal(err)
		}
		cases, want = nil, nil
		for i := range l {
			cases = append(cases, &l[i])
		}
		if err := strict(l[0].File("proofs.yaml"), &want); err != nil {
			t.Fatal(err)
		}
	}
	scenes := map[string]*Case{}
	for _, c := range cases {
		scenes[c.Scene] = c
	}
	for scene := range want {
		if scenes[scene] == nil {
			t.Errorf("%s has a proof and no case", scene)
		}
	}
	var mu sync.Mutex
	right, wrong := 0, map[string]int{}
	t.Run("scenes", func(t *testing.T) {
		for scene, c := range scenes {
			t.Run(scene, func(t *testing.T) {
				t.Parallel()
				p, ok := want[scene]
				if !ok {
					t.Fatal("this failure has no proof in proofs")
				}
				text, faults := diagnosed(t, c, p)
				if !secret {
					t.Log(text)
					for _, f := range faults {
						t.Error(f.ask + ": " + f.part + " " + f.text)
					}
					return
				}
				mu.Lock()
				defer mu.Unlock()
				parts := map[string]bool{}
				for _, f := range faults {
					parts[f.part] = true
					text += "\nWRONG " + f.ask + ": " + f.part + " " + f.text
				}
				for part := range parts {
					wrong[part]++
				}
				if len(faults) == 0 {
					right++
				}
				if dir := os.Getenv("FARRANEST_EVAL_OUT"); dir != "" {
					if err := os.WriteFile(filepath.Join(dir, c.ID+".txt"), []byte(text), 0o600); err != nil {
						t.Error(err)
					}
				}
			})
		}
	})
	if secret {
		t.Logf("%d of %d reserved cases have their proof; parts that were wrong, by cases: %v", right, len(scenes), wrong)
	}
}

// fault is what is wrong in a report, and in which of its parts.
type fault struct{ ask, part, text string }

// diagnosed breaks the homelab of a case and returns the reports about it.
func diagnosed(t *testing.T, c *Case, want proof) (text string, faults []fault) {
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
	monitor := w.monitors[s.Monitors[0].Name]
	asks := []string{"container=" + machine + ":" + cmp.Or(want.Container, s.Monitors[0].Service)}
	if want.Container == "" {
		asks = append(asks, fmt.Sprintf("monitor=%d", monitor))
	}
	if !s.Quiet {
		// The one of what is asked about. An incident can take up to 105
		// seconds to open.
		var id int64
		if !eventually(2*time.Minute, func() bool {
			for _, i := range w.open() {
				if want.Container != "" || i.MonitorID == monitor {
					id = i.ID
				}
			}
			return id != 0
		}) {
			t.Fatal("the fault opens no incident")
		}
		asks = append(asks, fmt.Sprintf("incident=%d", id))
	}
	for _, ask := range asks {
		bad := func(part, format string, a ...any) {
			faults = append(faults, fault{ask, part, fmt.Sprintf(format, a...)})
		}
		var rep diagnose.Report
		w.call("GET", "diagnose?"+ask, nil, &rep)
		b, _ := json.MarshalIndent(rep, "", "  ")
		text += ask + "\n" + string(b) + "\n"
		if n := len([]rune(string(b))); n > diagnose.MaxChars {
			bad("size", "%d characters", n)
		}
		if s.Quiet != (len(rep.Abnormal) == 0) {
			bad("abnormal", "%q", rep.Abnormal)
		}
		for _, e := range room(w, rep.Working) {
			bad("working", "%s", e)
		}
		if want.ByMonitor && !strings.HasPrefix(ask, "monitor") {
			continue
		}
		for _, part := range []struct {
			name       string
			want, said []string
		}{{"about", want.About, rep.About}, {"abnormal", want.Abnormal, rep.Abnormal}, {"logs", want.Logs, rep.Logs}, {"changes", want.Changes, rep.Changes}, {"errorsLast24h", want.LastDay, rep.LastDay}} {
			for _, p := range part.want {
				if !strings.Contains(strings.Join(part.said, "\n"), p) {
					bad(part.name, "without %q", p)
				}
			}
		}
	}
	return text, faults
}

var withRoom = regexp.MustCompile(`room in the disk at ([^;]+?)(?: and (\d+) more)?(?:;|$)`)

// room checks that only the disks that could be read are said to have room. The
// one that is full in photos.yaml is one that the agent may not see.
func room(w *world, working string) (wrong []string) {
	said := withRoom.FindStringSubmatch(working)
	if said == nil {
		return nil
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
		wrong = append(wrong, fmt.Sprintf("%d disks with room and only %d could be read", len(names)+more, len(read)))
	}
	for _, n := range names {
		if !read[n] {
			wrong = append(wrong, fmt.Sprintf("it says there is room at %s, which could not be read", n))
		}
	}
	return wrong
}
