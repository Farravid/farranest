package diagrams

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/archify"
	"github.com/farravid/farranest/internal/homelab"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/schedule"
)

// Renderer is the farranest-archify container (internal/archify.Client).
type Renderer interface {
	Health(ctx context.Context) (archify.Health, error)
	Finalize(ctx context.Context, r archify.FinalizeRequest) (archify.FinalizeResult, error)
	Reference(ctx context.Context, diagramType string) (archify.Reference, error)
}

// Service keeps the diagrams in step with the facts: it watches the graph,
// waits until a change has settled and redraws only what it touches, by
// rules or with the diagrams agent when the AI is on for it.
type Service struct {
	Store    Store
	Renderer Renderer
	Graph    func() *homelab.Graph
	// Jobs are the machines' scheduled backups and tasks and the backup
	// stores, with each machine by name (nil: none). The copies' diagrams
	// draw them.
	Jobs func(ctx context.Context) ([]Job, []BackupStore)
	// Lang is the language of the diagrams' text (Settings › General).
	Lang func() string
	// Agents runs the diagrams agent; AIOn says whether it has a model
	// (nil or false: rules only).
	Agents perfiles.Runner
	AIOn   func() bool
	// Daily is the time of day the agent works at (nil or zero: right away).
	Daily func() schedule.Daily
	Now   func() time.Time
	Log   *slog.Logger
	// Settle is how long the facts must stay the same before a redraw
	// (default 10 min); AIEvery the least time between automatic AI passes
	// (default 6 h); Tick how often the graph is looked at (default 1 min).
	// AnalyzeEvery is how often, with the AI on and nothing changed, the
	// agent looks at the whole homelab again (default 7 days).
	// Limit is how long a generation a person asked for may take (default 2 h).
	Settle, AIEvery, Tick, AnalyzeEvery, Limit time.Duration

	mu      sync.Mutex
	running bool
	kick    chan struct{}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func or(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// maxSettle is how long facts that don't stop changing may hold back a redraw
// that could already go out.
const maxSettle = time.Hour

// facts are the graph's facts and the jobs.
func (s *Service) facts(ctx context.Context) Facts {
	f := From(s.Graph())
	if s.Jobs != nil && !f.Empty() {
		f.AddJobs(s.Jobs(ctx))
	}
	return f
}

func (s *Service) aiOn() bool { return s.Agents != nil && s.AIOn != nil && s.AIOn() }

// daily is the agent's time of day (not On: there is no AI, or it works right
// away).
func (s *Service) daily() schedule.Daily {
	if s.Daily == nil || !s.aiOn() {
		return schedule.Daily{}
	}
	return s.Daily()
}

// NextPass is when the agent's next daily pass goes out; nil when it works
// right away, has no model or has not drawn its first map.
func (s *Service) NextPass(ctx context.Context) *time.Time {
	d := s.daily()
	if !d.On() {
		return nil
	}
	st := s.Store.State(ctx)
	if st.Fingerprint == "" {
		return nil // the first map doesn't wait
	}
	t := d.Next(s.now(), st.lastDaily(), st.retryAt())
	return &t
}

// Start looks at the facts every Tick until ctx ends.
func (s *Service) Start(ctx context.Context) {
	s.mu.Lock()
	if s.kick == nil {
		s.kick = make(chan struct{}, 1)
	}
	s.mu.Unlock()
	t := time.NewTicker(or(s.Tick, time.Minute))
	defer t.Stop()
	for {
		s.Step(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.kick:
		}
	}
}

// Step redraws when the facts changed and have settled. When the agent works
// once a day, the changes wait for its time and go out in one pass over the
// whole homelab; the first map never waits.
func (s *Service) Step(ctx context.Context) {
	f := s.facts(ctx)
	if f.Empty() {
		return
	}
	st := s.Store.State(ctx)
	now := s.now()
	daily := s.daily()
	waits := daily.On() && st.Fingerprint != ""
	early := waits && (now.Before(st.retryAt()) || !daily.Due(now, st.lastDaily()))
	fp := f.Fingerprint()
	if fp == st.Fingerprint && s.Lang() == st.Lang {
		if !st.Changed.IsZero() {
			st.Changed = time.Time{}
			s.Store.SetState(ctx, st)
		}
		if early {
			return
		}
		if s.analysisDue(st, now) {
			if _, err := s.Renderer.Health(ctx); err != nil {
				return
			}
			if err := s.Regenerate(ctx, Options{Scope: "all"}); err != nil && !errors.Is(err, ErrBusy) {
				s.log().Warn("homelab map: weekly analysis failed", "err", err)
			}
		} else if waits {
			// Nothing to do at its time: what changes from now on waits for
			// tomorrow's.
			st.LastDaily = now
			s.Store.SetState(ctx, st)
		}
		return
	}
	first := st.Fingerprint == ""
	if !first && (st.Changed.IsZero() || st.Seen != fp) {
		if st.Changed.IsZero() {
			st.Changed = now
		}
		st.Seen, st.SeenAt = fp, now
		s.Store.SetState(ctx, st)
	}
	if early {
		return
	}
	next := st.NextRules
	if s.aiOn() {
		next = st.NextAI
	}
	since := st.Changed
	if !waits {
		if now.Before(next) {
			return
		}
		if next.After(since) {
			since = next
		}
	}
	if !first && now.Sub(st.SeenAt) < or(s.Settle, 10*time.Minute) && now.Sub(since) < maxSettle {
		return
	}
	if _, err := s.Renderer.Health(ctx); err != nil {
		return
	}
	o := Options{Scope: "auto"}
	if waits {
		o.Scope = "all"
	}
	if err := s.Regenerate(ctx, o); err != nil && !errors.Is(err, ErrBusy) {
		s.log().Warn("homelab map: regeneration failed", "err", err)
	}
}

// analysisDue: the AI is on, has drawn before, and its last look at the
// whole homelab (or, before the first, its last pass) is AnalyzeEvery old.
func (s *Service) analysisDue(st State, now time.Time) bool {
	every := or(s.AnalyzeEvery, 7*24*time.Hour)
	if s.daily().On() {
		// It comes at a time of day, a while after the last one began: without
		// some slack a week would be eight days.
		every -= 12 * time.Hour
	} else if now.Before(st.NextAI) {
		return false
	}
	if !s.aiOn() || st.LastAI.IsZero() {
		return false
	}
	last := st.LastAnalysis
	if last.IsZero() {
		last = st.LastAI
	}
	return now.Sub(last) >= every
}

// Options of a regeneration. Scope: auto (the service's), changed, one, all.
type Options struct {
	Scope        string
	Diagram      string
	Instructions string
}

var (
	ErrBusy      = errors.New("The map is already being regenerated")
	ErrUnchanged = errors.New("Nothing has changed since the last generation")
	errTooLong   = errors.New("The generation took too long and was stopped")
	ErrNoFacts   = errors.New("Farranest has no facts about the homelab yet: add a machine first")
)

// MaxInstructions bounds a person's instructions.
const MaxInstructions = 1500

func (s *Service) acquire() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return ErrBusy
	}
	s.running = true
	return nil
}

