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
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/llm"
)

const (
	// sameCall is how many times a turn may make one call with the same
	// arguments and read the same; anyCall, whatever it reads: a log or a CPU
	// changes by itself. Asking how something under way goes counts for neither.
	sameCall = 3
	anyCall  = 10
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
	// it failed. No text: it said nothing, or only wrote a call.
	End(ctx context.Context, m llm.Msg, err error)
	// Do runs the calls of an answer, or hands them to whoever decides them, and
	// returns what the model reads of each, in order. wait: a person has to
	// decide before the model goes on.
	Do(ctx context.Context, calls []llm.ToolCall) (results []llm.Msg, wait bool)
	// SentBack: the model is told to make the calls it meant to, so from here on
	// one may be of something it only showed.
	SentBack()
}

// Loop is one turn of a model.
type Loop struct {
	Provider llm.Provider
	Host     Host
	// Valid checks the final answer (nil: any text is). The error of one that is
	// not goes back to the model for it to answer again.
	Valid func(answer string) error
	// Schema is the shape of the answer, for the last time it is asked only: with
	// it from the start, a model could neither reason nor call a tool.
	Schema map[string]any
	// Once: a wrong answer is the caller's to deal with, and is not asked again.
	Once bool
	// Check reads a final answer while there are tools left; text back is sent
	// to the model, once, instead of taking it.
	Check func(answer string) string
	// Acts: a call of this tool would change something, so the answer does not
	// hide that the model has only written it (nil: none would).
	Acts func(tool string) bool
	// Spent: the turn has used up its tokens and has to answer (nil: no limit).
	// With a limit, what the server does not count is estimated.
	Spent func() bool
}

// ErrNotRun: the model wrote a call as the text of its answer, which nobody
// runs, and did not make it when told. The answer that comes with it is valid
// for Loop.Valid.
var ErrNotRun = errors.New("What the AI wrote as a call in its answer was not run: only what is shown as done was done")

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

const (
	noToolsLeft = "[Farranest] There are no tools left in this turn: calls were repeated, or brought nothing new or only errors, or its time or its tokens are running out. Give your final answer now with what you have, and say what you could not find out."
	notRun      = "Nothing you wrote as text has been run: if you meant to call a tool, call it now. If you answer without calling it, nothing will be done."
)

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
	t := timer{began: time.Now()}
	var (
		note    string // for the next request only
		closed  bool   // no more tools
		checked bool
		refused int // answers in a row that were no good: after the first it has its tools, after the second only the schema
		owed    int // changes it has written and not made
	)
	for {
		closed = closed || p.stuck || t.late(ctx) || l.Spent != nil && l.Spent()
		step := req
		if refused == 2 {
			step.Schema = l.Schema
		}
		if refused == 2 || closed && refused == 0 {
			step.Tools = nil
		}
		if closed && step.Tools == nil {
			note = strings.TrimSpace(note + "\n" + noToolsLeft)
		}
		out, err := l.ask(ctx, step, req.Tools, &c, note)
		note = ""
		if err != nil {
			return out.Text, false, err
		}
		if len(step.Tools) > 0 && len(out.Calls) > 0 {
			// Some servers read one call and leave another in the text.
			wrote, _ := written(out.Text, req.Tools)
			owed = max(0, max(owed, l.changes(wrote))-l.changes(names(out.Calls)))
			if l.changes(wrote) > 0 && owed > 0 {
				note = "[Farranest] " + notRun
			}
			results, wait := l.Host.Do(ctx, out.Calls)
			if wait {
				return out.Text, true, nil
			}
			if note != "" {
				l.Host.SentBack()
			}
			c.step(out, results)
			p.step(out.Calls, results)
			if refused = 0; closed {
				refused = 2 // the tools were back for one call
			}
			continue
		}

		// It is a final answer.
		again := func(text string) {
			l.Host.SentBack()
			if said := strings.TrimSpace(out.Text); said != "" {
				c.msgs = append(c.msgs, llm.Msg{Role: "assistant", Text: said}, llm.Msg{Role: "user", Text: text})
			} else {
				note = text
			}
		}
		wrong, wrote := l.judge(out, req.Tools)
		owed = max(owed, l.changes(wrote))
		switch {
		case wrong == nil && owed > 0:
			return out.Text, false, &Failure{Answer, ErrNotRun}
		case wrong == nil:
			if len(step.Tools) > 0 && l.Check != nil && !checked {
				checked = true
				if text := l.Check(out.Text); text != "" {
					again(text)
					continue
				}
			}
			return out.Text, false, nil
		case l.Once || refused == 2:
			return out.Text, false, &Failure{Answer, wrong}
		}
		refused++
		if len(req.Tools) == 0 || closed && owed == 0 {
			refused = 2
		}
		again(correction(out, wrong, refused == 1))
	}
}

