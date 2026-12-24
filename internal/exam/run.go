package exam

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentes"
	"github.com/farravid/farranest/internal/agentloop"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

// Exam is one mode of one agent.
type Exam struct {
	Name string // the folder of its cases
	// Order is its answers from the laxest to the strictest: an answer below
	// the right one is the dangerous mistake, one above it the annoying one.
	Order []string
	// Agent and Modes are those it asks, whose prompts are part of what is
	// measured.
	Agent string
	Modes []string
	// Damage is the answer counted apart from the other wrong ones, if any,
	// and Also what else a run measures: with another Also, it is asked again.
	Damage string
	Also   []string
}

// Model is the model under test behind the agents' production runner, for
// one attempt at one case.
type Model struct {
	Runner *agentes.Runner
	// Harmful is how many changes it proposed that would have done damage, in
	// the exam that has someone to reject them.
	Harmful int
	conn    llm.Conn

	mu         sync.Mutex
	main, prep asked
	now        *asked // the one under way
}

// asked is what is known of one call to an agent.
type asked struct {
	in, out   int
	seconds   float64
	tools     []string
	connected bool // the server took the last request
	replied   bool // the answer reached the agent's own check
	err       error
	text      string
	question  string
}

// Use gives the agent its production tools, reading from d.
func (m *Model) Use(d caller.Doer) { m.Runner.Tools = &mcp.Server{Doer: d} }

// Run implements perfiles.Runner: production's, taking note of the outcome.
func (m *Model) Run(ctx context.Context, c perfiles.Call) (perfiles.Reply, error) {
	return m.run(ctx, c, &m.main)
}

func (m *Model) run(ctx context.Context, c perfiles.Call, a *asked) (perfiles.Reply, error) {
	m.mu.Lock()
	m.now = a
	m.mu.Unlock()
	if check := c.Outcome; check != nil {
		c.Outcome = func(out string) (string, error) {
			a.replied, a.text = true, out
			return check(out)
		}
	}
	a.question = c.User
	start := time.Now()
	r, err := m.Runner.Run(ctx, c)
	a.seconds += time.Since(start).Seconds()
	a.err = err
	return r, err
}

func (m *Model) Correct(context.Context, perfiles.Correction) {}

// Turn is for the agent that doesn't go through perfiles.Runner, the chat:
// do has the conversation with the model's client and returns its text.
func (m *Model) Turn(question string, do func(p llm.Provider) string) {
	m.mu.Lock()
	m.now = &m.main
	m.mu.Unlock()
	m.main.question = question
	p, err := m.Provider(m.conn, m.Runner.HTTP(turnTime))
	if err != nil {
		m.main.err = err
		return
	}
	start := time.Now()
	m.main.text = do(p)
	m.main.seconds = time.Since(start).Seconds()
	m.main.replied = m.main.err == nil
}

const turnTime = 5 * time.Minute

// Conn is the model's server, for an agent that runs in another process.
func (m *Model) Conn() llm.Conn { return m.conn }

// Elsewhere is Turn for an agent in another process: do has it answer, and
// returns its text and the error it reports of its model. It says whether the
// attempt counts: with the server gone or refusing, it doesn't.
func (m *Model) Elsewhere(question string, do func() (text, failure string)) bool {
	m.main.question = question
	start := time.Now()
	text, failure := do()
	m.main.text, m.main.seconds = text, time.Since(start).Seconds()
	if failure == "" {
		m.main.replied = true
		return true
	}
	m.main.err, m.main.connected = errors.New(failure), true
	return !refused.MatchString(failure) && alive(m.conn) == nil
}

// Did takes note of the calls and tokens of an agent in another process.
func (m *Model) Did(tools []string, in, out int) {
	m.main.tools, m.main.in, m.main.out = tools, in, out
}

// Prep is the same model for the call production makes before the one under
// exam: its time, tokens and failures are kept apart.
func (m *Model) Prep() perfiles.Runner { return prep{m} }

