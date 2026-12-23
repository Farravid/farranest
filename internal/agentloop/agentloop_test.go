package agentloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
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

var ask = llm.Request{System: "S", Messages: []llm.Msg{{Role: "user", Text: "what fails?"}}, Tools: []llm.ToolDef{{Name: "look"}}}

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
	h := &memory{do: func(llm.ToolCall) llm.Msg { n++; return llm.Msg{Text: fmt.Sprint("always new ", n)} }}
	s, out, err := run(t, Loop{Host: h}, calls("look", `{"a":1,"b":2}`), calls("look", `{"b":2, "a":1}`), calls("look", `{"a":1,"b":2}`), says("I could not"))
	if err != nil || out != "I could not" || len(s.reqs) != 4 {
		t.Fatalf("%q %v after %d steps", out, err, len(s.reqs))
	}
	if last(s).Tools != nil || !strings.Contains(last(s).Messages[len(last(s).Messages)-1].Text, "no tools left") || s.reqs[2].Tools == nil {
		t.Fatal("the tools must go on the step after the third call, and the model be told")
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
	// Only two bring something: the log itself and the first search that finds
	// nothing.
	if s, out, err := run(t, Loop{Host: h}, search); err != nil || out != "it runs out of memory" || len(s.reqs) != 8 {
		t.Fatalf("%q %v after %d steps", out, err, len(s.reqs))
	}
}

// Without tools, some models write the call as text: that is no answer.
func TestCallWrittenAsText(t *testing.T) {
	s, out, err := run(t, Loop{}, says("<tool_call>\n<function=look>\n</function>\n</tool_call>"), says("the disk"))
	if err != nil || out != "the disk" || len(s.reqs) != 2 {
		t.Fatalf("%q %v after %d steps", out, err, len(s.reqs))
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
	s, out, err := run(t, Loop{Valid: valid, Schema: schema}, calls("look", `{}`), says("it is the disk"), says("{}"))
	if err != nil || out != "{}" || len(s.reqs) != 3 {
		t.Fatalf("%q %v after %d steps", out, err, len(s.reqs))
	}
	if s.reqs[0].Schema != nil || s.reqs[1].Schema != nil || last(s).Schema == nil || last(s).Tools != nil {
		t.Fatal("the schema goes with the second answer only, and without tools")
	}
	ms := last(s).Messages
	if n := len(ms); ms[n-2].Text != "it is the disk" || ms[n-1].Role != "user" || !strings.Contains(ms[n-1].Text, "the summary is missing") {
		t.Fatalf("%+v", ms)
	}
	// Once only, and it is the AI's failure.
	s, out, err = run(t, Loop{Valid: valid}, says("no"))
	var f *Failure
	if !errors.As(err, &f) || f.Why != Answer || err.Error() != "the summary is missing" || out != "no" || len(s.reqs) != 2 {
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
	if h.ended != 4 {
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