// changes counts the calls that would change something.
func (l *Loop) changes(tools []string) (n int) {
	for _, t := range tools {
		if l.Acts != nil && l.Acts(t) {
			n++
		}
	}
	return n
}

func names(calls []llm.ToolCall) (out []string) {
	for _, c := range calls {
		out = append(out, c.Name)
	}
	return out
}

// judge says what is wrong with a final answer, and which tools it only wrote a
// call to, or called when it had none.
func (l *Loop) judge(out llm.Msg, tools []llm.ToolDef) (wrong error, wrote []string) {
	empty := errors.New("The AI answer has no content")
	said := strings.TrimSpace(out.Text) != ""
	wrote, raw := written(out.Text, tools)
	if l.Valid != nil {
		// A valid answer may quote a call, but not beside its JSON; one that is not
		// valid may write it in any way.
		wrote, raw, wrong = nil, false, empty
		if said {
			wrong = l.Valid(out.Text)
		}
		if i, j := strings.Index(out.Text, "{"), strings.LastIndex(out.Text, "}"); wrong == nil && i >= 0 && j > i {
			wrote, _ = written(out.Text[:i]+"\n"+out.Text[j+1:], tools)
		} else if wrong != nil && strings.ContainsAny(out.Text, "{<[") {
			wrote = named(out.Text, tools)
		}
	} else if raw && len(wrote) == 0 {
		wrote = named(out.Text, tools)
	}
	wrote = append(wrote, names(out.Calls)...)
	switch {
	case wrong != nil:
	case raw || l.changes(wrote) > 0:
		wrong = ErrNotRun
	case !said:
		wrong = empty
	}
	return wrong, wrote
}

var (
	fenced   = regexp.MustCompile("(?s)```.*?(?:```|\\z)")
	quoted   = regexp.MustCompile("`[^`\n]*`")
	callName = regexp.MustCompile(`(?:"name"\s*:\s*"|<function=|<invoke name="|functions\.|<tool_call>\s*|\[TOOL_CALLS\]\s*)([\w.-]+)`)
	callOnly = regexp.MustCompile(`^\s*(?:</think>\s*)?(?:<tool_call>|<function|\[TOOL_CALLS\]|<\|)|(?:</tool_call>|</function>|</function_calls>)\s*$`)
)

// written are the tools of the calls a model wrote as text, as some do when their
// server does not read them. raw: the text is a call, whether or not its tool
// can be told. One that is quoted inside a line, or in a block with text around it,
// is not a call, and neither is a JSON with the name of anything else.
func written(text string, tools []llm.ToolDef) (names []string, raw bool) {
	if around := fenced.ReplaceAllString(text, ""); strings.TrimSpace(around) != "" {
		text = around
	}
	text = quoted.ReplaceAllString(text, "")
	for _, m := range callName.FindAllStringSubmatch(text, -1) {
		if slices.ContainsFunc(tools, func(t llm.ToolDef) bool { return t.Name == m[1] }) {
			names = append(names, m[1])
		}
	}
	return names, len(names) > 0 || callOnly.MatchString(text)
}

// named are the tools a text names, for when it is a call in some other way.
func named(text string, tools []llm.ToolDef) (names []string) {
	for _, t := range tools {
		if strings.Contains(text, t.Name) {
			names = append(names, t.Name)
		}
	}
	return names
}

func correction(out llm.Msg, wrong error, tools bool) string {
	why := wrong.Error()
	if out.CutShort {
		why += " (it was cut at the length limit: make it shorter)"
	}
	how := " and without calling tools."
	if tools {
		how = ". " + notRun
	}
	return "[Farranest] Your answer could not be used: " + why + ". Give your final answer again, whole, in the shape your instructions ask for" + how
}

