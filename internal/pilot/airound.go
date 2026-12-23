package pilot

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/schedule"
)

// maxItems is how many things one question to the inventory agent carries.
const maxItems = 40

// aiEvery is the longest wait before a day's pass that failed is tried again,
// and the one with the budget spent.
const aiEvery = 6 * time.Hour

// State keys of the inventory agent's daily pass (pilot_state).
const (
	aiLast  = "ai_last"  // when the last one was settled
	aiRetry = "ai_retry" // not before, after one the model did not answer
	aiAsked = "ai_asked" // + kind: the things it was asked about last
)

// aiRound is the AI's part in one round of the detectors. An agent that works
// once a day is only asked at its time, about all there is at once, and not
// about the same things two days in a row. A person's round asks right away.
type aiRound struct {
	p     *Pilot
	sug   Suggester // nil: the rules decide on their own
	daily schedule.Daily
	open  bool // it may be asked in this round
	owed  bool // this round is the day's pass
	// failed: something could not be asked, so the day's pass is still owed.
	failed bool
	off    bool // it cannot be asked: its budget is spent
	start  time.Time
}

func (p *Pilot) aiRound(ctx context.Context, person bool) *aiRound {
	r := &aiRound{p: p, sug: p.suggester(), start: p.now()}
	if p.AIDaily != nil {
		r.daily = p.AIDaily()
	}
	if r.sug == nil || !r.daily.On() {
		r.open = true
		return r
	}
	last, retry := p.aiTimes(ctx)
	r.owed = !r.start.Before(retry) && r.daily.Due(r.start, last)
	r.open = person || r.owed
	return r
}

func (p *Pilot) aiTimes(ctx context.Context) (last, retry time.Time) {
	if t := p.stateTime(ctx, aiLast); t != nil {
		last = *t
	}
	if t := p.stateTime(ctx, aiRetry); t != nil {
		retry = *t
	}
	return last, retry
}

// NextAI is when the inventory agent's next daily pass goes out; nil when it
// works right away or the pilot does not use the AI.
func (p *Pilot) NextAI(ctx context.Context) *time.Time {
	if p.AIDaily == nil || p.suggester() == nil {
		return nil
	}
	d := p.AIDaily()
	if !d.On() {
		return nil
	}
	last, retry := p.aiTimes(ctx)
	t := d.Next(p.now(), last, retry)
	return &t
}

// ask gets the AI's suggestions for items. waits says that the AI still has to
// see them, so the rules must not settle them meanwhile.
func (r *aiRound) ask(ctx context.Context, kind string, items []map[string]string) (ans map[string]map[string]string, waits bool) {
	if r.sug == nil || len(items) == 0 {
		return nil, false
	}
	if !r.daily.On() {
		ans, _ = r.sug.Suggest(ctx, kind, items[:min(len(items), maxItems)])
		return ans, false
	}
	if r.off {
		return nil, false
	}
	ids := make([]string, 0, len(items))
	for _, it := range items {
		ids = append(ids, it["id"])
	}
	slices.Sort(ids)
	asked := strings.Split(r.p.stateText(ctx, aiAsked+kind), "\n")
	seen := !slices.ContainsFunc(ids, func(id string) bool { return !slices.Contains(asked, id) })
	if !r.open || r.owed && seen {
		return nil, !seen
	}
	ans = map[string]map[string]string{}
	for part := range slices.Chunk(items, maxItems) {
		some, err := r.sug.Suggest(ctx, kind, part)
		if errors.Is(err, perfiles.ErrOff) {
			// Its budget is spent: the rules decide, as without AI.
			r.off = true
			return ans, false
		}
		if err != nil {
			r.failed = true
			return ans, true
		}
		for id, s := range some {
			ans[id] = s
		}
	}
	r.p.putState(ctx, aiAsked+kind, strings.Join(ids, "\n"))
	return ans, false
}

// end settles the day's pass, or says when to try it again.
func (r *aiRound) end(ctx context.Context) {
	now := r.p.now()
	switch {
	case !r.owed || ctx.Err() != nil:
	case r.off:
		r.p.putState(ctx, aiRetry, now.Add(aiEvery).Format(time.RFC3339))
	case r.failed:
		// Every try leaves an entry in its activity: not sooner than a round.
		r.p.putState(ctx, aiRetry, now.Add(max(detectEvery, schedule.Retry(now.Sub(r.start), aiEvery))).Format(time.RFC3339))
	default:
		r.p.putState(ctx, aiLast, now.Format(time.RFC3339))
	}
}
