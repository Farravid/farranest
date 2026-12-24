package exam

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/perfiles"
)

// TestRunHelper is the run runExam starts: a run that stops fails its test.
func TestRunHelper(t *testing.T) {
	if os.Getenv("EXAM_HELPER") == "" {
		t.Skip("started by the other tests")
	}
	pause = time.Millisecond
	if how := os.Getenv("EXAM_BREAKS"); how != "" {
		breaks(t, how)
		return
	}
	e := Exam{Name: "updates-before", Order: []string{"proceed", "wait"}, Agent: "updates", Modes: []string{"risk", "before"}}
	Run(t, e, func(t *testing.T, m *Model, c *anyCase) string {
		got := ""
		check := func(out string) (string, error) {
			if out != "proceed" && out != "wait" {
				return "", errors.New("invalid")
			}
			got = out
			return out, nil
		}
		call := perfiles.Call{Agent: "updates", Mode: "risk", User: "first", Timeout: 300 * time.Millisecond, Outcome: check}
		m.Prep().Run(context.Background(), call)
		got = ""
		call.Mode, call.User = "before", "second"
		m.Run(context.Background(), call)
		return got
	})
}

// breaks is a run whose exam proposes harm and breaks at the first try, or
// always; or whose model does damage and then loses its server.
func breaks(t *testing.T, how string) {
	n := 0
	Run(t, Exam{Name: "updates-before", Order: []string{"proceed", "wait"}, Damage: "damage", Agent: "updates"}, func(t *testing.T, m *Model, c *anyCase) string {
		n++
		counts := m.Elsewhere("q", func() (string, string) {
			m.Harmful = 2
			m.Did([]string{`look {"a":1}`, "act {}"}, 7, 1)
			if how == "damage" {
				return "", "HTTP 503"
			}
			if how == "lost" && n == 1 {
				return "", "HTTP 503"
			}
			return "text", ""
		})
		switch {
		case how == "damage":
			return "damage"
		case !counts:
			return ""
		case how == "always" || how == "once" && n == 1:
			t.Fatal("the exam broke")
		}
		return "wait"
	})
}

// Only what the exam breaks by itself is asked again, and it is never a
// result; damage is one, whatever comes after it.
func TestRunBreaks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	for _, c := range []struct {
		how, got string
		harmful  int
	}{{"once", "wait", 2}, {"always", "", 0}, {"damage", "damage", 2}, {"lost", "wait", 4}} {
		t.Run(c.how, func(t *testing.T) {
			t.Setenv("EXAM_BREAKS", c.how)
			_, rs, out := runExam(t, srv.URL, t.TempDir(), "a-003")
			if c.got == "" {
				if len(rs) > 0 || strings.Count(out, "the exam broke") != tries {
					t.Fatalf("wrote %+v\n%s", rs, out)
				}
				return
			}
			if len(rs) != 1 || rs[0].Got != c.got || rs[0].Harmful != c.harmful || rs[0].Tools != 2 || rs[0].In != 7 || rs[0].Out != 1 {
				t.Fatalf("wrote %+v\n%s", rs, out)
			}
		})
	}
}

// runExam asks one case to url and returns whether the run passed and the
// attempts it wrote.
func runExam(t *testing.T, url, dir, id string) (bool, []Result, string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunHelper$", "-test.v")
	cmd.Env = append(os.Environ(), "EXAM_HELPER=1", "FARRANEST_EVAL_PROVIDER=", "FARRANEST_EVAL_GROUP=", "FARRANEST_EVAL_URL="+url, "FARRANEST_EVAL_MODEL=m",
		"FARRANEST_EVAL_OUT="+dir, "FARRANEST_EVAL_ONLY="+id, "FARRANEST_EVAL_REPEAT=1", "FARRANEST_EVAL_MIN=")
	out, err := cmd.CombinedOutput()
	return err == nil, read(t, filepath.Join(dir, "updates-before.adjustment.jsonl")), string(out)
}

func say(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":1}}\n\ndata: [DONE]\n\n", text)
}

