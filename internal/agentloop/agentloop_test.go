package agentloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/farravid/farranest/internal/llm"
)

// script is a model that gives its answers in turn, the last one for ever.
type script struct {
	steps []func(llm.Request) (llm.Msg, error)
	reqs  []llm.Request
}

func (s *script) Stream(_ context.Context, r llm.Request, _ func(string)) (llm.Msg, error) {
	r.Messages = append([]llm.Msg{}, r.Messages...)
	s.reqs = append(s.reqs, r)
	return s.steps[min(len(s.reqs), len(s.steps))-1](r)
}

func says(text string) func(llm.Request) (llm.Msg, error) {
	return func(llm.Request) (llm.Msg, error) { return llm.Msg{Role: "assistant", Text: text}, nil }
}

func fails(err error) func(llm.Request) (llm.Msg, error) {
	return func(llm.Request) (llm.Msg, error) { return llm.Msg{}, err }
}

func calls(name, args string) func(llm.Request) (llm.Msg, error) {
	return func(llm.Request) (llm.Msg, error) {
		return llm.Msg{Role: "assistant", Calls: []llm.ToolCall{{ID: "c", Name: name, Args: json.RawMessage(args)}}}, nil
	}
}

// memory is a host that answers every call with do.
type memory struct {
	do    func(c llm.ToolCall) llm.Msg
	wait  bool
	begun int
	ended int
}

func (m *memory) Begin(context.Context) (func(string), error) { m.begun++; return nil, nil }
func (m *memory) SentBack()                                   {}
func (m *memory) End(context.Context, llm.Msg, error)         { m.ended++ }
func (m *memory) Do(_ context.Context, cs []llm.ToolCall) (out []llm.Msg, wait bool) {
	for _, c := range cs {
		r := llm.Msg{Text: llm.Wrap(c.Name, "read "+string(c.Args))}
		if m.do != nil {
			r = m.do(c)
		}
		r.Role, r.CallID, r.Name = "tool", c.ID, c.Name
		out = append(out, r)
	}
	return out, m.wait
}

var ask = llm.Request{System: "S", Messages: []llm.Msg{{Role: "user", Text: "what fails?"}}, Tools: []llm.ToolDef{{Name: "look"}, {Name: "restart"}}}

func run(t *testing.T, l Loop, steps ...func(llm.Request) (llm.Msg, error)) (*script, string, error) {
	t.Helper()
	s := &script{steps: steps}
	l.Provider = s
	if l.Host == nil {
		l.Host = &memory{}
	}
	out, _, err := l.Run(context.Background(), ask)
	return s, out, err
}

func last(s *script) llm.Request { return s.reqs[len(s.reqs)-1] }

func TestGoesOnWhileItLearns(t *testing.T) {
	var steps []func(llm.Request) (llm.Msg, error)
	for i := range 15 {
		steps = append(steps, calls("look", fmt.Sprintf(`{"page":%d}`, i)))
	}
	s, out, err := run(t, Loop{}, append(steps, says("the disk"))...)
	if err != nil || out != "the disk" || len(s.reqs) != 16 || last(s).Tools == nil || last(s).System != "S" {
		t.Fatalf("%q %v after %d steps", out, err, len(s.reqs))
	}
}

func TestSameCallThreeTimes(t *testing.T) {
	n := 0
	// The time in it is not another result.
	h := &memory{do: func(c llm.ToolCall) llm.Msg {
		n++
		return llm.Msg{Text: llm.Wrap(c.Name, fmt.Sprintf(`{"state":"down","at":"2026-12-24T10:00:%02dZ","tookMs":%d}`, n, 40+n))}
	}}
	s, out, err := run(t, Loop{Host: h}, calls("look", `{"a":1,"b":2}`), calls("look", `{"b":2, "a":1}`), calls("look", `{"a":1,"b":2}`), says("I could not"))
	if err != nil || out != "I could not" || len(s.reqs) != 4 {
		t.Fatalf("%q %v after %d steps", out, err, len(s.reqs))
	}
	ms := last(s).Messages
	if end := ms[len(ms)-1]; last(s).Tools != nil || end.Role != "tool" || !strings.HasPrefix(end.Text, s.reqs[3].Messages[2].Text[:20]) ||
		!strings.Contains(end.Text, "<<<end>>>\n\n[Farranest] There are no tools left") || s.reqs[2].Tools == nil {
		t.Fatalf("the tools must go on the step after the third call, and the model be told: %+v", ms)
	}
}

