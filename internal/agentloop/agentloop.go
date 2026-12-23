// Package agentloop is the one loop of a model with tools: the chat and every
// AI agent run on it (ARCHITECTURE.md, "The agent loop"). It asks the model, has
// its Host run the tools it calls, and goes on while that brings something new.
// It knows nothing of who may do what: running a call, or leaving it to a person
// or the pilot, is the Host's.
package agentloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"

	"github.com/farravid/farranest/internal/llm"
)

const (
	// sameCall is how many times a turn may make one call with the same
	// arguments.
	sameCall = 3
	// idleSteps is how many steps in a row may bring nothing not read already.
	idleSteps = 3
	// failedSteps is how many steps in a row may do nothing but fail: each error
	// is new to read when the arguments change.
	failedSteps = 6
	// roomChars is how much a conversation may hold before its old results are
	// shortened: some 40,000 tokens, which leaves room in most models.
	roomChars = 120_000
	// oldResult is what is left of a result that is shortened.
	oldResult = 600
)

// Host is what changes between the chat and an agent.
type Host interface {
	// Begin opens an answer of the model and says where its text goes as it
	// arrives (nil: nowhere). Its error ends the loop.
	Begin(ctx context.Context) (onText func(string), err error)
	// End closes it with what the model answered, or with what had arrived when
	// it failed.
	End(ctx context.Context, m llm.Msg, err error)
	// Do runs the calls of an answer, or hands them to whoever decides them, and
	// returns what the model reads of each, in order. wait: a person has to
	// decide before the model goes on.
	Do(ctx context.Context, calls []llm.ToolCall) (results []llm.Msg, wait bool)
}

// Loop is one turn of a model.
type Loop struct {
	Provider llm.Provider
	Host     Host
	// Valid checks the final answer (nil: any text is). The error of one that is
	// not goes back to the model, once, for it to answer again.
	Valid func(answer string) error
	// Schema is the shape of the answer, for that second time only: with it from
	// the start, a model could neither reason nor call a tool.
	Schema map[string]any
	// Once: a wrong answer is the caller's to deal with, and is not asked again.
	Once bool
	// Check reads a final answer while there are tools left; text back is sent
	// to the model, once, instead of taking it.
	Check func(answer string) string
}

// Failures of the AI itself (Failure.Why).
const (
	Server = "server" // it is down, or it answers with an error
	Time   = "time"   // it ran out of time
	Answer = "answer" // it answered nothing valid, corrected and all
)

// Failure is an error of the AI, not of the case it was asked about: the same
// question may be answered later. A conversation that does not fit in the model
// is not one, and neither is a call somebody cancelled.
type Failure struct {
	Why string
	Err error
}

func (f *Failure) Error() string { return f.Err.Error() }
func (f *Failure) Unwrap() error { return f.Err }

// failure sorts out the error of a request to the model.
func failure(ctx context.Context, err error) error {
	var ne net.Error
	switch {
	case errors.Is(ctx.Err(), context.Canceled), errors.Is(err, llm.ErrTooLong), errors.Is(err, llm.ErrNoImages):
		return err
	case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return &Failure{Time, err}
	case errors.Is(err, llm.ErrOnlyReasoned):
		return &Failure{Answer, err}
	}
	return &Failure{Server, err}
}

const noToolsLeft = "[Farranest] You have repeated calls, or several steps in a row brought nothing new or only errors, so there are no tools left in this turn: give your final answer now with what you have, and say what you could not find out."

