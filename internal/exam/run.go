package exam

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentes"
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
}

// Model is the model under test behind the agents' production runner, for
// one attempt at one case.
type Model struct {
	Runner *agentes.Runner
	conn   llm.Conn

	mu       sync.Mutex
	in, out  int
	tools    []string
	replied  bool // the answer reached the agent's own check
	err      error
	text     string
	question string
}

// Use gives the agent its production tools, reading from d.
func (m *Model) Use(d caller.Doer) { m.Runner.Tools = &mcp.Server{Doer: d} }

// Run implements perfiles.Runner: production's, taking note of the outcome.
func (m *Model) Run(ctx context.Context, c perfiles.Call) (perfiles.Reply, error) {
	if check := c.Outcome; check != nil {
		c.Outcome = func(out string) (string, error) {
			m.replied, m.text = true, out
			return check(out)
		}
	}
	m.question = c.User
	r, err := m.Runner.Run(ctx, c)
	m.err = err
	return r, err
}

func (m *Model) Correct(context.Context, perfiles.Correction) {}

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
	out, err := c.Provider.Stream(ctx, r, onText)
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	c.m.in += out.InTokens
	c.m.out += out.OutTokens
	for _, tc := range out.Calls {
		c.m.tools = append(c.m.tools, tc.Name)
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
	Hash    string  `json:"hash"` // a corrected case is asked again
	Rep     int     `json:"rep"`
	Want    string  `json:"want"`
	Got     string  `json:"got"` // "": no valid answer
	Failure string  `json:"failure,omitempty"`
	Tools   int     `json:"tools"`
	In      int     `json:"in"`
	Out     int     `json:"out"`
	Seconds float64 `json:"seconds"`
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

// alive: an OpenAI-compatible server answers. The others have no check.
func alive(c llm.Conn) error {
	if c.Provider != llm.OpenAI {
		return nil
	}
	req, err := http.NewRequest("GET", strings.TrimRight(c.BaseURL, "/")+"/models", nil)
	if err != nil {
		return err
	}
	if c.Key != "" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("/models: HTTP %d", resp.StatusCode)
	}
	return nil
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

// failure names why there is no valid answer. "" is a failure of the
// connection, which says nothing about the model: the attempt doesn't count.
func (m *Model) failure() string {
	switch {
	case m.replied:
		return "invalid answer"
	case errors.Is(m.err, llm.ErrOnlyReasoned):
		return "only reasoned"
	case errors.Is(m.err, context.DeadlineExceeded):
		return "timeout"
	case m.err != nil && strings.Contains(m.err.Error(), "never answered"):
		return "never answered"
	}
	return ""
}

const tries = 3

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
	path := filepath.Join(cfg.dir, e.Name+"."+cfg.group+".jsonl")
	key := func(r Result) string { return fmt.Sprint(r.Model, " ", r.ID, " ", r.Hash, " ", r.Rep) }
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
		res := Result{Exam: e.Name, Group: cfg.group, Model: cfg.conn.Model, ID: c.ID, Type: c.Type, Hash: c.hash, Rep: j.rep, Want: c.Want}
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
			t.Run(fmt.Sprintf("%s-%d", c.ID, j.rep), func(t *testing.T) {
				m = newModel(t, cfg.conn)
				start := time.Now()
				res.Got = ask(t, m, j.c)
				res.Seconds = time.Since(start).Seconds()
			})
			res.Failure, res.Tools, res.In, res.Out = "", len(m.tools), m.in, m.out
			if res.Got == "" {
				if res.Failure = m.failure(); res.Failure == "" {
					if try < tries {
						time.Sleep(time.Duration(try) * 10 * time.Second)
						continue
					}
					// A server that is up and always refuses this case is what
					// production would get too.
					if cfg.conn.Provider != llm.OpenAI || alive(cfg.conn) != nil {
						mu.Lock()
						if !stop {
							t.Errorf("stopped at %s, the connection fails: %v", c.ID, m.err)
						}
						stop = true
						mu.Unlock()
						return
					}
					res.Failure = "server error"
				}
			}
			mu.Lock()
			defer mu.Unlock()
			results = append(results, res)
			add(t, path, res)
			if cfg.details {
				d := Detail{ID: c.ID, Rep: j.rep, Want: c.Want, Got: res.Got, Tools: m.tools, Answer: m.text, Question: m.question}
				if m.err != nil {
					d.Error = m.err.Error()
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
		if f, err = os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			_, err = f.Write(append(b, '\n'))
			err = errors.Join(err, f.Close())
		}
	}
	if err != nil {
		t.Error(err)
	}
}

// Count is the tally of a group of attempts.
type Count struct{ N, Right, Lax, Strict, Invalid int }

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
}

func Summarize(e Exam, rs []Result) Summary {
	s := Summary{Exam: e, Types: map[string]*Count{}, Wrong: map[string][]string{}}
	got := map[string][]string{}
	var toks []int
	var secs []float64
	for _, r := range rs {
		if s.Types[r.Type] == nil {
			s.Types[r.Type] = &Count{}
		}
		g, w := slices.Index(e.Order, r.Got), slices.Index(e.Order, r.Want)
		for _, c := range []*Count{&s.Total, s.Types[r.Type]} {
			c.N++
			switch {
			case r.Got == r.Want:
				c.Right++
			case r.Got == "":
				c.Invalid++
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
	}
	for id, g := range got {
		if len(g) > 1 {
			s.Changed = append(s.Changed, id)
		}
	}
	slices.Sort(s.Changed)
	slices.Sort(toks)
	slices.Sort(secs)
	s.Cases = len(got)
	s.Tokens = [2]int{toks[len(toks)/2], toks[len(toks)-1]}
	s.Seconds = [2]float64{secs[len(secs)/2], secs[len(secs)-1]}
	return s
}

// Text is the summary to print; failures lists the cases that failed.
func (s Summary) Text(failures bool) string {
	lax, strict := "wrong "+s.Exam.Order[0], "excess "+s.Exam.Order[len(s.Exam.Order)-1]
	var b strings.Builder
	line := func(name string, c Count) {
		fmt.Fprintf(&b, "%-28s %4d/%-4d %3.0f %%  %s %d, %s %d, invalid %d\n", name, c.Right, c.N, c.Percent(), lax, c.Lax, strict, c.Strict, c.Invalid)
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