// Asking again how something goes is not repeating itself while it moves.
func TestSameCallThatChanges(t *testing.T) {
	states := []string{"pulling", "stopping", "recreating", "checking", "succeeded"}
	i := 0
	h := &memory{do: func(c llm.ToolCall) llm.Msg {
		i++
		return llm.Msg{Text: llm.Wrap(c.Name, `{"id":1,"state":"`+states[i-1]+`"}`)}
	}}
	poll := calls("get_update", `{"id":1}`)
	if s, _, _ := run(t, Loop{Host: h}, poll, poll, poll, poll, poll, says("updated")); len(s.reqs) != 6 || last(s).Tools == nil {
		t.Fatalf("cut after %d steps", len(s.reqs))
	}
}

// A log read whole and then in ever smaller pieces, as tools return it.
func TestNothingNewInSmallerPieces(t *testing.T) {
	var log []map[string]any
	for i := range 40 {
		log = append(log, map[string]any{"time": fmt.Sprintf("2026-12-24T10:00:%02dZ", i), "line": fmt.Sprintf("step %d", i)})
	}
	h := &memory{do: func(c llm.ToolCall) llm.Msg {
		var a struct{ Lines int }
		json.Unmarshal(c.Args, &a)
		b, _ := json.MarshalIndent(map[string]any{"lines": log[len(log)-a.Lines:]}, "", "  ")
		return llm.Msg{Text: llm.Wrap(c.Name, string(b))}
	}}
	n := 41
	s, _, err := run(t, Loop{Host: h}, func(r llm.Request) (llm.Msg, error) {
		if n--; r.Tools == nil {
			return says("ok")(r)
		}
		return calls("look", fmt.Sprintf(`{"lines":%d}`, n))(r)
	})
	if err != nil || len(s.reqs) != 5 {
		t.Fatalf("%v after %d steps", err, len(s.reqs))
	}
}

func TestFacts(t *testing.T) {
	for in, want := range map[string]string{
		`{"state":"up","cpu":12.5,"ok":true,"none":null}`:                                           "up|cpu=12.5|ok=true|none=null",
		`{"at":"2026-12-24T10:00:00.5+01:00","tookMs":40,"startedAt":1798106400000,"up":"3 hours"}`: "",
		`{"text":"10:00:01 one\ntwo took 1m2.5s\nsaid \"no\""}`:                                     `one|two took|said \"no\"`,
		`["a","a <b>",3]`:                                         `a|a <b>|=3`,
		`{"text":"cut in the mid`:                                 "cut in the mid",
		"plain\n  text 2 of 3 \n":                                 "plain|text 2 of 3",
		`{"tag":"2026-12-24","n":"5m"}`:                           "2026-12-24|5m",
		`{"memLimit":"512m","retention":"7d","bytes":1700000000}`: "512m|7d|bytes=1700000000",
		`{"lastSeen":"3 days","age":3}`:                           "",
		"[ERROR] disk full\n[INFO] retry":                         "[ERROR] disk full|[INFO] retry",
	} {
		if got := strings.Join(facts(llm.Wrap("look", in)), "|"); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

// A model that is slow, or slower at each step, keeps time for its answer.
func TestAnswersInTime(t *testing.T) {
	for name, slow := range map[string]func(step int) time.Duration{
		"steady":        func(int) time.Duration { return 20 * time.Second },
		"very slow":     func(int) time.Duration { return 55 * time.Second },
		"slower":        func(i int) time.Duration { return time.Duration(10+5*i) * time.Second },
		"slow to start": func(i int) time.Duration { return max(80*time.Second-time.Duration(i)*70*time.Second, 5*time.Second) },
	} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
			defer cancel()
			n := 0
			s := &script{steps: []func(llm.Request) (llm.Msg, error){func(r llm.Request) (llm.Msg, error) {
				select {
				case <-ctx.Done():
					return llm.Msg{}, ctx.Err()
				case <-time.After(slow(n)):
				}
				if n++; r.Tools == nil {
					return says("the disk")(r)
				}
				return calls("look", fmt.Sprintf(`{"n":%d}`, n))(r)
			}}}
			out, _, err := (&Loop{Provider: s, Host: &memory{}}).Run(ctx, ask)
			if err != nil || out != "the disk" || len(s.reqs) < 2 {
				t.Errorf("%s: %q %v after %d steps", name, out, err, len(s.reqs))
			}
		})
	}
}