func (s *Service) release() { s.mu.Lock(); s.running = false; s.mu.Unlock() }

// Running says whether a regeneration is under way.
func (s *Service) Running() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.running }

// Pending says whether the facts changed since the diagrams were drawn.
func (s *Service) Pending(ctx context.Context) bool {
	f := s.facts(ctx)
	st := s.Store.State(ctx)
	return !f.Empty() && (f.Fingerprint() != st.Fingerprint || s.Lang() != st.Lang)
}

// Start a regeneration in the background (the API's "Regenerate now").
// ErrUnchanged when the scope is "changed", there are no instructions and
// nothing changed.
func (s *Service) RegenerateNow(o Options) error {
	ctx := context.Background()
	if o.Scope == "" {
		o.Scope = "changed"
	}
	if o.Scope == "changed" && strings.TrimSpace(o.Instructions) == "" && !s.Pending(ctx) {
		if ds, _ := s.Store.List(ctx); len(ds) > 0 {
			return ErrUnchanged
		}
	}
	if From(s.Graph()).Empty() {
		return ErrNoFacts
	}
	if s.Running() {
		return ErrBusy
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), or(s.Limit, 2*time.Hour))
		defer cancel()
		if err := s.Regenerate(ctx, o); err != nil && !errors.Is(err, ErrBusy) {
			s.log().Warn("homelab map: regeneration failed", "err", err)
		}
	}()
	return nil
}