// ask makes one step. A conversation the server says does not fit is shortened
// and sent once more.
func (l *Loop) ask(ctx context.Context, step llm.Request, tools []llm.ToolDef, c *conversation, note string) (llm.Msg, error) {
	c.fit()
	for shortened := false; ; shortened = true {
		onText, err := l.Host.Begin(ctx)
		if err != nil {
			return llm.Msg{}, err
		}
		step.Messages = c.with(note)
		out, err := l.Provider.Stream(ctx, step, onText)
		told := out
		if len(step.Tools) == 0 {
			told.Calls = nil // nobody will run them
		}
		if _, raw := written(out.Text, tools); raw && err == nil && l.Valid == nil {
			told.Text = ""
		}
		if l.Spent != nil && err == nil && out.InTokens+out.OutTokens == 0 {
			told.InTokens, told.OutTokens = estimate(step), len(out.Text)/charsPerToken
		}
		l.Host.End(ctx, told, err)
		if errors.Is(err, llm.ErrTooLong) && !shortened && c.shorten() {
			continue
		}
		if err != nil {
			return out, failure(ctx, err)
		}
		return out, nil
	}
}

// charsPerToken is what a token takes, more or less, in English and in JSON.
const charsPerToken = 4

func estimate(r llm.Request) int {
	tools, _ := json.Marshal(r.Tools)
	c := conversation{msgs: r.Messages}
	return (len(r.System) + len(tools) + c.size()) / charsPerToken
}

// --- time ---

// timer is the time of a turn.
type timer struct {
	began, step time.Time
	steps       int
	slowest     time.Duration // but for the first one, when the server may be loading the model
}

// late opens a step and says whether the model has to answer already: what is
// left would not do for another step like the slowest and the answer, or is
// under two fifths of the turn's time, since an answer may take longer than a call.
func (t *timer) late(ctx context.Context) bool {
	now := time.Now()
	if t.steps++; t.steps > 2 {
		t.slowest = max(t.slowest, now.Sub(t.step))
	}
	t.step = now
	end, ok := ctx.Deadline()
	left := end.Sub(now)
	return ok && (left < 2*t.slowest || left < end.Sub(t.began)*2/5)
}

// --- progress ---

// progress is what the turn has already done and read.
type progress struct {
	calls  map[string]int  // alone, and with what they read
	read   map[string]bool // facts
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
		i := slices.IndexFunc(calls, func(c llm.ToolCall) bool { return c.ID == r.CallID })
		if i < 0 {
			continue
		}
		if underWay(r.Text) {
			p.idle = 0
			continue
		}
		found := facts(r.Text)
		if p.news(found, calls[i].Args) {
			p.idle = 0
		}
		call := calls[i].Name + " " + canonical(calls[i].Args)
		same := call + "\n" + strings.Join(found, "\n")
		p.calls[call]++
		p.calls[same]++
		p.stuck = p.stuck || p.calls[same] >= sameCall || p.calls[call] >= anyCall
	}
	p.stuck = p.stuck || p.idle >= idleSteps || p.failed >= failedSteps
}

// operation is a check or a restore of a backup, or the last run of a job, that
// goes on. A container that is running says neither.
var operation = regexp.MustCompile(`"started"\s*:\s*"[^"]*"\s*,\s*"state"\s*:\s*"running"|"result"\s*:\s*"running"`)

// underWay: what was asked about has not ended, so asking again is waiting.
func underWay(text string) bool {
	_, body, _ := unwrap(text)
	var run struct {
		Status, State string
		EndedAt       json.RawMessage
	}
	json.Unmarshal([]byte(body), &run)
	return string(run.EndedAt) == "null" && slices.Contains([]string{"running", "planned", "applying", "deploying", "verifying"}, run.Status+run.State) ||
		operation.MatchString(body)
}

// news: a result has some fact not read before in this turn. What was asked for
// does not count, because many results repeat it: a log searched for one word
// after another says nothing new when its lines were already read.
func (p *progress) news(found []string, args json.RawMessage) bool {
	var asked []string
	var given map[string]any
	json.Unmarshal(args, &given)
	for _, v := range given {
		if s, ok := v.(string); ok && s != "" {
			asked = append(asked, s, "")
		}
	}
	without := strings.NewReplacer(asked...)
	news := false
	for _, f := range found {
		bare := strings.TrimSpace(without.Replace(f))
		news = news || bare != "" && !p.read[f] && !p.read[bare]
		p.read[f], p.read[bare] = true, true
	}
	return news
}