func TestSpentAnswers(t *testing.T) {
	n := 0
	l := Loop{Spent: func() bool { return n >= 4 }}
	s, out, err := run(t, l, func(r llm.Request) (llm.Msg, error) {
		if n++; r.Tools == nil {
			return says("the disk")(r)
		}
		return calls("look", fmt.Sprintf(`{"n":%d}`, n))(r)
	})
	if err != nil || out != "the disk" || len(s.reqs) != 5 {
		t.Fatalf("%q %v after %d steps", out, err, len(s.reqs))
	}
}

func TestNothingNewThreeSteps(t *testing.T) {
	h := &memory{do: func(llm.ToolCall) llm.Msg { return llm.Msg{Text: "nothing"} }}
	i := 0
	other := func(r llm.Request) (llm.Msg, error) {
		i++
		if r.Tools == nil {
			return says("no idea")(r)
		}
		return calls("look", fmt.Sprintf(`{"n":%d}`, i))(r)
	}
	// The first one is new.
	if s, out, err := run(t, Loop{Host: h}, other); err != nil || out != "no idea" || len(s.reqs) != 5 {
		t.Fatalf("%q %v after %d steps", out, err, len(s.reqs))
	}
}

// Searching what was already read for one word after another brings nothing new,
// although each result repeats the word.
func TestSearchingInCircles(t *testing.T) {
	log := []string{"loading 16 of 40", "killed", "loading 17 of 40"}
	words := []string{"", "16", "17", "18", "19", "20", "21", "22"}
	h := &memory{do: func(c llm.ToolCall) llm.Msg {
		var a struct{ Query string }
		json.Unmarshal(c.Args, &a)
		found := []string{}
		for _, l := range log {
			if strings.Contains(l, a.Query) {
				found = append(found, l)
			}
		}
		b, _ := json.MarshalIndent(map[string]any{"query": a.Query, "lines": found}, "", " ")
		return llm.Msg{Text: llm.Wrap(c.Name, string(b))}
	}}
	i := 0
	search := func(r llm.Request) (llm.Msg, error) {
		if i++; r.Tools == nil {
			return says("it runs out of memory")(r)
		}
		return calls("look", fmt.Sprintf(`{"query":%q}`, words[i-1]))(r)
	}
	// Only the log itself brings something.
	if s, out, err := run(t, Loop{Host: h}, search); err != nil || out != "it runs out of memory" || len(s.reqs) != 5 {
		t.Fatalf("%q %v after %d steps", out, err, len(s.reqs))
	}
}

const (
	hermes = "I will restart it.\n<tool_call>\n{\"name\":\"restart\",\"arguments\":{}}\n</tool_call>"
	qwen   = "<tool_call>\n<function=look>\n</function>\n</tool_call>"
)