// plan is what one regeneration works on.
type plan struct {
	opts     Options
	facts    Facts
	prev     *Facts
	lang     string
	specs    map[string]Spec // the rules' diagrams for today's facts
	order    []string        // their names, overview first
	current  map[string]Diagram
	affected map[string]string // name → why
	gone     []string          // diagrams of the rules whose subject left
	// analysis: the agent looks at the whole homelab and may propose topic
	// diagrams (scope all, the weekly pass, the first generation).
	analysis bool
}

// Regenerate redraws what the scope says. It records the run in the state
// either way; an error leaves the diagrams in force untouched.
func (s *Service) Regenerate(ctx context.Context, o Options) error {
	if err := s.acquire(); err != nil {
		return err
	}
	defer s.release()
	start := s.now()
	p, err := s.plan(ctx, o)
	if err != nil {
		return err
	}
	run := Run{At: start, Scope: o.Scope, By: "rules", Instructions: strings.TrimSpace(o.Instructions)}
	for n := range p.affected {
		run.Affected = append(run.Affected, n)
	}
	sort.Strings(run.Affected)
	var put []Diagram
	var deleted []string
	if s.aiOn() {
		run.By = "ai"
		put, deleted, err = s.aiPass(ctx, p, &run)
		if err != nil && (p.prev == nil || errors.Is(err, perfiles.ErrOff)) {
			err = errors.Join(err, s.standIn(ctx, p))
		}
	} else {
		put, deleted, err = s.rulesPass(ctx, p, &run)
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		// Out of time is a failure like any other: it is told and waited
		// after. A hub that stops cancels ctx instead, and nothing is kept.
		ctx = context.WithoutCancel(ctx)
		if err != nil {
			err = errTooLong
		}
	}
	run.Duration = s.now().Sub(start).Milliseconds()
	st := s.Store.State(ctx)
	if run.By == "ai" {
		st.NoAnswer = !run.answered
		if run.answered {
			st.LastAI = s.now()
			if p.analysis {
				st.LastAnalysis = st.LastAI
			}
			if o.Scope == "all" {
				st.LastDaily = st.LastAI
			}
		}
		// A quick failure does not shorten a wait already set.
		if next := s.now().Add(s.aiWait(run, err)); run.answered || next.After(st.NextAI) {
			st.NextAI = next
		}
	}
	if err == nil {
		err = s.Store.Save(ctx, put, deleted)
	}
	if err != nil {
		run.Error = err.Error()
	} else {
		for _, d := range put {
			run.Redone = append(run.Redone, d.Name)
		}
		sort.Strings(run.Redone)
		st.Failed, st.Missing = leftOut(p, st.Failed, run.failed, put, deleted)
		// A diagram for one name does not bring the rest up to date: the
		// baseline moves only when the scope covered every change, and those
		// of a diagram that failed are still owed.
		if o.Scope != "one" && !owed(run.failed) {
			st.Facts, st.Fingerprint, st.Lang, st.Changed = &p.facts, p.facts.Fingerprint(), p.lang, time.Time{}
		}
	}
	if run.By == "rules" {
		st.NextRules = time.Time{}
		if err != nil || owed(run.failed) {
			st.NextRules = s.now().Add(schedule.Retry(time.Duration(run.Duration)*time.Millisecond, or(s.AIEvery, 6*time.Hour)))
		}
	}
	st.Last = &run
	s.Store.SetState(ctx, st)
	return err
}

// owed says whether another try could draw any of the failures: not those that
// only the AI draws, while there is none.
func owed(fs []Failure) bool {
	return slices.ContainsFunc(fs, func(f Failure) bool { return f.Reason != "noAi" })
}

// leftOut is what stays untold after a saved run: the failures of this one,
// the earlier ones it did not go over, and, while there are any, what no
// diagram in force shows.
func leftOut(p *plan, before, now []Failure, put []Diagram, deleted []string) ([]Failure, []string) {
	final := finalSet(p.current, put, deleted)
	redone := map[string]bool{}
	for _, d := range put {
		redone[d.Name] = true
	}
	var failed []Failure
	for _, f := range before {
		_, shown := final[f.Name]
		if _, asked := p.affected[f.Name]; shown && !asked && !redone[f.Name] {
			failed = append(failed, f)
		}
	}
	failed = append(failed, now...)
	if len(failed) == 0 {
		return nil, nil
	}
	apps, routes := uncovered(p.facts, Visible(irFiles(final)))
	var missing []string
	for _, a := range apps {
		missing = append(missing, a.Key)
	}
	return failed, append(missing, routes...)
}