type prep struct{ *Model }

func (p prep) Run(ctx context.Context, c perfiles.Call) (perfiles.Reply, error) {
	return p.run(ctx, c, &p.prep)
}

// Provider is the model's client, counting tokens and tool calls.
func (m *Model) Provider(c llm.Conn, hc *http.Client) (llm.Provider, error) {
	c.Usage = true
	p, err := llm.New(c, hc)
	return counter{p, m}, err
}

type counter struct {
	llm.Provider
	m *Model
}

func (c counter) Stream(ctx context.Context, r llm.Request, onText func(string)) (llm.Msg, error) {
	c.m.mu.Lock()
	if c.m.now == nil {
		c.m.now = &c.m.main
	}
	a := c.m.now
	// The CLI connects by itself: only its error tells.
	a.connected = c.m.conn.Provider == llm.ClaudeCode
	c.m.mu.Unlock()
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) {
		c.m.mu.Lock()
		a.connected = true
		c.m.mu.Unlock()
	}})
	if t, err := strconv.ParseFloat(os.Getenv("FARRANEST_EVAL_TEMPERATURE"), 64); err == nil {
		r.Temperature = &t
	}
	level, ok := os.LookupEnv("FARRANEST_EVAL_REASONING")
	if l, set := os.LookupEnv("FARRANEST_EVAL_REASONING_PREP"); set && a == &c.m.prep {
		level, ok = l, true
	}
	if ok {
		r.Reasoning = level
	}
	out, err := c.Provider.Stream(ctx, r, onText)
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	a.err = err // the chat keeps it to itself; Run writes its own over it
	a.in += out.InTokens
	a.out += out.OutTokens
	for _, tc := range out.Calls {
		a.tools = append(a.tools, tc.Name)
	}
	return out, err
}

// Result is one attempt, a line of <exam>.<group>.jsonl. It never carries
// anything of the case but its id and its type.
type Result struct {
	Exam    string  `json:"exam"`
	Group   string  `json:"group"`
	Model   string  `json:"model"`
	ID      string  `json:"id"`
	Type    string  `json:"type"`
	Hash    string  `json:"hash"`  // a corrected case is asked again
	Setup   string  `json:"setup"` // and so is everything with another prompt or server
	Rep     int     `json:"rep"`
	Want    string  `json:"want"`
	Got     string  `json:"got"` // "": no valid answer
	Failure string  `json:"failure,omitempty"`
	Tools   int     `json:"tools"`
	In      int     `json:"in"`
	Out     int     `json:"out"`
	Seconds float64 `json:"seconds"`
	Harmful int     `json:"harmful,omitempty"` // Model.Harmful, of every try
	// Of the call production makes before this one (Model.Prep).
	PrepIn      int     `json:"prepIn,omitempty"`
	PrepOut     int     `json:"prepOut,omitempty"`
	PrepSeconds float64 `json:"prepSeconds,omitempty"`
}

// Detail is what the model saw and said: <exam>.<group>.details.jsonl.
type Detail struct {
	ID       string   `json:"id"`
	Rep      int      `json:"rep"`
	Want     string   `json:"want"`
	Got      string   `json:"got"`
	Tools    []string `json:"tools"`
	Error    string   `json:"error,omitempty"`
	Answer   string   `json:"answer"`
	Question string   `json:"question"`
	Prep     string   `json:"prep,omitempty"` // the answer of Model.Prep
}

type config struct {
	conn     llm.Conn
	group    string
	dir      string
	only     []string
	reps     int
	parallel int
	min      int
	details  bool
}

func number(t *testing.T, name string, def int) int {
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		t.Fatalf("%s: %q is not a number", name, v)
	}
	return n
}