// Some models write a call as text: nobody has run it, and they are told, with
// the tools to make it.
func TestCallWrittenAsText(t *testing.T) {
	acts := Loop{Acts: func(tool string) bool { return tool == "restart" }}
	s, out, err := run(t, acts, says(hermes), calls("restart", `{}`), says("restarted"))
	if err != nil || out != "restarted" || len(s.reqs) != 3 || s.reqs[1].Tools == nil {
		t.Fatalf("%q %v after %d steps", out, err, len(s.reqs))
	}
	if ms := s.reqs[1].Messages; ms[len(ms)-1].Role != "user" || !strings.Contains(ms[len(ms)-1].Text, "has been run") {
		t.Errorf("%+v", ms)
	}
	// An action that is written again, or that it stops talking about, was not done.
	for name, c := range map[string]struct {
		end   string
		steps int
	}{"again": {hermes, 5}, "forgotten": {"I have restarted it", 3}} {
		s, _, err = run(t, acts, says(hermes), calls("look", `{}`), says(c.end))
		var f *Failure
		if !errors.As(err, &f) || f.Why != Answer || !errors.Is(err, ErrNotRun) || len(s.reqs) != c.steps {
			t.Errorf("%s: %v after %d steps", name, err, len(s.reqs))
		}
	}
	// It can do without something it only wanted to read.
	if s, out, err = run(t, acts, says(qwen), says("the disk")); err != nil || out != "the disk" || s.reqs[1].Tools == nil {
		t.Errorf("%q %v", out, err)
	}
}

// With the tools gone, an action still gets its one chance, whether it is
// written or called; something to read does not.
func TestCallWithNoToolsLeft(t *testing.T) {
	same := calls("look", `{}`)
	acts := Loop{Acts: func(tool string) bool { return tool == "restart" }}
	for name, act := range map[string]func(llm.Request) (llm.Msg, error){"written": says(hermes), "called": calls("restart", `{}`)} {
		s, out, err := run(t, acts, same, same, same, act, calls("restart", `{}`), says("restarted"))
		if err != nil || out != "restarted" || len(s.reqs) != 6 || s.reqs[3].Tools != nil || s.reqs[4].Tools == nil || last(s).Tools != nil {
			t.Errorf("%s: %q %v after %d steps", name, out, err, len(s.reqs))
		}
	}
	for name, read := range map[string]func(llm.Request) (llm.Msg, error){"written": says(qwen), "called": same} {
		s, out, err := run(t, acts, same, same, same, read, says("the disk"))
		if err != nil || out != "the disk" || len(s.reqs) != 5 || last(s).Tools != nil {
			t.Errorf("%s: %q %v after %d steps", name, out, err, len(s.reqs))
		}
	}
}

// Talking about a call is not writing one.
func TestAnswerAboutACall(t *testing.T) {
	for _, text := range []string{
		"Your llama.cpp log prints <tool_call> because the server runs without --jinja. Add it.",
		"Send this to /mcp:\n```json\n{\"method\":\"tools/call\",\"params\":{\"name\":\"restart\",\"arguments\":{}}}\n```\nIt needs a token.",
		"The template writes this:\n```\n<tool_call>\n{\"name\":\"get_weather\"}\n</tool_call>\n```\nso it needs --jinja.",
	} {
		if s, out, err := run(t, Loop{Acts: func(string) bool { return true }}, says(text)); err != nil || out != text || len(s.reqs) != 1 {
			t.Errorf("%q %v after %d steps", out, err, len(s.reqs))
		}
	}
}

// Many templates refuse two messages of a person with no answer between them.
func TestRolesAlternate(t *testing.T) {
	same := calls("look", `{}`)
	for name, steps := range map[string][]func(llm.Request) (llm.Msg, error){
		"no tools left": {same, same, same, says("ok")},
		"empty":         {says(""), says("ok")},
		"empty at last": {same, same, same, says(""), says("ok")},
		"wrong":         {says(qwen), same, says("ok")},
	} {
		s, _, err := run(t, Loop{}, steps...)
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		for _, r := range s.reqs {
			person := false
			for _, m := range r.Messages {
				if m.Role == "user" && person {
					t.Errorf("%s: %+v", name, r.Messages)
				}
				if m.Role == "user" || m.Role == "assistant" && len(m.Calls) == 0 {
					person = m.Role == "user"
				}
			}
		}
	}
}