// aiWait is how long after a run the next automatic AI pass may come. Asking
// again soon helps neither after an answer nor with the month's budget spent.
func (s *Service) aiWait(run Run, err error) time.Duration {
	every := or(s.AIEvery, 6*time.Hour)
	if run.answered || errors.Is(err, perfiles.ErrOff) {
		return every
	}
	return schedule.Retry(time.Duration(run.Duration)*time.Millisecond, every)
}

// standIn keeps the rules' diagrams up to date while the AI has not managed its
// first generation or cannot be asked (its budget is spent). The AI's own stay
// as they are, and so does the baseline: the AI still owes the changes.
func (s *Service) standIn(ctx context.Context, p *plan) error {
	p.affected = map[string]string{}
	for n, sp := range p.specs {
		if d, ok := p.current[n]; !ok || d.By == "rules" && d.IR != string(sp.IR) {
			p.affected[n] = "waiting for the AI"
		}
	}
	put, deleted, err := s.rulesPass(ctx, p, &Run{})
	if err != nil || len(put)+len(deleted) == 0 {
		return err
	}
	return s.Store.Save(ctx, put, deleted)
}

func (s *Service) plan(ctx context.Context, o Options) (*plan, error) {
	f := s.facts(ctx)
	if f.Empty() {
		return nil, ErrNoFacts
	}
	cur, err := s.Store.All(ctx)
	if err != nil {
		return nil, err
	}
	st := s.Store.State(ctx)
	p := &plan{opts: o, facts: f, prev: st.Facts, lang: s.Lang(), specs: map[string]Spec{}, current: cur, affected: map[string]string{},
		analysis: o.Scope == "all" || st.Facts == nil}
	var brands []string
	if ref, err := s.Renderer.Reference(ctx, "architecture"); err == nil {
		brands = ref.Brands
	}
	for _, sp := range Build(f, p.lang, brands) {
		p.specs[sp.Name] = sp
		p.order = append(p.order, sp.Name)
	}
	for n := range cur {
		if isRulesName(n) && p.specs[n].Name == "" {
			p.gone = append(p.gone, n)
		}
	}
	sort.Strings(p.gone)
	switch o.Scope {
	case "one":
		if _, ok := cur[o.Diagram]; !ok {
			if _, ok := p.specs[o.Diagram]; !ok {
				return nil, fmt.Errorf("There is no diagram %q", o.Diagram)
			}
		}
		p.affected[o.Diagram] = "asked for"
		// The changes stay pending, and with them the diagrams that go.
		p.gone = slices.DeleteFunc(p.gone, func(n string) bool { return n != o.Diagram })
	case "all":
		for n := range p.specs {
			p.affected[n] = "all"
		}
		for n := range cur {
			if !slicesContains(p.gone, n) {
				p.affected[n] = "all"
			}
		}
	default:
		p.affected = Affected(f, st.Facts, p.lang != st.Lang, p.specs, cur)
		if strings.TrimSpace(o.Instructions) != "" && len(p.affected) == 0 {
			for n := range cur {
				p.affected[n] = "asked for"
			}
		}
		// What the changes don't name: totals and texts about another machine in
		// a diagram of the rules, and links to a diagram that goes.
		stay := finalSet(cur, nil, p.gone)
		for n := range p.specs {
			stay[n] = cur[n]
		}
		for n, d := range cur {
			if _, ok := p.affected[n]; ok || slicesContains(p.gone, n) {
				continue
			}
			if sp, ok := p.specs[n]; ok && d.By == "rules" && d.IR != string(sp.IR) {
				p.affected[n] = "out of date"
			} else if unlink(d.IR, stay) != nil {
				p.affected[n] = "links to a diagram that is gone"
			}
		}
	}
	return p, nil
}

func isRulesName(n string) bool { return n == Overview || strings.HasPrefix(n, "machine-") }

func slicesContains(l []string, s string) bool {
	for _, v := range l {
		if v == s {
			return true
		}
	}
	return false
}

