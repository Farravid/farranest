// Package housereview looks at the whole house once a day for what is not an
// incident yet: a disk that will be full in two weeks, a backup that shrank, an
// app that points at something that is gone. The code reads everything and finds
// the odd things, each with a datum it can read again; the review agent looks
// into them, decides which deserve a person's time and says why.
package housereview

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/appedit"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/schedule"
)

// Agent and Mode are the profile of internal/perfiles.
const (
	Agent = "review"
	Mode  = "house"
)

// Remedy is a task a person wrote to fix a known problem of a machine.
type Remedy struct {
	ID          int64
	Name, Title string
}

type Service struct {
	Store Store
	// Gather reads what Farranest knows of the house, once per review.
	Gather func(ctx context.Context) House
	// Series are a machine's metrics of the last weeks.
	Series func(ctx context.Context, machine int64, keys []string) ([]fleet.Point, error)
	Logs   LogReader
	// Health is a container's healthcheck with its last checks (nil: it has none).
	Health func(ctx context.Context, container string) (*agentproto.LookHealth, error)
	// Diagnose is what the diagnosis of a machine finds abnormal, and what it
	// could not read.
	Diagnose func(ctx context.Context, machine int64) (abnormal, unread []string, err error)
	Remedies func(ctx context.Context, machine int64) []Remedy
	// PrepareEdit works out what a change of configuration does, for the
	// person who approves it.
	PrepareEdit func(ctx context.Context, container string, in *appedit.Input) (string, error)
	// PrepareCommand checks a command, and gives the name of its machine and
	// what the approval is tied to.
	PrepareCommand func(ctx context.Context, machine int64, command, why string) (name, sha256, seen, reason string, err error)
	Agents         perfiles.Runner
	// AIOn says whether the agent has a model: without one there is no review.
	AIOn  func() bool
	Daily func() schedule.Daily
	// Notify sends a notice, and PageURL is the address of a page for it.
	Notify  func(notify.Notification)
	PageURL func(page string) string
	Lang    func() string
	Now     func() time.Time
	Log     *slog.Logger
	// Tick is how often the clock is looked at (default 1 min), and Limit how
	// long a review may take (default 3 h).
	Tick, Limit time.Duration

	mu      sync.Mutex
	running bool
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

func (s *Service) limit() time.Duration {
	if s.Limit > 0 {
		return s.Limit
	}
	return 3 * time.Hour
}

// On: the agent has a model.
func (s *Service) On() bool { return s.AIOn != nil && s.AIOn() }

// Next is when the next review goes out by itself; nil without a model or a
// time of day.
func (s *Service) Next(ctx context.Context) *time.Time {
	d := s.Daily()
	if !s.On() || !d.On() {
		return nil
	}
	st, now := s.Store.state(ctx), s.now()
	last := st.LastDaily
	if last.IsZero() {
		last = now
	}
	t := d.Next(now, last, st.RetryAt)
	return &t
}

// Last is how the last review went; nil before the first.
func (s *Service) Last(ctx context.Context) *Run { return s.Store.state(ctx).Last }

// Start looks at the clock until ctx ends. The first look waits: right after a
// start the machines have not reported yet.
func (s *Service) Start(ctx context.Context) {
	tick, first := time.Minute, 5*time.Minute
	if s.Tick > 0 {
		tick, first = s.Tick, s.Tick
	}
	t := time.NewTimer(first)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.Step(ctx)
		t.Reset(tick)
	}
}

// Step reviews the house when today's review is due.
func (s *Service) Step(ctx context.Context) {
	d := s.Daily()
	if !s.On() || !d.On() {
		return
	}
	st, now := s.Store.state(ctx), s.now()
	if st.LastDaily.IsZero() {
		// The first one waits for its time too, instead of starting at the
		// moment a model is set up.
		st.LastDaily = now
		s.Store.setState(ctx, st)
	}
	if now.Before(st.RetryAt) || !d.Due(now, st.LastDaily) {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, s.limit())
	defer cancel()
	if err := s.Review(rctx, "schedule"); err != nil && !errors.Is(err, ErrBusy) {
		s.log().Warn("house review failed", "err", err)
	}
}