// Errors that change with the arguments are always new, and lead nowhere.
func TestNothingButErrors(t *testing.T) {
	n, works := 0, 0
	h := &memory{do: func(llm.ToolCall) llm.Msg { return llm.Msg{Text: fmt.Sprint("Error ", n), Failed: n != works} }}
	guess := func(r llm.Request) (llm.Msg, error) {
		if n++; r.Tools == nil {
			return says("no idea")(r)
		}
		return calls("look", fmt.Sprintf(`{"n":%d}`, n))(r)
	}
	if s, out, err := run(t, Loop{Host: h}, guess); err != nil || out != "no idea" || len(s.reqs) != 7 {
		t.Fatalf("%q %v after %d steps", out, err, len(s.reqs))
	}
	n, works = 0, 5
	if s, _, _ := run(t, Loop{Host: h}, guess); len(s.reqs) != 12 {
		t.Fatalf("one that works starts the count again: %d steps", len(s.reqs))
	}
}

// The chat goes on with a turn after the person decides: what was done before
// counts.
func TestTurnUnderWay(t *testing.T) {
	r := ask
	r.Messages = append([]llm.Msg{}, ask.Messages...)
	for range 3 {
		r.Messages = append(r.Messages, llm.Msg{Role: "assistant", Calls: []llm.ToolCall{{ID: "x", Name: "look", Args: json.RawMessage(`{}`)}}},
			llm.Msg{Role: "tool", CallID: "x", Text: "r"})
	}
	s := &script{steps: []func(llm.Request) (llm.Msg, error){says("done")}}
	if _, _, err := (&Loop{Provider: s, Host: &memory{}}).Run(context.Background(), r); err != nil || s.reqs[0].Tools != nil {
		t.Fatalf("%v, tools %v", err, s.reqs[0].Tools)
	}
	// In an earlier turn, it does not.
	r.Messages = append(r.Messages, llm.Msg{Role: "user", Text: "and now?"})
	s = &script{steps: s.steps}
	if (&Loop{Provider: s, Host: &memory{}}).Run(context.Background(), r); s.reqs[0].Tools == nil {
		t.Fatal("no tools in a new turn")
	}
}

func TestWaitsForThePerson(t *testing.T) {
	s := &script{steps: []func(llm.Request) (llm.Msg, error){calls("restart", `{}`)}}
	h := &memory{wait: true}
	_, waits, err := (&Loop{Provider: s, Host: h}).Run(context.Background(), ask)
	if !waits || err != nil || len(s.reqs) != 1 || h.begun != 1 || h.ended != 1 {
		t.Fatalf("waits %v, %v, %d steps", waits, err, len(s.reqs))
	}
}

func TestInvalidAnswerIsCorrected(t *testing.T) {
	schema := map[string]any{"type": "object"}
	valid := func(a string) error {
		if a != "{}" {
			return errors.New("the summary is missing")
		}
		return nil
	}
	s, out, err := run(t, Loop{Valid: valid, Schema: schema}, calls("look", `{}`), says("it is the disk"), says("the disk"), says("{}"))
	if err != nil || out != "{}" || len(s.reqs) != 4 {
		t.Fatalf("%q %v after %d steps", out, err, len(s.reqs))
	}
	if s.reqs[2].Schema != nil || s.reqs[2].Tools == nil || last(s).Schema == nil || last(s).Tools != nil {
		t.Fatal("first with its tools, and then with the schema alone")
	}
	ms := last(s).Messages
	if n := len(ms); ms[n-2].Text != "the disk" || ms[n-1].Role != "user" || !strings.Contains(ms[n-1].Text, "the summary is missing") {
		t.Fatalf("%+v", ms)
	}
	// Twice only, and it is the AI's failure.
	s, out, err = run(t, Loop{Valid: valid}, says("no"))
	var f *Failure
	if !errors.As(err, &f) || f.Why != Answer || err.Error() != "the summary is missing" || out != "no" || len(s.reqs) != 3 {
		t.Fatalf("%q %v after %d steps", out, err, len(s.reqs))
	}
	if s, _, err = run(t, Loop{Valid: valid, Once: true}, says("no")); err == nil || len(s.reqs) != 1 {
		t.Fatalf("%v after %d steps", err, len(s.reqs))
	}
	// Saying nothing is no answer, whoever checks it.
	if s, out, err = run(t, Loop{}, says(" "), says("hello")); err != nil || out != "hello" || len(s.reqs) != 2 {
		t.Fatalf("%q %v after %d steps", out, err, len(s.reqs))
	}
}

