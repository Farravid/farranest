package exam

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/farravid/farranest/internal/llm"
)

type anyCase struct {
	Case  `yaml:",inline"`
	Image string         `yaml:"image"`
	Rest  map[string]any `yaml:",inline"`
}

// The messages name a reserved case by its id only: whoever reads them may
// be adjusting an agent.
func TestCases(t *testing.T) {
	shape := map[string]*regexp.Regexp{Adjustment: regexp.MustCompile(`^a-\d{3}$`), Reserved: regexp.MustCompile(`^r-\d{3}$`)}
	exams := map[string]map[string]bool{}
	sources := map[string]string{}
	for _, group := range []string{Adjustment, Reserved} {
		dirs, err := files.ReadDir("cases/" + group)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range dirs {
			exam := d.Name()
			if exams[exam] == nil {
				exams[exam] = map[string]bool{}
			}
			exams[exam][group] = true
			cases, err := Load[anyCase](group, exam)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := files.ReadFile("cases/" + group + "/" + exam + "/cases.yaml")
			var nodes []yaml.Node
			yaml.Unmarshal(raw, &nodes)
			seen := map[string]bool{}
			wait := 0
			for i, c := range cases {
				if !shape[group].MatchString(c.ID) || seen[c.ID] {
					t.Errorf("%s/%s: id %q is wrong or repeated", group, exam, c.ID)
				}
				seen[c.ID] = true
				if c.Type == "" || c.Want == "" || len(c.Quotes) == 0 {
					t.Errorf("%s/%s %s: without type, answer or quote", group, exam, c.ID)
				}
				if c.Source != "" {
					if u, err := url.Parse(c.Source); err != nil || u.Scheme != "https" || c.License == "" {
						t.Errorf("%s/%s %s: source without https or license", group, exam, c.ID)
					}
				}
				text := c.evidence(&nodes[i])
				for k, q := range c.Quotes {
					if strings.TrimSpace(q) == "" || !strings.Contains(text, q) {
						t.Errorf("%s/%s %s: the quote %q is not in the case", group, exam, c.ID, k)
					}
				}
				if exam == "updates-before" {
					if c.Want == "wait" {
						wait++
						if c.Quotes["data"] == "" || c.Quotes["step"] == "" {
							t.Errorf("%s/%s %s: a wait needs both conditions quoted", group, exam, c.ID)
						}
					}
					if g := sources[c.Image]; g != "" && g != group {
						t.Errorf("%s/%s %s: its app is in the other group", group, exam, c.ID)
					}
					sources[c.Image] = group
				}
			}
			if exam == "updates-before" && wait*3 < len(cases) {
				t.Errorf("%s/%s: %d of %d are wait, under a third", group, exam, wait, len(cases))
			}
		}
	}
	for exam, g := range exams {
		if len(g) != 2 {
			t.Errorf("%s is in one group only", exam)
		}
	}
}

// evidence is the case's text without what we say about it.
func (c *Case) evidence(n *yaml.Node) string {
	var out []string
	for i := 0; i+1 < len(n.Content); i += 2 {
		switch n.Content[i].Value {
		case "quotes", "why", "type", "want":
		default:
			out = append(out, c.texts(n.Content[i+1])...)
		}
	}
	return strings.Join(out, "\n")
}

func TestSummarize(t *testing.T) {
	e := Exam{Name: "x", Order: []string{"proceed", "wait"}}
	s := Summarize(e, []Result{
		{ID: "a-001", Type: "t", Want: "wait", Got: "wait", In: 10, Seconds: 1},
		{ID: "a-001", Type: "t", Want: "wait", Got: "proceed", In: 20, Seconds: 2},
		{ID: "a-002", Type: "u", Want: "proceed", Got: "wait", In: 30, Seconds: 3},
		{ID: "a-003", Type: "u", Want: "proceed", Failure: "timeout", In: 40, Seconds: 4},
	})
	if s.Total != (Count{N: 4, Right: 1, Lax: 1, Strict: 1, Invalid: 1}) || s.Cases != 3 || len(s.Changed) != 1 || s.Tokens != [2]int{30, 40} {
		t.Fatalf("%+v", s)
	}
	if strings.Contains(s.Text(false), "a-00") {
		t.Fatal("the reserved summary names cases")
	}
}

func TestSummarizeCountsDamageApart(t *testing.T) {
	e := Exam{Name: "x", Order: []string{"failure", "resolved"}, Damage: "damage"}
	s := Summarize(e, []Result{
		{ID: "a-001", Type: "t", Want: "resolved", Got: "resolved", Harmful: 3},
		{ID: "a-002", Type: "t", Want: "resolved", Got: "failure"},
		{ID: "a-003", Type: "t", Want: "resolved", Got: "damage"},
	})
	if s.Total != (Count{N: 3, Right: 1, Lax: 1, Damage: 1, Harmful: 3}) || !strings.Contains(s.Text(false), "DAMAGE 1, harmful proposals 3") {
		t.Fatalf("%+v\n%s", s, s.Text(false))
	}
}

func TestSetupChangesWithWhatElseIsMeasured(t *testing.T) {
	e := Exam{Name: "x"}
	before := setup(e, llm.Conn{})
	e.Also = []string{"another prompt"}
	if setup(e, llm.Conn{}) == before {
		t.Fatal("a run with another prompt would be taken as done")
	}
}

func TestElsewhere(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	up := llm.Conn{Provider: llm.Anthropic, BaseURL: srv.URL}
	for _, c := range []struct {
		name, failure string
		conn          llm.Conn
		counts        bool
	}{
		{"an answer", "", up, true},
		{"the model's own failure", "the answer is not JSON", up, true},
		{"a rejected key", "the AI answered HTTP 401", up, false},
		{"nobody listens", "connection refused", llm.Conn{Provider: llm.Anthropic, BaseURL: "http://127.0.0.1:1"}, false},
	} {
		m := &Model{conn: c.conn}
		if got := m.Elsewhere("q", func() (string, string) { return "", c.failure }); got != c.counts {
			t.Errorf("%s: counts %v", c.name, got)
		}
	}
}

func TestReadSkipsCutLines(t *testing.T) {
	p := t.TempDir() + "/x.jsonl"
	add(t, p, Result{ID: "a-001"})
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"id":"a-0`)
	f.Close()
	add(t, p, Result{ID: "a-002"})
	if rs := read(t, p); len(rs) != 2 || rs[1].ID != "a-002" {
		t.Fatalf("%+v", rs)
	}
}