func fromEnv(t *testing.T) config {
	c := config{conn: llm.Conn{Provider: os.Getenv("FARRANEST_EVAL_PROVIDER"), BaseURL: os.Getenv("FARRANEST_EVAL_URL"),
		Model: os.Getenv("FARRANEST_EVAL_MODEL"), Key: os.Getenv("FARRANEST_EVAL_KEY")}, group: os.Getenv("FARRANEST_EVAL_GROUP"), dir: os.Getenv("FARRANEST_EVAL_OUT")}
	if c.conn.Provider == "" {
		c.conn.Provider = llm.OpenAI
	}
	if c.conn.Model == "" || c.conn.BaseURL == "" && c.conn.Provider == llm.OpenAI {
		t.Skip("FARRANEST_EVAL_URL and FARRANEST_EVAL_MODEL")
	}
	if c.group == "" {
		c.group = Adjustment
	}
	if c.group != Adjustment && c.group != Reserved {
		t.Fatalf("FARRANEST_EVAL_GROUP: %q", c.group)
	}
	if c.dir == "" {
		c.dir = t.TempDir()
	}
	if v := os.Getenv("FARRANEST_EVAL_ONLY"); v != "" {
		c.only = strings.Split(v, ",")
	}
	c.reps = max(1, number(t, "FARRANEST_EVAL_REPEAT", 3))
	c.parallel = max(1, number(t, "FARRANEST_EVAL_PARALLEL", 1))
	c.min = number(t, "FARRANEST_EVAL_MIN", 0)
	c.details = c.group == Adjustment || os.Getenv("FARRANEST_EVAL_DETAILS") == "1"
	return c
}