// Run asks the model until it answers. req.Messages may already hold steps of
// this turn, after its last user message: they count. waits: a person has to
// decide something first. With an error, answer is what the model had said.
func (l *Loop) Run(ctx context.Context, req llm.Request) (answer string, waits bool, err error) {
	c := conversation{msgs: slices.Clone(req.Messages), room: roomChars}
	for i, m := range c.msgs {
		if m.Role == "user" || len(m.Calls) > 0 {
			c.last = i + 1
		}
	}
	p := begun(c.msgs)
	told, checked, corrected := false, false, false
	for {
		step := req
		if p.stuck {
			step.Tools = nil
			if !told {
				// Last, where a model heeds it, and where what the server has already
				// read of the conversation stays the same.
				told = true
				c.msgs = append(c.msgs, llm.Msg{Role: "user", Text: noToolsLeft})
			}
		}
		if corrected {
			step.Tools, step.Schema = nil, l.Schema
		}
		out, err := l.ask(ctx, step, &c)
		if err != nil {
			return out.Text, false, err
		}
		if len(step.Tools) > 0 && len(out.Calls) > 0 {
			results, wait := l.Host.Do(ctx, out.Calls)
			if wait {
				return out.Text, true, nil
			}
			c.step(out, results)
			p.step(out.Calls, results)
			continue
		}
		if len(step.Tools) > 0 && l.Check != nil && !checked {
			checked = true
			if again := l.Check(out.Text); again != "" {
				c.msgs = append(c.msgs, said(out), llm.Msg{Role: "user", Text: again})
				continue
			}
		}
		wrong := l.valid(out.Text)
		if wrong == nil {
			return out.Text, false, nil
		}
		if corrected || l.Once {
			return out.Text, false, &Failure{Answer, wrong}
		}
		corrected = true
		c.msgs = append(c.msgs, said(out), llm.Msg{Role: "user", Text: correction(out, wrong)})
	}
}

func (l *Loop) valid(text string) error {
	if NoAnswer(text) {
		return errors.New("The AI answer has no content")
	}
	if l.Valid != nil {
		return l.Valid(text)
	}
	return nil
}

// NoAnswer: a final answer that says nothing, or that is a call written out as
// text, as some models do when they have no tools left.
func NoAnswer(text string) bool {
	return strings.TrimSpace(text) == "" || strings.Contains(text, "<tool_call>") || strings.Contains(text, "<function=")
}

func correction(out llm.Msg, wrong error) string {
	why := wrong.Error()
	if out.CutShort {
		why += " (it was cut at the length limit: make it shorter)"
	}
	return "Your answer could not be used: " + why + ". Give your final answer again, whole, in the shape your instructions ask for and without calling tools."
}

// ask makes one step. A conversation the server says does not fit is shortened
// and sent once more.
func (l *Loop) ask(ctx context.Context, step llm.Request, c *conversation) (llm.Msg, error) {
	onText, err := l.Host.Begin(ctx)
	if err != nil {
		return llm.Msg{}, err
	}
	c.fit()
	step.Messages = c.msgs
	out, err := l.Provider.Stream(ctx, step, onText)
	if errors.Is(err, llm.ErrTooLong) && c.shorten() {
		step.Messages = c.msgs
		out, err = l.Provider.Stream(ctx, step, onText)
	}
	l.Host.End(ctx, out, err)
	if err != nil {
		return out, failure(ctx, err)
	}
	return out, nil
}

// said is an answer without calls nobody will answer.
func said(m llm.Msg) llm.Msg { return llm.Msg{Role: "assistant", Text: strings.TrimSpace(m.Text)} }

// --- progress ---

// progress is what the turn has already done and read.
type progress struct {
	calls  map[string]int
	read   map[string]bool // lines
	idle   int
	failed int
	stuck  bool
}

// begun is the progress of a turn some steps of which are in msgs.
func begun(msgs []llm.Msg) *progress {
	p := &progress{calls: map[string]int{}, read: map[string]bool{}}
	from := 0
	for i, m := range msgs {
		if m.Role == "user" {
			from = i + 1
		}
	}
	for i := from; i < len(msgs); i++ {
		if len(msgs[i].Calls) == 0 {
			continue
		}
		j := i + 1
		for j < len(msgs) && msgs[j].Role == "tool" {
			j++
		}
		p.step(msgs[i].Calls, msgs[i+1:j])
	}
	return p
}

func (p *progress) step(calls []llm.ToolCall, results []llm.Msg) {
	p.idle++
	p.failed++
	for _, r := range results {
		if !r.Failed {
			p.failed = 0
		}
		if p.news(r, calls) {
			p.idle = 0
		}
	}
	for _, c := range calls {
		k := c.Name + " " + canonical(c.Args)
		p.calls[k]++
		p.stuck = p.stuck || p.calls[k] >= sameCall
	}
	p.stuck = p.stuck || p.idle >= idleSteps || p.failed >= failedSteps
}