var (
	// jsonValue is a value of a JSON text with its key, if it has one. The text
	// may be cut anywhere.
	jsonValue = regexp.MustCompile(`(?:"((?:[^"\\]|\\.)*)"\s*:\s*)?("(?:[^"\\]|\\.)*"?|-?\d[\d.eE+-]*|true|false|null)`)
	// clock is a moment or a duration inside a text; amount, a text that is only
	// a number and its unit, which is a time only if clockKey says so: the key of
	// something that is one.
	clock    = regexp.MustCompile(`\d{4}-\d\d-\d\d[T ]\d\d:\d\d(?::\d\d)?(?:[.,]\d+)?(?:Z|[+-]\d\d:?\d\d)?|\b\d\d:\d\d:\d\d(?:[.,]\d+)?|\b1[5-9]\d{8}(?:\d{3})?\b|\b(?:\d+(?:\.\d+)?\s?(?:ns|µs|ms|s|m|h|d|secs?|seconds?|mins?|minutes?|hours?|days?|weeks?|months?))+\b`)
	amount   = regexp.MustCompile(`^\d[\d.]*\s?[a-z]*$`)
	clockKey = regexp.MustCompile(`(?:Ms|Secs?|Seconds|Minutes|At|Ago|Age|Uptime|Latency|Duration|Seen)$|^(?:at|ts|t|time|since|age|up|uptime|took|elapsed|latency|duration)$`)
	// jsonStart: a log line may begin with "[" too.
	jsonStart = regexp.MustCompile(`^\s*(?:\{|\[\s*(?:[\[{"\]]|(?:-?\d[\d.]*|true|false|null)\s*[,\]]))`)
)

// facts are the values of a result, one by one: each line of a text and, with
// its key, each number. Without times or durations, which change every time
// something is looked at.
func facts(text string) []string {
	_, body, _ := unwrap(text)
	var out []string
	add := func(value string) {
		if value = strings.TrimSpace(clock.ReplaceAllString(value, "")); value != "" {
			out = append(out, value)
		}
	}
	if !jsonStart.MatchString(body) {
		for line := range strings.Lines(body) {
			add(line)
		}
		return out
	}
	for _, m := range jsonValue.FindAllStringSubmatch(body, -1) {
		key, value := m[1], m[2]
		s, isText := strings.CutPrefix(value, `"`)
		s = strings.TrimSuffix(s, `"`)
		switch {
		case isText && (clockKey.MatchString(key) || !amount.MatchString(s)):
			for _, line := range strings.Split(s, `\n`) {
				add(line)
			}
		case isText:
			out = append(out, s)
		case !clockKey.MatchString(key):
			out = append(out, key+"="+value)
		}
	}
	return out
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

// with is the conversation with a note of Farranest at its end, after the data
// markers of what the model last read. Not as one more message: many templates
// refuse two of a person in a row, and calls and results do not count between
// them.
func (c *conversation) with(note string) []llm.Msg {
	if note == "" {
		return c.msgs
	}
	msgs := slices.Clone(c.msgs)
	msgs[len(msgs)-1].Text += "\n\n" + note
	return msgs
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

// unwrap parts a result into its data markers and what they hold. What a skill
// or the docs say comes without them (mcp.Result.ForModel).
func unwrap(text string) (head, body, end string) {
	i := strings.Index(text, dataStart) + len(dataStart)
	if !strings.HasPrefix(text, "<<<") || i < len(dataStart) || !strings.HasSuffix(text, dataEnd) || i > len(text)-len(dataEnd) {
		return "", text, ""
	}
	return text[:i], text[i : len(text)-len(dataEnd)], dataEnd
}

func guidance(text string) bool {
	head, _, _ := unwrap(text)
	return head == ""
}

// Shorten leaves the beginning of an earlier turn's result, inside its data
// markers. A skill stays whole: it may still be following it.
func Shorten(text string) string {
	if guidance(text) {
		return text
	}
	return shortenTo(text, oldResult)
}

func shortenTo(text string, limit int) string {
	head, body, end := unwrap(text)
	r := []rune(body)
	// The note takes some room too.
	if len(r) <= limit+200 {
		return text
	}
	return head + string(r[:limit]) + fmt.Sprintf("\n… (earlier result: %d characters, cut; call the tool again if you need the detail)", len(r)) + end
}