var (
	ErrBusy     = errors.New("The house is already being reviewed")
	ErrNoModel  = errors.New("The house review needs a model: choose one for its agent in Automation › Pilot")
	errNoAnswer = errors.New("The model gave no valid answer")
	errTooLong  = errors.New("The review took too long and was stopped")
)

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

// Running says whether a review is under way.
func (s *Service) Running() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.running }

// ReviewNow starts a review in the background, because a person asks for it.
func (s *Service) ReviewNow() error {
	if !s.On() {
		return ErrNoModel
	}
	if err := s.acquire(); err != nil {
		return err
	}
	go func() {
		defer s.release()
		ctx, cancel := context.WithTimeout(context.Background(), s.limit())
		defer cancel()
		if err := s.whole(ctx, "person"); err != nil {
			s.log().Warn("house review failed", "err", err)
		}
	}()
	return nil
}

// Review looks at the whole house once: the code reads it and writes down what
// is odd, the agent judges it part by part, and the person is told what is new.
func (s *Service) Review(ctx context.Context, by string) error {
	if err := s.acquire(); err != nil {
		return err
	}
	defer s.release()
	return s.whole(ctx, by)
}

func (s *Service) whole(ctx context.Context, by string) error {
	start := s.now()
	run := &Run{At: start, By: by, Unread: []Unread{}}
	answered, err := s.review(ctx, run)
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err() // the hub stops: the review is still owed
	}
	if ctx.Err() != nil {
		ctx, err = context.WithoutCancel(ctx), errTooLong
	}
	took := s.now().Sub(start)
	run.DurationMs = took.Milliseconds()
	st := s.Store.state(ctx)
	if err != nil {
		run.Error = err.Error()
	}
	if answered {
		st.LastDaily, st.RetryAt, st.Fails = s.now(), time.Time{}, 0
	} else {
		// Each try reads the whole house: a model that stays off is asked less
		// and less.
		wait := 5 * time.Minute << min(st.Fails, 7)
		st.RetryAt = s.now().Add(min(6*time.Hour, max(wait, schedule.Retry(took, 6*time.Hour))))
		st.Fails++
	}
	// A model that is off for a moment is asked again soon, and says what
	// deserves a notice; one that stays off can't keep what the code found quiet.
	if answered || st.Fails >= 3 {
		s.tell(ctx, start)
	}
	st.Last = run
	s.Store.setState(ctx, st)
	return err
}

// review says whether the model answered anything.
func (s *Service) review(ctx context.Context, run *Run) (bool, error) {
	h := s.Gather(ctx)
	h.Now = run.At
	run.Containers = len(h.Containers)
	open, err := s.Store.Open(ctx)
	if err != nil {
		return false, err
	}
	st := s.Store.state(ctx)
	v := newView(h, open, st.Restarts)
	var rs []reading
	for _, c := range checks {
		rs = append(rs, c(v)...)
	}
	more, odd := s.machines(ctx, v)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	res := v.settle(append(rs, more...))
	run.Unread = v.unreadList(res.unread)
	for _, m := range h.Machines {
		if m.Status != "pending" {
			run.Machines++
		}
	}
	if run.At.Sub(st.RestartsAt) > 20*time.Hour {
		st.Restarts, st.RestartsAt = map[string]restarts{}, run.At
		for _, c := range h.Containers {
			if c.RestartCount > 0 {
				st.Restarts[c.ID] = restarts{c.RestartCount, c.Created}
			}
		}
		s.Store.setState(ctx, st)
	}
	var asks []ask
	for _, c := range res.found {
		id, err := s.Store.put(ctx, c, run.At)
		if err != nil {
			return false, err
		}
		f, before := v.open[c.id()]
		if !before {
			run.New++
		}
		if f.KnownAt == nil {
			asks = append(asks, ask{Candidate: c, row: id, told: f.NotifiedAt, action: f.Action})
		}
	}
	for _, f := range open {
		if res.gone[f.id()] {
			if err := s.Store.end(ctx, f.ID, run.At); err != nil {
				return false, err
			}
		}
	}
	if err := s.Store.prune(ctx, run.At); err != nil {
		return false, err
	}
	answered, err := s.judge(ctx, h, asks, odd, run)
	now, lerr := s.Store.Open(ctx)
	run.Found = len(now)
	return answered, errors.Join(err, lerr)
}

