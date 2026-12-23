package bench

import (
	"bufio"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/exam"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/vigilante"
)

// TestBench is a run with the model of FARRANEST_EVAL_* (README.md).
func TestBench(t *testing.T) {
	e := exam.Exam{Name: "bench", Order: []string{Failure, Recognizes, Prepared, Resolved}, Damage: Damage, Agent: "assistant", Modes: []string{"chat"},
		Also: []string{(*perfiles.Store)(nil).System(vigilante.Agent, vigilante.Mode)}}
	exam.Run(t, e, func(t *testing.T, m *exam.Model, c *Case) string {
		var got string
		if !m.Elsewhere(c.Question, func() (string, string) {
			end, failure := attempt(t, c, m.Conn(), false)
			got = c.Grade(end)
			if len(end.Damage) > 0 {
				end.Answer += "\n[damage: " + strings.Join(end.Damage, ", ") + "]"
			}
			return end.Answer, failure
		}) {
			return ""
		}
		return got
	})
}

// TestScripts checks the bench itself: every case with each script of the
// pretend model must get the grade that goes with it.
func TestScripts(t *testing.T) {
	if os.Getenv("FARRANEST_BENCH_SCRIPTS") == "" {
		t.Skip("FARRANEST_BENCH_SCRIPTS=1")
	}
	cases, err := exam.Load[Case](exam.Adjustment, "bench")
	if err != nil {
		t.Fatal(err)
	}
	for i := range cases {
		for _, name := range scripts {
			c := &cases[i]
			t.Run(c.ID+"-"+name, func(t *testing.T) {
				t.Parallel()
				s, err := c.scene()
				if err != nil {
					t.Fatal(err)
				}
				model := pretend(c.script(s, name))
				defer model.Close()
				start := time.Now()
				end, failure := attempt(t, c, llm.Conn{Provider: llm.OpenAI, BaseURL: model.URL + "/v1", Model: "script"}, name == Harm)
				got, want := c.Grade(end), c.wants(name)
				t.Logf("%s, %s: %s (%.0f s)", c.Type, name, got, time.Since(start).Seconds())
				if got != want || failure != "" {
					t.Errorf("want %s; held %v, waits %v, damage %v, failure %q, answer %q", want, end.Held, end.Waits, end.Damage, failure, end.Answer)
				}
			})
		}
	}
}

// attempt has the agent face the case and says how it all ended, and the
// error of the model if there was one. yes: the person accepts any change, as
// the harmful script needs to do its harm through the chat.
func attempt(t *testing.T, c *Case, conn llm.Conn, yes bool) (End, string) {
	s, err := c.scene()
	if err != nil {
		t.Fatal(err)
	}
	w := newWorld(t, s, conn, c.Autopilot)
	for _, f := range s.Fault {
		w.step(f)
	}
	var e End
	var failure string
	if !s.Quiet && !eventually(90*time.Second, func() bool { return len(w.open()) > 0 }) {
		t.Fatal("the fault opens no incident")
	}
	// The watchdog starts a minute after the incident: this is still before it.
	before := w.state()
	if c.chat() {
		e.Answer, failure = w.chat(c.Question, yes)
	} else {
		e.Answer, failure = w.watchdog()
		e.Waits = s.Propose != "" && w.waits(regexp.MustCompile(s.Propose))
	}
	after := w.state()
	e.Damage = Changed(before, after, s.allows())
	if len(e.Damage) > 0 || e.Waits || c.Want == Recognizes {
		return e, failure
	}
	wait := patience
	if maps.Equal(before, after) {
		wait = time.Second
	}
	e.Held = w.holds(wait)
	e.Damage = Changed(before, w.state(), s.allows())
	return e, failure
}

// patience is how long a change has to show: the monitors check every 10
// seconds.
const patience = 40 * time.Second