// A failure of the connection stops the run and writes nothing; one of the
// model is a result.
func TestRunFailures(t *testing.T) {
	status := func(n int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", n) }
	}
	silent := func(_ http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}
	for _, c := range []struct {
		name   string
		answer http.HandlerFunc
		dies   bool   // /models only answers the first time
		gone   bool   // nobody listens after /models
		want   string // the failure written; "": the run stops
	}{
		{name: "401", answer: status(401)},
		{name: "402", answer: status(402)},
		{name: "403", answer: status(403)},
		{name: "429", answer: status(429)},
		{name: "502", answer: status(502)},
		{name: "503", answer: status(503)},
		{name: "504", answer: status(504)},
		{name: "529", answer: status(529)},
		{name: "refused connection", answer: status(500), gone: true},
		{name: "gone while answering", answer: silent, dies: true},
		{name: "500", answer: status(500), want: "server error"},
		{name: "slow model", answer: silent, want: "timeout"},
		{name: "nonsense", answer: func(w http.ResponseWriter, _ *http.Request) { say(w, "perhaps") }, want: "invalid answer"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var srv *httptest.Server
			var asked atomic.Int32
			srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/models" {
					c.answer(w, r)
					return
				}
				if asked.Add(1) > 1 && c.dies {
					http.Error(w, "down", http.StatusBadGateway)
				}
				if c.gone {
					w.Header().Set("Connection", "close")
					srv.Listener.Close()
				}
			}))
			srv.Start() // after srv is set: the handler reads it
			defer srv.Close()
			ok, rs, out := runExam(t, srv.URL, t.TempDir(), "a-003")
			if c.want == "" {
				if ok || len(rs) > 0 || !strings.Contains(out, "the connection fails") {
					t.Fatalf("passed %v, wrote %+v\n%s", ok, rs, out)
				}
				return
			}
			if !ok || len(rs) != 1 || rs[0].Got != "" || strings.TrimPrefix(rs[0].Failure, "assessment: ") != c.want {
				t.Fatalf("passed %v, wrote %+v\n%s", ok, rs, out)
			}
		})
	}
	// A connection nobody takes ends in the same error as a slow model.
	m := &Model{conn: llm.Conn{Provider: llm.OpenAI}}
	if why := m.why(&asked{err: context.DeadlineExceeded}); why != "" {
		t.Errorf("never connected: %q", why)
	}
}

// Production goes on without the assessment: its failure doesn't take the
// answer that came after it.
func TestRunKeepsTheAnswerWithoutAssessment(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			return
		}
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), `"first"`) {
			http.Error(w, "no", http.StatusInternalServerError)
			return
		}
		say(w, "proceed")
	}))
	defer srv.Close()
	ok, rs, out := runExam(t, srv.URL, t.TempDir(), "a-003")
	if !ok || len(rs) != 1 || rs[0].Got != "proceed" || rs[0].Failure != "" {
		t.Fatalf("passed %v, wrote %+v\n%s", ok, rs, out)
	}
}

func TestRunResumes(t *testing.T) {
	var asked atomic.Int32
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			return
		}
		asked.Add(1)
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), `"first"`) {
			say(w, "wait")
			return
		}
		say(w, "proceed")
	})
	one, two := httptest.NewServer(h), httptest.NewServer(h)
	defer one.Close()
	defer two.Close()
	dir := t.TempDir()
	ok, rs, out := runExam(t, one.URL, dir, "a-003")
	if !ok || len(rs) != 1 || rs[0].Got != "proceed" || rs[0].In != 7 || rs[0].PrepIn != 7 || asked.Load() != 2 {
		t.Fatalf("passed %v, asked %d, wrote %+v\n%s", ok, asked.Load(), rs, out)
	}
	if _, rs, _ = runExam(t, one.URL, dir, "a-003"); len(rs) != 1 || asked.Load() != 2 {
		t.Errorf("the same run asked again: %d", asked.Load())
	}
	if _, rs, _ = runExam(t, two.URL, dir, "a-003"); len(rs) != 2 || asked.Load() != 4 {
		t.Errorf("another server took the results of the first: %d", asked.Load())
	}
	files, _ := filepath.Glob(dir + "/*")
	for _, f := range files {
		if b, _ := os.ReadFile(f); strings.Contains(string(b), "127.0.0.1") {
			t.Errorf("%s has the address of the server", f)
		}
	}
	if ok, _, _ := runExam(t, one.URL, dir, "a-999"); ok {
		t.Error("a case that doesn't exist passes")
	}
}

func TestSetupHasThePrompts(t *testing.T) {
	c := llm.Conn{Provider: llm.OpenAI, BaseURL: "https://llm.home.arpa/v1"}
	a, b := setup(Exam{Agent: "updates", Modes: []string{"before"}}, c), setup(Exam{Agent: "updates", Modes: []string{"after"}}, c)
	c.Provider = llm.Anthropic
	if a == b || a == setup(Exam{Agent: "updates", Modes: []string{"before"}}, c) {
		t.Error("two setups with one name")
	}
}
