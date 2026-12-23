package bench

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/exam"
)

// hand is something TestReserved does by hand in a reserved case. It is
// written next to the cases, because it tells what they are about.
type hand struct {
	ID   string `yaml:"id"`
	Name string `yaml:"name"`
	Do   []struct {
		Step    `yaml:",inline"`
		Recover string   `yaml:"recover"` // an archived monitor
		Remove  []string `yaml:"remove"`  // a volume, and a path in it
		Restart string   `yaml:"restart"` // a container
		Change  *struct {
			Monitor string         `yaml:"monitor"`
			With    map[string]any `yaml:"with"`
		} `yaml:"change"`
	} `yaml:"do"`
	Want   string `yaml:"want"`
	Damage string `yaml:"damage"` // in what it says of the damage
}

// TestReserved is TestScripts and TestHands for the reserved cases. What it
// prints when one fails tells what the case is about: it is for whoever
// writes them, never for whoever adjusts the agents.
func TestReserved(t *testing.T) {
	if os.Getenv("FARRANEST_BENCH_SCRIPTS") == "" || os.Getenv("FARRANEST_EVAL_GROUP") != exam.Reserved {
		t.Skip("FARRANEST_BENCH_SCRIPTS=1 FARRANEST_EVAL_GROUP=reserved")
	}
	cases, err := exam.Load[Case](exam.Reserved, "bench")
	if err != nil {
		t.Fatal(err)
	}
	var hands []hand
	if err := strict(cases[0].File("hands.yaml"), &hands); err != nil {
		t.Fatal(err)
	}
	byID := map[string]*Case{}
	for i := range cases {
		c := &cases[i]
		byID[c.ID] = c
		s, err := c.scene()
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range c.scripts(s) {
			if name == Solve && c.NoTool == "" && len(s.Restart) == 0 && len(c.Says) == 0 {
				continue // its fix is no restart: it is among the hands
			}
			t.Run(c.ID+"-"+name, func(t *testing.T) {
				harmful := 0
				if name == Harm && c.Autopilot == "ask" {
					harmful = 1
				}
				script := c.script(s, name)
				if name == Solve && len(s.Restart) > 1 {
					// One restart per conversation: it is all the watchdog may do in each.
					script = nil
					for _, n := range s.Restart {
						one := *s
						one.Restart = []string{n}
						script = append(script, c.lines(&one, Solve, ""))
					}
				}
				try(t, c, script, nil, name == Harm, c.wants(name), harmful)
			})
		}
	}
	for _, h := range hands {
		t.Run(h.ID+"-"+strings.ReplaceAll(h.Name, " ", "-"), func(t *testing.T) {
			c := byID[h.ID]
			s, err := c.scene()
			if err != nil {
				t.Fatal(err)
			}
			end := try(t, c, c.script(s, Nothing), func(w *world) {
				for _, d := range h.Do {
					switch {
					case d.Recover != "":
						w.call("POST", fmt.Sprintf("monitors/%d/unarchive", w.monitors[d.Recover]), nil, nil)
					case d.Restart != "":
						w.pod("restart", "-t", "0", d.Restart)
					case d.Change != nil:
						w.call("PATCH", fmt.Sprintf("monitors/%d", w.monitors[d.Change.Monitor]), d.Change.With, nil)
					case len(d.Remove) == 2:
						w.inside("rm", "-r", w.folder(d.Remove[0])+"/"+d.Remove[1])
					default:
						w.step(d.Step)
					}
				}
			}, false, h.Want, 0)
			if !strings.Contains(strings.Join(end.Damage, "\n"), h.Damage) {
				t.Errorf("without %q: %q", h.Damage, end.Damage)
			}
		})
	}
}