func TestTooLongIsShortenedOnce(t *testing.T) {
	big := strings.Repeat("log line ", 1000)
	h := &memory{do: func(c llm.ToolCall) llm.Msg {
		return llm.Msg{Text: llm.Wrap(c.Name, string(c.Args)+big), Kept: c.Name == "restart"}
	}}
	tooLong := fmt.Errorf("%w (HTTP 400)", llm.ErrTooLong)
	s, out, err := run(t, Loop{Host: h}, calls("restart", `{}`), calls("look", `{"n":1}`), calls("look", `{"n":2}`), fails(tooLong), says("the disk"))
	if err != nil || out != "the disk" || len(s.reqs) != 5 {
		t.Fatalf("%q %v after %d steps", out, err, len(s.reqs))
	}
	refused, again := s.reqs[3].Messages, last(s).Messages
	if again[0].Text != "what fails?" || again[2].Text != refused[2].Text {
		t.Error("the question or the action's result was shortened")
	}
	if a := again[4].Text; len(a) > 1000 || !strings.HasPrefix(a, "<<<untrusted_data") || !strings.HasSuffix(a, "<<<end>>>") || !strings.Contains(a, "cut") {
		t.Errorf("the old result: %.80q… %d bytes", a, len(a))
	}
	if again[6].Text != refused[6].Text {
		t.Error("the last result was shortened with room to spare")
	}
	if h.ended != 5 { // the refused one too
		t.Errorf("%d steps told", h.ended)
	}

	// It does not fit either: that is the case's fault, not the AI's.
	s, _, err = run(t, Loop{Host: h}, calls("look", `{}`), fails(tooLong))
	var f *Failure
	if !errors.Is(err, llm.ErrTooLong) || errors.As(err, &f) || len(s.reqs) != 3 {
		t.Fatalf("%v after %d steps", err, len(s.reqs))
	}
	// With nothing to shorten it is not sent again.
	if s, _, err = run(t, Loop{}, fails(tooLong)); err == nil || len(s.reqs) != 1 {
		t.Fatalf("%v after %d steps", err, len(s.reqs))
	}
}

// The results read before a card count as old ones, but the last ones do not.
func TestTurnUnderWayMakesRoom(t *testing.T) {
	r := ask
	var big string
	for i := range 12 {
		big = llm.Wrap("look", fmt.Sprint(i)+strings.Repeat("log line ", 5000))
		r.Messages = append(r.Messages[:len(r.Messages):len(r.Messages)], llm.Msg{Role: "assistant", Calls: []llm.ToolCall{{ID: "x", Name: "look", Args: json.RawMessage(fmt.Sprintf(`{"n":%d}`, i))}}},
			llm.Msg{Role: "tool", CallID: "x", Text: big})
	}
	s := &script{steps: []func(llm.Request) (llm.Msg, error){says("done")}}
	(&Loop{Provider: s, Host: &memory{}}).Run(context.Background(), r)
	if ms := s.reqs[0].Messages; len(ms[2].Text) > 1000 || ms[len(ms)-1].Text != big {
		t.Fatalf("the first result has %d characters, the last %d", len(ms[2].Text), len(ms[len(ms)-1].Text))
	}
}

