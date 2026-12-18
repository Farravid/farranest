package updates

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/settings"
)

// fakeAgent answers each phase with a fixed JSON (or fails) and counts calls.
type fakeAgent struct {
	mu      sync.Mutex
	answers map[string]string // phase → answer; missing: error
	calls   map[string]int
	facts   map[string]string
}

func (a *fakeAgent) ask(_ context.Context, system, user string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	phase := strings.TrimPrefix(strings.SplitN(user, "\n", 2)[0], "Phase: ")
	if a.calls == nil {
		a.calls, a.facts = map[string]int{}, map[string]string{}
	}
	a.calls[phase]++
	a.facts[phase] = user
	if system == "" {
		return "", errors.New("no profile")
	}
	if ans, ok := a.answers[phase]; ok {
		return ans, nil
	}
	return "", errors.New("AI off")
}

func (a *fakeAgent) n(phase string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls[phase]
}

// correcting is a Runner that asks ask (no AI without it) and keeps the
// corrections.
type correcting struct {
	perfiles.Func
	mu  sync.Mutex
	got []perfiles.Correction
}

func newCorrecting(ask perfiles.Func) *correcting {
	if ask == nil {
		ask = func(context.Context, string, string) (string, error) { return "", perfiles.ErrOff }
	}
	return &correcting{Func: ask}
}

func (c *correcting) Correct(_ context.Context, x perfiles.Correction) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got = append(c.got, x)
}

func (c *correcting) list() []perfiles.Correction {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]perfiles.Correction(nil), c.got...)
}

func agentSetup(t *testing.T, a *fakeAgent) (*Manager, *world) {
	t.Helper()
	w := newWorld()
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	m.Agents = perfiles.Func(a.ask)
	return m, w
}

func stepOf(r Run, name string) Step {
	for _, s := range r.Steps {
		if s.Name == name {
			return s
		}
	}
	return Step{}
}

func TestAgentGoesAheadAndReviewsAfter(t *testing.T) {
	a := &fakeAgent{answers: map[string]string{
		"antes":   `{"verdict":"seguir","text":"Only fixes.","checks":["that the worker starts"]}`,
		"despues": `{"verdict":"revisar","text":"Works, with a new cache warning."}`,
	}}
	m, w := agentSetup(t, a)
	m.Check(context.Background())
	run := waitRun(t, m, mustRuns(t, m)[0].ID)
	if run.State != RSucceeded {
		t.Fatalf("%+v", run)
	}
	if s := stepOf(run, stepReview); s.Status != "ok" || !strings.Contains(s.Message, "Only fixes") {
		t.Errorf("review step %+v", s)
	}
	if s := stepOf(run, stepReviewAfter); s.Status != "ok" || !strings.Contains(s.Message, "new cache warning") {
		t.Errorf("review_after step %+v", s)
	}
	if s := stepOf(run, stepReviewDay); s.Status != "pending" {
		t.Errorf("review_day step %+v", s)
	}
	if !strings.Contains(a.facts["despues"], "that the worker starts") {
		t.Error("the checks of the antes phase must reach the despues phase")
	}
	if got := w.notices(1); len(got) != 1 || !strings.Contains(got[0].Message, "The agent asks to review") {
		t.Errorf("notified %+v", got)
	}
}