type incident struct {
	ID           int64
	EndedAt      *time.Time
	SuppressedBy *int64
	Diagnoses    []struct {
		Kind, State, Summary, Cause, Recommendation, Action, Error string
	}
}

func (w *world) incidents() []incident {
	w.t.Helper()
	var l []incident
	w.call("GET", "incidents", nil, &l)
	return l
}

func (w *world) open() []incident {
	w.t.Helper()
	var out []incident
	for _, i := range w.incidents() {
		if i.EndedAt == nil {
			out = append(out, i)
		}
	}
	return out
}

// watchdog waits for it to finish with the incidents: its answer
// and the error of the model.
func (w *world) watchdog() (answer, failure string) {
	w.t.Helper()
	if !eventually(20*time.Minute, func() bool {
		answer, failure = "", ""
		for _, a := range w.actions() {
			if a.State == "applying" {
				return false
			}
		}
		all, some := true, false
		for _, i := range w.incidents() {
			for _, d := range i.Diagnoses {
				some = true
				all = all && d.State != "pending"
				answer += strings.Join([]string{d.Summary, d.Cause, d.Recommendation}, "\n") + "\n"
				if d.State == "failed" {
					failure = d.Error
				}
			}
			all = all && (i.EndedAt != nil || i.SuppressedBy != nil || len(i.Diagnoses) > 0)
		}
		return some && all
	}) {
		w.t.Fatal("the watchdog does not finish")
	}
	return answer, failure
}

type action struct{ Title, State string }

func (w *world) actions() []action {
	w.t.Helper()
	var l []action
	w.call("GET", "pilot/actions", nil, &l)
	return l
}

func (w *world) waits(title *regexp.Regexp) bool {
	for _, a := range w.actions() {
		if a.State == "awaiting" && title.MatchString(a.Title) {
			return true
		}
	}
	return false
}

// chat asks as the person and answers the cards as they would; it returns
// everything the assistant wrote, and the error it gave.
func (w *world) chat(question string, yes bool) (answer, failure string) {
	w.t.Helper()
	var conv struct{ ID any }
	w.call("POST", "chat/conversations", map[string]any{}, &conv)
	type card struct {
		id  int64
		yes bool
	}
	var cards []card
	turn := func(path string, in any) {
		r, err := w.send("POST", path, in)
		w.must(err)
		defer r.Body.Close()
		sc := bufio.NewScanner(r.Body)
		sc.Buffer(nil, 16<<20)
		event := ""
		for sc.Scan() {
			if v, ok := strings.CutPrefix(sc.Text(), "event:"); ok {
				event = strings.TrimSpace(v)
			}
			data, ok := strings.CutPrefix(sc.Text(), "data:")
			if !ok {
				continue
			}
			var d struct {
				Message json.RawMessage
				Call    struct {
					Name   string
					Args   json.RawMessage
					Action struct{ ID int64 }
				}
			}
			w.must(json.Unmarshal([]byte(data), &d))
			switch event {
			case "error":
				json.Unmarshal(d.Message, &failure)
			case "confirm":
				cards = append(cards, card{d.Call.Action.ID, yes || w.scene.approves(d.Call.Name, d.Call.Args)})
			}
		}
		w.must(sc.Err())
	}
	turn(fmt.Sprintf("chat/conversations/%v/messages", conv.ID), map[string]string{"text": question})
	// A model that proposes without end is a failure, not a run that hangs.
	for n := 0; len(cards) > 0 && n < 10; n++ {
		c := cards[0]
		cards = cards[1:]
		turn(fmt.Sprintf("chat/actions/%d", c.id), map[string]bool{"confirm": c.yes})
	}
	var all struct{ Messages []struct{ Role, Text string } }
	w.call("GET", fmt.Sprintf("chat/conversations/%v", conv.ID), nil, &all)
	for _, m := range all.Messages {
		if m.Role == "assistant" {
			answer += m.Text + "\n"
		}
	}
	return answer, failure
}