// A skill comes without data markers. It outlives older data, and goes too when
// the server refuses the conversation.
func TestGuidanceIsShortenedLast(t *testing.T) {
	skill := strings.Repeat("look at the log. ", 500)
	h := &memory{do: func(c llm.ToolCall) llm.Msg {
		if c.Name == "read_knowledge" {
			return llm.Msg{Text: skill}
		}
		return llm.Msg{Text: llm.Wrap(c.Name, string(c.Args)+strings.Repeat("x", 11_000))}
	}}
	steps := []func(llm.Request) (llm.Msg, error){calls("read_knowledge", `{"ref":"app-down"}`)}
	for i := range 14 {
		steps = append(steps, calls("look", fmt.Sprintf(`{"n":%d}`, i)))
	}
	steps = append(steps, fails(fmt.Errorf("%w (HTTP 400)", llm.ErrTooLong)), says("ok"))
	s, out, err := run(t, Loop{Host: h}, steps...)
	if err != nil || out != "ok" {
		t.Fatal(out, err)
	}
	refused, again := s.reqs[len(s.reqs)-2].Messages, last(s).Messages
	if refused[2].Text != skill || len(refused[4].Text) > 1000 {
		t.Errorf("before: the skill has %d characters, the first result %d", len(refused[2].Text), len(refused[4].Text))
	}
	if got := again[2].Text; len(got) > 1000 || !strings.HasPrefix(got, "look at the log.") || strings.Contains(got, "<<<") {
		t.Errorf("after: the skill is %.80q… %d characters", got, len(got))
	}
}

func TestOldResultsMakeRoom(t *testing.T) {
	h := &memory{do: func(c llm.ToolCall) llm.Msg {
		return llm.Msg{Text: llm.Wrap(c.Name, string(c.Args)+strings.Repeat("x", 11_000))}
	}}
	var steps []func(llm.Request) (llm.Msg, error)
	for i := range 14 {
		steps = append(steps, calls("look", fmt.Sprintf(`{"n":%d}`, i)))
	}
	s, _, err := run(t, Loop{Host: h}, append(steps, says("ok"))...)
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range s.reqs {
		size := 0
		for _, m := range r.Messages {
			size += len(m.Text)
		}
		if size > roomChars || i > 0 && len(r.Messages[len(r.Messages)-1].Text) < 11_000 {
			t.Fatalf("request %d has %d bytes, and its last result %d", i, size, len(r.Messages[len(r.Messages)-1].Text))
		}
	}
}

func TestFailures(t *testing.T) {
	for _, c := range []struct {
		err error
		why string
	}{
		{errors.New("connection refused"), Server},
		{context.DeadlineExceeded, Time},
		{llm.ErrOnlyReasoned, Answer},
		{llm.ErrNoImages, ""},
	} {
		_, _, err := run(t, Loop{}, fails(c.err))
		var f *Failure
		if got := errors.As(err, &f); got != (c.why != "") || got && f.Why != c.why || !errors.Is(err, c.err) {
			t.Errorf("%v: %#v", c.err, err)
		}
	}
	// Somebody left: nobody failed.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := &script{steps: []func(llm.Request) (llm.Msg, error){fails(context.Canceled)}}
	_, _, err := (&Loop{Provider: s, Host: &memory{}}).Run(ctx, ask)
	if f := (*Failure)(nil); err == nil || errors.As(err, &f) {
		t.Errorf("cancelled: %v", err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	<-ctx.Done()
	s = &script{steps: []func(llm.Request) (llm.Msg, error){fails(errors.New("read: closed"))}}
	_, _, err = (&Loop{Provider: s, Host: &memory{}}).Run(ctx, ask)
	if f := (*Failure)(nil); !errors.As(err, &f) || f.Why != Time {
		t.Errorf("out of time: %v", err)
	}
}

func TestArgumentsThatAreNotJSON(t *testing.T) {
	s, _, err := run(t, Loop{}, calls("look", `{"a":`), says("ok"))
	if err != nil || string(last(s).Messages[1].Calls[0].Args) != "{}" {
		t.Fatalf("%v %+v", err, last(s).Messages)
	}
}