// rulesPass renders the rules' diagrams the plan touches. One that fails does
// not take the others with it; with none drawn, the run fails.
func (s *Service) rulesPass(ctx context.Context, p *plan, run *Run) ([]Diagram, []string, error) {
	put := map[string]Diagram{}
	var firstErr error
	for _, name := range p.order {
		if _, ok := p.affected[name]; !ok {
			continue
		}
		d, res, err := s.render(ctx, p.specs[name], false)
		why := "renderer"
		if err == nil && !res.OK {
			why, err = "rejected", fmt.Errorf("archify refused %s (%s): %s", name, res.FailedGate, diagSummary(res.Diagnostics, 3))
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil, err
			}
			s.log().Warn("homelab map: a diagram was not redrawn", "diagram", name, "err", err)
			firstErr = cmp.Or(firstErr, err)
			_, kept := p.current[name]
			run.failed = append(run.failed, Failure{Name: name, Title: clean(title(p.specs[name].IR), 120), Reason: why, Kept: kept})
			continue
		}
		d.By, d.Position = "rules", s.position(p, name)
		put[name] = d
	}
	if len(put) == 0 && firstErr != nil {
		return nil, nil, firstErr
	}
	// A diagram the agent added stays; one of the rules goes with its subject.
	deleted := append([]string{}, p.gone...)
	final := finalSet(p.current, values(put), deleted)
	if len(run.failed) > 0 {
		s.unlinkMissing(ctx, final, put)
	}
	for _, n := range slices.Sorted(maps.Keys(p.affected)) {
		if _, ok := p.specs[n]; !ok && !slicesContains(p.gone, n) {
			run.failed = append(run.failed, Failure{Name: n, Title: p.current[n].Title, Reason: "noAi", Kept: true})
		}
	}
	if len(final) > 0 {
		if miss := Missing(p.facts, Visible(irFiles(final))); len(miss) > 0 {
			run.Summary = "Not in any diagram: " + strings.Join(clipList(miss, 8), "; ")
		}
	}
	return values(put), deleted, nil
}

func (s *Service) position(p *plan, name string) int {
	for i, n := range p.order {
		if n == name {
			return i
		}
	}
	if d, ok := p.current[name]; ok {
		return d.Position
	}
	return len(p.order)
}

// render runs one spec through archify and makes the stored diagram.
func (s *Service) render(ctx context.Context, sp Spec, captures bool) (Diagram, archify.FinalizeResult, error) {
	res, err := s.Renderer.Finalize(ctx, archify.FinalizeRequest{Name: sp.Name, Type: sp.Type, IR: sp.IR, Quality: "showcase", Captures: captures, Story: sp.Story})
	if err != nil {
		return Diagram{}, res, err
	}
	d := Diagram{Name: sp.Name, Type: sp.Type, Title: clean(title(sp.IR)), IR: string(sp.IR), HTML: res.HTML, GeneratedAt: s.now()}
	if res.OK {
		if err := validHTML(res.HTML); err != nil {
			return d, res, fmt.Errorf("%s: %w", sp.Name, err)
		}
		if len(sp.Story) > 0 && res.Stage != "" {
			d.Story, d.Stage = string(sp.Story), res.Stage
		}
	}
	return d, res, nil
}

// finalSet is what would be in force after saving.
func finalSet(cur map[string]Diagram, put []Diagram, deleted []string) map[string]Diagram {
	out := map[string]Diagram{}
	for n, d := range cur {
		out[n] = d
	}
	for _, d := range put {
		out[d.Name] = d
	}
	for _, n := range deleted {
		delete(out, n)
	}
	return out
}

// irFiles is the diagrams as files for the coverage check.
func irFiles(ds map[string]Diagram) map[string][]byte {
	out := map[string][]byte{}
	for n, d := range ds {
		out[n+"."+d.Type+".json"] = []byte(d.IR)
		out[n+".html"] = nil
	}
	return out
}

func diagSummary(ds []archify.Diagnostic, n int) string {
	var parts []string
	for i, d := range ds {
		if i == n {
			parts = append(parts, fmt.Sprintf("+%d more", len(ds)-n))
			break
		}
		parts = append(parts, d.Code+": "+clean(d.Message, 200))
	}
	return strings.Join(parts, "; ")
}

func clipList(l []string, n int) []string {
	if len(l) <= n {
		return l
	}
	return append(append([]string{}, l[:n]...), fmt.Sprintf("+%d more", len(l)-n))
}