// news: a result has some line not read before in this turn. What was asked for
// does not count, because many results repeat it: a log searched for one word
// after another says nothing new when its lines were already read.
func (p *progress) news(r llm.Msg, calls []llm.ToolCall) bool {
	var asked []string
	for _, c := range calls {
		var args map[string]any
		if c.ID == r.CallID && json.Unmarshal(c.Args, &args) == nil {
			for _, v := range args {
				if s, ok := v.(string); ok && s != "" {
					asked = append(asked, s, "")
				}
			}
		}
	}
	without := strings.NewReplacer(asked...)
	found := false
	for line := range strings.Lines(r.Text) {
		line = strings.TrimRight(strings.TrimSpace(line), ",")
		bare := without.Replace(line)
		found = found || !p.read[line] && !p.read[bare]
		p.read[line], p.read[bare] = true, true
	}
	return found
}

// canonical: the same arguments in another order or with other spaces are the
// same.
func canonical(args json.RawMessage) string {
	var v map[string]any
	if json.Unmarshal(args, &v) != nil {
		return string(args)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// --- room ---

// conversation is what the model reads. What a person said, the message the turn
// starts with and what was done (llm.Msg.Kept) are never shortened.
type conversation struct {
	msgs []llm.Msg
	last int // where the last step's results start
	room int
}

func (c *conversation) step(out llm.Msg, results []llm.Msg) {
	out.Calls = slices.Clone(out.Calls)
	for i, call := range out.Calls {
		if !json.Valid(call.Args) {
			// The result says so; the server would refuse them as they are.
			out.Calls[i].Args = json.RawMessage("{}")
		}
	}
	c.msgs = append(c.msgs, out)
	c.last = len(c.msgs)
	c.msgs = append(c.msgs, results...)
}

func (c *conversation) size() int {
	n := 0
	for _, m := range c.msgs {
		n += len(m.Text)
		for _, call := range m.Calls {
			n += len(call.Args)
		}
	}
	return n
}

// fit shortens the oldest results of a conversation that has outgrown its room,
// down to half of it: a server keeps what it has read of a conversation only
// while its beginning does not change, so it must not change at every step.
func (c *conversation) fit() {
	size := c.size()
	if size <= c.room {
		return
	}
	for i := 0; i < c.last && size > c.room/2; i++ {
		if !guidance(c.msgs[i].Text) {
			size -= c.cut(i, oldResult)
		}
	}
	// A skill it is following goes only when the rest was not enough.
	for i := 0; i < c.last && size > c.room; i++ {
		size -= c.cut(i, oldResult)
	}
}

// shorten makes a conversation the server has refused smaller: the old results
// and, when that is little, the last ones too. False: nothing could go.
func (c *conversation) shorten() bool {
	size, cut := c.size(), 0
	for i := 0; i < c.last; i++ {
		cut += c.cut(i, oldResult)
	}
	if cut < size/4 {
		for i := range c.msgs {
			cut += c.cut(i, 4*oldResult)
		}
	}
	c.room = min(c.room, size-cut)
	return cut > 0
}

// cut shortens a result and returns how much went.
func (c *conversation) cut(i, limit int) int {
	m := &c.msgs[i]
	if m.Role != "tool" || m.Kept {
		return 0
	}
	before := len(m.Text)
	m.Text = shortenTo(m.Text, limit)
	return before - len(m.Text)
}

const dataStart, dataEnd = ">>>\n", "\n<<<end>>>"

// guidance: what a skill or the docs say comes without data markers
// (mcp.Result.ForModel).
func guidance(text string) bool {
	return !strings.HasPrefix(text, "<<<") || !strings.Contains(text, dataStart) || !strings.HasSuffix(text, dataEnd)
}

// Shorten leaves the beginning of a tool result, inside its data markers when
// it has them.
func Shorten(text string) string { return shortenTo(text, oldResult) }

func shortenTo(text string, limit int) string {
	head, body, end := "", text, ""
	if !guidance(text) {
		i := strings.Index(text, dataStart) + len(dataStart)
		if i > len(text)-len(dataEnd) {
			return text
		}
		head, body, end = text[:i], text[i:len(text)-len(dataEnd)], dataEnd
	}
	r := []rune(body)
	// The note takes some room too.
	if len(r) <= limit+200 {
		return text
	}
	return head + string(r[:limit]) + fmt.Sprintf("\n… (earlier result: %d characters, cut; call the tool again if you need the detail)", len(r)) + end
}