func TestAgentWaitHoldsTheUpdate(t *testing.T) {
	a := &fakeAgent{answers: map[string]string{
		"antes": `{"verdict":"esperar","text":"The migration has to be launched by hand.","checks":[]}`,
	}}
	m, w := agentSetup(t, a)
	cr := newCorrecting(a.ask)
	m.Agents = cr
	ctx := context.Background()
	m.Check(ctx)
	m.Check(ctx)
	if rs, _ := m.Runs(ctx, "", 10); len(rs) != 0 {
		t.Fatalf("a held update must not start: %+v", rs)
	}
	it, _, _ := m.Item(ctx, "1:app")
	if it.State != StAwaiting || it.Error == nil || !strings.Contains(*it.Error, "migration has to be launched by hand") {
		t.Fatalf("item %+v", it)
	}
	if n := a.n("antes"); n != 1 {
		t.Errorf("the agent's answer is kept for that version: asked %d times", n)
	}
	if got := w.notices(1); len(got) != 1 || got[0].Kind != "update.held" {
		t.Errorf("notified %+v", got)
	}
	// A person can still apply it, and that corrects the agent.
	tag := it.Available.Tag
	run, err := m.Apply(ctx, "1:app", "", Actor{Name: "alex", Kind: "user"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := cr.list(); len(got) != 1 || got[0].Kind != "aplicada_en_espera" || got[0].Mode != "antes" || got[0].Ref != updateRef("1:app", tag) || got[0].By != "alex" {
		t.Fatalf("correction: %+v", got)
	}
	if run = waitRun(t, m, run.ID); run.State != RSucceeded {
		t.Fatalf("%+v", run)
	}
}

func TestAgentBrokenAfterFailsTheRun(t *testing.T) {
	a := &fakeAgent{answers: map[string]string{
		"antes":   `{"verdict":"seguir","text":"Nothing odd.","checks":[]}`,
		"despues": `{"verdict":"roto","text":"The database migration failed."}`,
	}}
	m, _ := agentSetup(t, a)
	m.Check(context.Background())
	run := waitRun(t, m, mustRuns(t, m)[0].ID)
	waitIdle(t, m) // the run is saved as finished before its last steps are closed
	run, _ = m.Run(context.Background(), run.ID)
	if run.State != RReverted || run.Diagnosis == nil || !strings.Contains(*run.Diagnosis, "update agent") {
		t.Fatalf("%+v", run)
	}
	if s := stepOf(run, stepReviewDay); s.Status != "skipped" {
		t.Errorf("a failed run has no look a day later: %+v", s)
	}
}

func TestWithoutAgentPatchGoesMajorWaits(t *testing.T) {
	a := &fakeAgent{} // every phase fails: the AI is off
	m, _ := agentSetup(t, a)
	m.Check(context.Background())
	run := waitRun(t, m, mustRuns(t, m)[0].ID)
	if run.State != RSucceeded || run.To.Tag != "1.2.4" {
		t.Fatalf("a patch goes with the rules alone: %+v", run)
	}
	if s := stepOf(run, stepReview); s.Status != "ok" || !strings.Contains(s.Message, "usual rules") {
		t.Errorf("review step %+v", s)
	}
	if s := stepOf(run, stepReviewAfter); s.Status != "skipped" {
		t.Errorf("review_after step %+v", s)
	}

	w := newWorld()
	w.add(gitTarget("1:app", "acme/app:1.2.4"))
	m2, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	m2.DefaultAuto, m2.Assessor, m2.Agents = "major", clearAll{}, perfiles.Func(a.ask)
	ctx := context.Background()
	m2.Check(ctx)
	if it, _, _ := m2.Item(ctx, "1:app"); it.Available == nil || it.Available.Change != "major" || it.State != StScheduled {
		t.Fatalf("setup: a cleared major must be scheduled: %+v", it)
	}
	if rs, _ := m2.Runs(ctx, "", 10); len(rs) != 0 {
		t.Fatalf("a major without the agent waits: %+v", rs)
	}
}

func TestAgentLooksAgainADayLater(t *testing.T) {
	a := &fakeAgent{answers: map[string]string{
		"antes":   `{"verdict":"seguir","text":"Nothing odd.","checks":[]}`,
		"despues": `{"verdict":"ok","text":"Bien."}`,
		"24h":     `{"verdict":"roto","text":"The worker has not processed the queue since last night."}`,
	}}
	m, w := agentSetup(t, a)
	ctx := context.Background()
	m.Check(ctx)
	run := waitRun(t, m, mustRuns(t, m)[0].ID)
	waitIdle(t, m)
	before := len(w.notices(1))

	m.reviewDay(ctx) // too early: nothing
	if a.n("24h") != 0 {
		t.Fatal("asked before a day passed")
	}
	// Unit is a millisecond: a day is 86.4 s.
	later := time.Now().Add(100 * time.Second)
	m.Now = func() time.Time { return later }
	m.reviewDay(ctx)
	r, _ := m.Run(ctx, run.ID)
	if s := stepOf(r, stepReviewDay); s.Status != "failed" || !strings.Contains(s.Message, "has not processed the queue") {
		t.Fatalf("review_day %+v", s)
	}
	got := w.notices(before + 1)
	if len(got) != before+1 || got[len(got)-1].Kind != "update.review" {
		t.Errorf("notified %+v", got)
	}
	m.reviewDay(ctx)
	if n := a.n("24h"); n != 1 {
		t.Errorf("asked %d times", n)
	}
}

func TestServiceBlockAndEnvKeys(t *testing.T) {
	compose := "services:\n  db:\n    image: postgres:16\n  app:\n    image: acme/app:1.2.3\n    environment:\n      DB_HOST: db\n\n    ports: [\"80:80\"]\n  web:\n    image: nginx\nvolumes:\n  data:\n"
	got := serviceBlock(compose, "app")
	if !strings.HasPrefix(got, "  app:") || !strings.Contains(got, "ports") || strings.Contains(got, "nginx") || strings.Contains(got, "postgres") {
		t.Errorf("block:\n%s", got)
	}
	if serviceBlock(compose, "nope") != "" {
		t.Error("a missing service has no block")
	}
	if k := envKeys("# comment\nA=1\nexport B_C=2\r\n bad line\n"); strings.Join(k, ",") != "A,B_C" {
		t.Errorf("keys %v", k)
	}
}