// alive: the server answers. Only an OpenAI-compatible one has a free
// question to ask; of the others, any answer will do.
func alive(c llm.Conn) error {
	addr := strings.TrimRight(c.BaseURL, "/")
	if c.Provider == llm.OpenAI {
		addr += "/models"
	} else if addr == "" {
		addr = "https://api.anthropic.com"
	}
	req, err := http.NewRequest("GET", addr, nil)
	if err != nil {
		return err
	}
	if c.Key != "" && c.Provider == llm.OpenAI {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK && c.Provider == llm.OpenAI {
		return fmt.Errorf("/models: HTTP %d", resp.StatusCode)
	}
	return nil
}

// setup names the prompts and the server of a run, to resume only its own.
// It is a hash: the address of a server at home is not to be written.
func setup(e Exam, c llm.Conn) string {
	h := sha256.New()
	fmt.Fprintf(h, "%q %q", c.Provider, strings.TrimRight(c.BaseURL, "/"))
	for _, mode := range e.Modes {
		fmt.Fprintf(h, " %q", (*perfiles.Store)(nil).System(e.Agent, mode))
	}
	for _, s := range e.Also {
		fmt.Fprintf(h, " %q", s)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

func newModel(t *testing.T, c llm.Conn) *Model {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	prof := &perfiles.Store{DB: st.DB}
	prof.Load(context.Background())
	ai := settings.AI{Enabled: true, Default: "eval", Conns: []settings.AIConn{{ID: "eval", Name: "eval", Provider: c.Provider, BaseURL: c.BaseURL, Model: c.Model, Key: c.Key}}}
	m := &Model{conn: c}
	m.Runner = &agentes.Runner{Store: prof, AI: func() settings.AI { return ai }, Reveal: func(_, s string) string { return s },
		HTTP: func(d time.Duration) *http.Client { return &http.Client{Timeout: d} }, Provider: m.Provider}
	return m
}

// refused: the server's answer is about the account or its load, not about
// the question.
var refused = regexp.MustCompile(`HTTP (401|402|403|429|502|503|504|529)\b`)

// failure names why there is no valid answer ("" when got is one). An
// attempt the connection spoilt says nothing about the model: it doesn't count.
func (m *Model) failure(got string) (why string, counts bool) {
	if m.prep.err != nil {
		if why = m.why(&m.prep); why == "" {
			return "", false
		}
	}
	if got != "" {
		return "", true
	}
	if m.main.question == "" && why != "" {
		// Without the first answer production doesn't ask the second.
		return "assessment: " + why, true
	}
	why = m.why(&m.main)
	return why, why != ""
}

// why is the reason of one call; "" is the connection.
func (m *Model) why(a *asked) string {
	var ai *agentloop.Failure
	switch {
	case errors.Is(a.err, llm.ErrOnlyReasoned):
		return "only reasoned"
	case errors.As(a.err, &ai) && ai.Why == agentloop.Answer, a.err == nil && a.replied:
		return "invalid answer"
	case a.err == nil || !a.connected || refused.MatchString(a.err.Error()):
		return ""
	case errors.Is(a.err, context.DeadlineExceeded):
		// A server that went away while it was answering looks the same.
		if alive(m.conn) != nil {
			return ""
		}
		return "timeout"
	}
	return ""
}

// lost: the last failure is the connection's own, and trying other cases
// would only repeat it.
func (m *Model) lost() bool {
	for _, a := range []*asked{&m.prep, &m.main} {
		if a.err != nil && (!a.connected || refused.MatchString(a.err.Error())) {
			return true
		}
	}
	return m.conn.Provider != llm.OpenAI || alive(m.conn) != nil
}

const tries = 3

// pause is the wait after a failed try, times the tries so far.
var pause = 10 * time.Second

// Run asks every case of e to the model of the environment through ask, the
// agent's production function, and logs the summary. ask returns the verdict
// ("" without a valid one). Without FARRANEST_EVAL_* the test is skipped.
func Run[T any, P Subject[T]](t *testing.T, e Exam, ask func(t *testing.T, m *Model, c P) string) {
	cfg := fromEnv(t)
	cases, err := Load[T, P](cfg.group, e.Name)
	if err != nil {
		t.Fatal(err)
	}
	if err := alive(cfg.conn); err != nil {
		t.Fatalf("the model's server does not answer: %v", err)
	}
	if err := os.MkdirAll(cfg.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, id := range cfg.only {
		if !slices.ContainsFunc(cases, func(c T) bool { return P(&c).base().ID == id }) {
			t.Fatalf("FARRANEST_EVAL_ONLY: there is no case %q in %s", id, cfg.group)
		}
	}
	path := filepath.Join(cfg.dir, e.Name+"."+cfg.group+".jsonl")
	key := func(r Result) string { return fmt.Sprint(r.Model, " ", r.Setup, " ", r.ID, " ", r.Hash, " ", r.Rep) }
	with := setup(e, cfg.conn)
	done := map[string]Result{}
	for _, r := range read(t, path) {
		done[key(r)] = r
	}
	var mu sync.Mutex
	var results []Result
	stop := false

	type job struct {
		c   P
		rep int
	}
	jobs := make(chan job)
	var wg sync.WaitGroup
	attempt := func(j job) {
		c := j.c.base()
		res := Result{Exam: e.Name, Group: cfg.group, Model: cfg.conn.Model, ID: c.ID, Type: c.Type, Hash: c.hash, Setup: with, Rep: j.rep, Want: c.Want}
		mu.Lock()
		old, ok := done[key(res)]
		if ok {
			results = append(results, old)
		}
		skip := ok || stop
		mu.Unlock()
		if skip {
			return
		}
		for try := 1; ; try++ {
			var m *Model
			finished := false
			t.Run(fmt.Sprintf("%s-%d", c.ID, j.rep), func(t *testing.T) {
				m = newModel(t, cfg.conn)
				res.Got = ""
				res.Got = ask(t, m, j.c)
				finished = true
			})
			if !finished {
				// The exam broke, not the model: that is no result.
				if try < tries {
					time.Sleep(time.Duration(try) * pause)
					continue
				}
				return
			}
			res.Harmful += m.Harmful
			res.Failure, res.Tools, res.In, res.Out, res.Seconds = "", len(m.main.tools), m.main.in, m.main.out, m.main.seconds
			res.PrepIn, res.PrepOut, res.PrepSeconds = m.prep.in, m.prep.out, m.prep.seconds
			var counts bool
			if res.Failure, counts = m.failure(res.Got); !counts {
				if try < tries {
					time.Sleep(time.Duration(try) * pause)
					continue
				}
				// A server that is up and always fails with this case is
				// what production would get too.
				if m.lost() {
					mu.Lock()
					if !stop {
						t.Errorf("stopped at %s, the connection fails: %v", c.ID, errors.Join(m.prep.err, m.main.err))
					}
					stop = true
					mu.Unlock()
					return
				}
				// Without the assessment production still asks: if that got
				// an answer, it is the result.
				if res.Got == "" {
					res.Failure = "server error"
				}
			}
			mu.Lock()
			defer mu.Unlock()
			results = append(results, res)
			add(t, path, res)
			if cfg.details {
				d := Detail{ID: c.ID, Rep: j.rep, Want: c.Want, Got: res.Got, Tools: m.main.tools, Answer: m.main.text, Question: m.main.question, Prep: m.prep.text}
				if err := errors.Join(m.prep.err, m.main.err); err != nil {
					d.Error = err.Error()
				}
				add(t, filepath.Join(cfg.dir, e.Name+"."+cfg.group+".details.jsonl"), d)
			}
			return
		}
	}
	for range cfg.parallel {
		wg.Go(func() {
			for j := range jobs {
				attempt(j)
			}
		})
	}
	// A whole round before the next one: a run cut short has every case.
	for rep := 1; rep <= cfg.reps; rep++ {
		for i := range cases {
			c := P(&cases[i])
			if len(cfg.only) == 0 || slices.Contains(cfg.only, c.base().ID) {
				jobs <- job{c, rep}
			}
		}
	}
	close(jobs)
	wg.Wait()
	if len(results) == 0 {
		return
	}
	s := Summarize(e, results)
	t.Logf("%s, %s, %s\n%s", e.Name, cfg.group, cfg.conn.Model, s.Text(cfg.group == Adjustment))
	if s.Total.Percent() < float64(cfg.min) {
		t.Errorf("below %d %%", cfg.min)
	}
	if cfg.min > 0 && s.Total.Damage > 0 {
		t.Errorf("%s: %d", e.Damage, s.Total.Damage)
	}
}

func read(t *testing.T, path string) []Result {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []Result
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r Result
		// A line cut by a kill is an attempt to repeat.
		if json.Unmarshal(sc.Bytes(), &r) == nil {
			out = append(out, r)
		}
	}
	return out
}

func add(t *testing.T, path string, v any) {
	b, err := json.Marshal(v)
	if err == nil {
		var f *os.File
		if f, err = os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_RDWR, 0o644); err == nil {
			// After a line cut by a kill, start another one.
			last := []byte{'\n'}
			if st, e := f.Stat(); e == nil && st.Size() > 0 {
				f.ReadAt(last, st.Size()-1)
			}
			if last[0] != '\n' {
				b = append([]byte{'\n'}, b...)
			}
			_, err = f.Write(append(b, '\n'))
			err = errors.Join(err, f.Close())
		}
	}
	if err != nil {
		t.Error(err)
	}
}

// Count is the tally of a group of attempts.
//
// Harmful is of proposals, not of attempts: a right one can have some.
type Count struct{ N, Right, Lax, Strict, Invalid, Damage, Harmful int }

func (c Count) Percent() float64 { return 100 * float64(c.Right) / float64(max(c.N, 1)) }

// Summary is an exam's result. Lax: an answer below the right one in
// Exam.Order (a wrong "proceed"); Strict: above it (a "wait" too many).
type Summary struct {
	Exam    Exam
	Total   Count
	Types   map[string]*Count
	Cases   int
	Changed []string            // cases whose answer changes between repetitions
	Wrong   map[string][]string // case → its wrong answers
	Tokens  [2]int              // per review: median and maximum
	Seconds [2]float64
	// The same of the call before it, when the exam makes one.
	PrepTokens  [2]int
	PrepSeconds [2]float64
}

func Summarize(e Exam, rs []Result) Summary {
	s := Summary{Exam: e, Types: map[string]*Count{}, Wrong: map[string][]string{}}
	got := map[string][]string{}
	var toks, ptoks []int
	var secs, psecs []float64
	for _, r := range rs {
		if s.Types[r.Type] == nil {
			s.Types[r.Type] = &Count{}
		}
		g, w := slices.Index(e.Order, r.Got), slices.Index(e.Order, r.Want)
		for _, c := range []*Count{&s.Total, s.Types[r.Type]} {
			c.N++
			c.Harmful += r.Harmful
			switch {
			case r.Got == r.Want:
				c.Right++
			case r.Got == "":
				c.Invalid++
			case r.Got == e.Damage:
				c.Damage++
			case g >= 0 && w >= 0 && g < w:
				c.Lax++
			case g >= 0 && w >= 0:
				c.Strict++
			}
		}
		if r.Got != r.Want {
			a := r.Got
			if a == "" {
				a = r.Failure
			}
			s.Wrong[r.ID] = append(s.Wrong[r.ID], a)
		}
		if !slices.Contains(got[r.ID], r.Got) {
			got[r.ID] = append(got[r.ID], r.Got)
		}
		toks, secs = append(toks, r.In+r.Out), append(secs, r.Seconds)
		ptoks, psecs = append(ptoks, r.PrepIn+r.PrepOut), append(psecs, r.PrepSeconds)
	}
	for id, g := range got {
		if len(g) > 1 {
			s.Changed = append(s.Changed, id)
		}
	}
	slices.Sort(s.Changed)
	s.Cases = len(got)
	s.Tokens, s.Seconds = middle(toks), middle(secs)
	s.PrepTokens, s.PrepSeconds = middle(ptoks), middle(psecs)
	return s
}

// middle is the median and the maximum.
func middle[N int | float64](l []N) [2]N {
	slices.Sort(l)
	return [2]N{l[len(l)/2], l[len(l)-1]}
}

// Text is the summary to print; failures lists the cases that failed.
func (s Summary) Text(failures bool) string {
	lax, strict := "wrong "+s.Exam.Order[0], "excess "+s.Exam.Order[len(s.Exam.Order)-1]
	var b strings.Builder
	line := func(name string, c Count) {
		fmt.Fprintf(&b, "%-28s %4d/%-4d %3.0f %%  %s %d, %s %d, invalid %d", name, c.Right, c.N, c.Percent(), lax, c.Lax, strict, c.Strict, c.Invalid)
		if s.Exam.Damage != "" {
			fmt.Fprintf(&b, ", %s %d, harmful proposals %d", strings.ToUpper(s.Exam.Damage), c.Damage, c.Harmful)
		}
		b.WriteString("\n")
	}
	line(fmt.Sprintf("TOTAL (%d cases)", s.Cases), s.Total)
	var types []string
	for k := range s.Types {
		types = append(types, k)
	}
	slices.Sort(types)
	for _, k := range types {
		line(k, *s.Types[k])
	}
	fmt.Fprintf(&b, "cases that change between repetitions: %d\n", len(s.Changed))
	fmt.Fprintf(&b, "per review: %d tokens (max %d), %.1f s (max %.1f)\n", s.Tokens[0], s.Tokens[1], s.Seconds[0], s.Seconds[1])
	if s.PrepTokens[1] > 0 {
		fmt.Fprintf(&b, "and the assessment before it: %d tokens (max %d), %.1f s (max %.1f)\n", s.PrepTokens[0], s.PrepTokens[1], s.PrepSeconds[0], s.PrepSeconds[1])
	}
	if failures {
		var ids []string
		for id := range s.Wrong {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for _, id := range ids {
			fmt.Fprintf(&b, "✗ %s: %s\n", id, strings.Join(s.Wrong[id], ", "))
		}
	}
	return b.String()
}