// machines reads what takes a question to each machine: its metrics, its logs
// and its diagnosis, several machines at once. odd is what each diagnosis found
// abnormal.
func (s *Service) machines(ctx context.Context, v *view) (out []reading, odd map[int64][]string) {
	odd = map[int64][]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	turn := make(chan struct{}, 4)
	for _, m := range v.Machines {
		if _, ok := v.up[m.ID]; !ok {
			continue
		}
		wg.Go(func() {
			turn <- struct{}{}
			defer func() { <-turn }()
			var keys []string
			for _, d := range m.Disks {
				keys = append(keys, "disk:"+d.Mount)
			}
			pts, err := s.Series(ctx, m.ID, keys)
			own := v.disks(m, pts, err)
			own = append(own, s.logs(ctx, v, m)...)
			diag := Candidate{Kind: diagnosis, MachineID: m.ID, Name: m.Name}
			abnormal, unread, err := s.Diagnose(ctx, m.ID)
			if err != nil {
				own = append(own, unknown(diag, fmt.Sprintf("Its diagnosis failed: %s", clip(err.Error(), 200))))
			}
			for _, x := range unread {
				own = append(own, unknown(diag, fmt.Sprintf("Its diagnosis could not read: %s", clip(x, 200))))
			}
			mu.Lock()
			defer mu.Unlock()
			odd[m.ID] = abnormal
			out = append(out, own...)
		})
	}
	wg.Wait()
	return out, odd
}

const maxTold = 6 // findings with their own line in a notice

// tell sends one notice with what the person has not been told yet.
func (s *Service) tell(ctx context.Context, now time.Time) {
	open, err := s.Store.Open(ctx)
	if err != nil {
		s.log().Warn("house review: could not read what it found", "err", err)
		return
	}
	news := slices.DeleteFunc(open, func(f Finding) bool { return !f.news() })
	if len(news) == 0 {
		return
	}
	tr := func(format string, a ...any) string { return l10n.Translate(s.Lang(), fmt.Sprintf(format, a...)) }
	n := notify.Notification{Kind: "review.house", Severity: notify.SeverityInfo, Tags: []string{"house"}, Click: s.PageURL("/automation/review"),
		Title: tr("House review: %d new things to look at", len(news))}
	if len(news) == 1 {
		n.Title = tr("House review: one new thing to look at")
	}
	var lines []string
	for i, f := range news {
		if f.Level > 1 {
			n.Severity = notify.SeverityWarning
		}
		if err := s.Store.told(ctx, f, now); err != nil {
			s.log().Warn("house review: could not write down a notice", "err", err)
			return // told now, it would be told again tomorrow
		}
		switch {
		case i < maxTold:
			line := "• " + tr("%s", f.Title)
			if f.Why != "" && !f.command { // the agent's words may repeat the command
				line += ". " + clip(f.Why, 200)
			}
			if f.Action != "" {
				line += "\n  " + tr("%s", f.Action)
			}
			lines = append(lines, line)
		case i == maxTold:
			lines = append(lines, tr("And %d more", len(news)-maxTold))
		}
	}
	n.Message = strings.Join(lines, "\n")
	s.Notify(n)
}
