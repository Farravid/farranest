package diagrams

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/homelab"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/schedule"
)

// day is a home whose diagrams agent works at 06:00, on a fake clock, with its
// first map already drawn on 1 December at 10:00.
type day struct {
	t     *testing.T
	s     *Service
	g     *homelab.Graph
	model *fakeModel
	now   time.Time
}

func newDay(t *testing.T) *day {
	d := &day{t: t, g: demoGraph(t), now: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	d.model = &fakeModel{local: true, reply: deliver(t, "", "")}
	d.model.spend = func() { d.now = d.now.Add(time.Second) }
	d.s, _ = newService(t, d.g, d.model)
	d.s.Now = func() time.Time { return d.now }
	d.s.Daily = func() schedule.Daily { return schedule.Daily{At: "06:00", Loc: time.UTC} }
	d.s.Step(context.Background())
	if n := d.passes(); n != 1 {
		t.Fatalf("a new install draws its first map right away: %d passes", n)
	}
	return d
}

// passes is how many times the model was asked to draw.
func (d *day) passes() int {
	n := 0
	for _, m := range d.model.modes() {
		if m == "regenerate" {
			n++
		}
	}
	return n
}

// until runs the hub up to a day of December at a time, and returns when the
// model was asked meanwhile.
func (d *day) until(dd, h, m int) []string {
	var at []string
	for end := time.Date(2026, 12, dd, h, m, 0, 0, time.UTC); d.now.Before(end); d.now = d.now.Truncate(time.Minute).Add(time.Minute) {
		before, now := d.passes(), d.now
		d.s.Step(context.Background())
		if d.passes() > before {
			at = append(at, now.Format("02 15:04"))
		}
	}
	return at
}

func (d *day) want(what string, got []string, want ...string) {
	d.t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		d.t.Fatalf("%s: asked at %v, expected %v", what, got, want)
	}
}

func (d *day) next() time.Time {
	d.t.Helper()
	n := d.s.NextPass(context.Background())
	if n == nil {
		d.t.Fatal("no next pass")
	}
	return *n
}

// A model that reports no tokens is asked once a day, about the whole homelab,
// whatever changes in between.
func TestDailyOnePassForTheDaysChanges(t *testing.T) {
	d := newDay(t)
	setPort(d.g, "3999/tcp")
	d.want("a change after the first map", d.until(1, 15, 0))
	setPort(d.g, "4000/tcp")
	if n := d.next(); !n.Equal(time.Date(2026, 12, 2, 6, 0, 0, 0, time.UTC)) {
		t.Fatalf("next pass at %v", n)
	}
	d.want("the night", d.until(2, 7, 0), "02 06:00")
	if st := d.s.Store.State(context.Background()); st.Last.Scope != "all" || st.Last.Error != "" {
		t.Fatalf("the day's pass: %+v", st.Last)
	}
	setPort(d.g, "4001/tcp")
	d.want("a second change the same day", d.until(3, 5, 59))
	d.want("its day", d.until(3, 6, 30), "03 06:00")
}

// Nothing changed: nobody asks the model until the weekly analysis, and what
// changes after the day's time waits for the next day.
func TestDailyWithoutChanges(t *testing.T) {
	d := newDay(t)
	d.want("a quiet week", d.until(8, 5, 0))
	d.want("the weekly analysis", d.until(9, 5, 0), "08 06:00")
	d.want("a quiet day", d.until(9, 9, 0))
	setPort(d.g, "3999/tcp")
	d.want("a change after a quiet 06:00", d.until(10, 5, 0))
	d.want("next day", d.until(10, 7, 0), "10 06:00")
}

// A pass the hub missed goes out when it is back, once; a day missed whole
// goes out with the next one.
func TestDailyHubOffAtItsTime(t *testing.T) {
	d := newDay(t)
	setPort(d.g, "3999/tcp")
	d.until(2, 5, 0)
	d.now = time.Date(2026, 12, 2, 11, 30, 0, 0, time.UTC)
	d.want("back at 11:30", d.until(3, 5, 0), "02 11:30")
}

// With the model down the pass is tried again the same day, waiting more the
// longer it takes to fail, until it answers.
func TestDailyModelDown(t *testing.T) {
	d := newDay(t)
	setPort(d.g, "3999/tcp")
	d.until(2, 5, 59)
	d.model.fail = errors.New("the AI answered HTTP 500")
	d.model.spend = func() { d.now = d.now.Add(6 * time.Minute) }
	got := d.until(2, 11, 0)
	d.want("while it is down", got, "02 06:00", "02 08:06", "02 10:12")
	d.model.fail = nil
	d.model.spend = func() { d.now = d.now.Add(time.Second) }
	if n := d.next(); n.Day() != 2 || n.Hour() != 12 {
		t.Fatalf("the page would say %v", n)
	}
	d.want("back", d.until(3, 5, 0), "02 12:18")
}

// The model answered and its work was not kept: that was the day's pass.
func TestDailyAnswerNotKept(t *testing.T) {
	d := newDay(t)
	setPort(d.g, "3999/tcp")
	d.model.reply = deliver(t, "sonarr", "")
	d.want("refused", d.until(3, 5, 0), "02 06:00")
	d.want("the change is still owed", d.until(3, 7, 0), "03 06:00")
}

// The same after a day with nothing to do, whose pass was settled without
// asking.
func TestDailyAnswerNotKeptAfterAQuietDay(t *testing.T) {
	d := newDay(t)
	d.want("a quiet day", d.until(2, 9, 0))
	setPort(d.g, "3999/tcp")
	d.model.reply = deliver(t, "sonarr", "")
	d.want("refused", d.until(4, 5, 0), "03 06:00")
}

// With the budget spent the rules draw what the AI has not: a machine that is
// new since its last pass.
func TestBudgetSpentRulesDrawWhatIsNew(t *testing.T) {
	d := newDay(t)
	d.model.fail = fmt.Errorf("%w: monthly budget used up", perfiles.ErrOff)
	mid := int64(9)
	d.g.Nodes = append(d.g.Nodes, homelab.Node{ID: "machine:9", Kind: "machine", Label: "borea", MachineID: &mid},
		homelab.Node{ID: "ctr:9:mealie", Kind: "container", Label: "mealie", MachineID: &mid, Props: map[string]any{"image": "mealie:1", "project": "food"}})
	d.until(2, 7, 0)
	ds, _ := d.s.Store.All(context.Background())
	if ds["machine-borea"].By != "rules" || ds[Overview].By != "ai" {
		t.Fatalf("borea by %q, overview by %q", ds["machine-borea"].By, ds[Overview].By)
	}
}

// What a person asks for does not wait, and leaves the day's pass with nothing
// to do if it drew everything.
func TestDailyPersonDoesNotWait(t *testing.T) {
	d := newDay(t)
	setPort(d.g, "3999/tcp")
	d.until(1, 12, 0)
	before := d.passes()
	if err := d.s.Regenerate(context.Background(), Options{Scope: "all"}); err != nil || d.passes() != before+1 {
		t.Fatalf("%v, %d passes", err, d.passes()-before)
	}
	d.want("nothing left", d.until(2, 9, 0))
}

// Another time of day, or none, counts from the next look.
func TestDailyTimeChanges(t *testing.T) {
	d := newDay(t)
	setPort(d.g, "3999/tcp")
	d.until(1, 12, 0)
	chosen := d.now
	d.s.Daily = func() schedule.Daily { return schedule.Daily{At: "11:00", Loc: time.UTC, Since: chosen} }
	d.want("a time already past", d.until(1, 23, 0))
	d.s.Daily = func() schedule.Daily { return schedule.Daily{At: "23:30", Loc: time.UTC, Since: d.now} }
	since := d.now
	d.s.Daily = func() schedule.Daily { return schedule.Daily{At: "23:30", Loc: time.UTC, Since: since} }
	d.want("a time still to come", d.until(2, 1, 0), "01 23:30")
	setPort(d.g, "4000/tcp")
	d.s.Daily = nil
	if d.s.NextPass(context.Background()) != nil {
		t.Fatal("right away has no next pass")
	}
	if got := d.until(2, 9, 0); len(got) != 1 {
		t.Fatalf("right away: %v", got)
	}
}

// With the month's budget spent the AI's diagrams stay, and it is not asked
// every minute, neither for the weekly analysis nor for a change.
func TestBudgetSpentKeepsTheAIsDiagrams(t *testing.T) {
	for name, daily := range map[string]bool{"right away": false, "once a day": true} {
		t.Run(name, func(t *testing.T) {
			d := newDay(t)
			if !daily {
				d.s.Daily = nil
			}
			ctx := context.Background()
			was, _ := d.s.Store.All(ctx)
			d.until(7, 23, 0)
			d.model.fail = fmt.Errorf("%w: monthly budget used up", perfiles.ErrOff)
			got := d.until(9, 5, 0)
			if len(got) == 0 || len(got) > 5 {
				t.Fatalf("the weekly analysis was tried %d times", len(got))
			}
			setPort(d.g, "3999/tcp")
			if got := d.until(10, 5, 0); len(got) > 5 {
				t.Fatalf("a change was tried %d times", len(got))
			}
			ds, _ := d.s.Store.All(ctx)
			for n, x := range ds {
				if x.By != "ai" || x.IR != was[n].IR {
					t.Fatalf("%s is now by %s", n, x.By)
				}
			}
			if !d.s.Pending(ctx) {
				t.Fatal("the change is no longer owed")
			}
			// The budget is back: the change is drawn, and right away the weekly
			// analysis comes apart.
			d.model.fail = nil
			d.model.reply = func(perfiles.Call, int) string { return `{"diagrams": [], "deleted": [], "summary": "Seen."}` }
			if got := d.until(11, 7, 0); len(got) != map[bool]int{true: 1, false: 2}[daily] || d.s.Pending(ctx) {
				t.Fatalf("with budget again: %v", got)
			}
		})
	}
}

// slowModel answers nothing until its context ends.
type slowModel struct{ in chan struct{} }

func (m slowModel) Run(ctx context.Context, _ perfiles.Call) (perfiles.Reply, error) {
	close(m.in)
	<-ctx.Done()
	return perfiles.Reply{}, ctx.Err()
}
func (slowModel) Correct(context.Context, perfiles.Correction) {}

// A manual generation that uses up its time says so and sets the wait; a hub
// that stops halfway keeps nothing.
func TestGenerationOutOfTime(t *testing.T) {
	d := newDay(t)
	ctx := context.Background()
	was := d.s.Store.State(ctx)
	slow := slowModel{in: make(chan struct{})}
	d.s.Agents, d.s.Limit = slow, 20*time.Millisecond
	if err := d.s.RegenerateNow(Options{Scope: "all"}); err != nil {
		t.Fatal(err)
	}
	<-slow.in
	for end := time.Now().Add(5 * time.Second); d.s.Running() && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	st := d.s.Store.State(ctx)
	if st.Last == nil || st.Last.Error != errTooLong.Error() || !st.NoAnswer {
		t.Fatalf("out of time: %+v", st.Last)
	}
	if st.Fingerprint != was.Fingerprint {
		t.Fatal("the diagrams in force changed")
	}

	slow = slowModel{in: make(chan struct{})}
	d.s.Agents = slow
	stop, cancel := context.WithCancel(ctx)
	go func() { <-slow.in; cancel() }()
	d.now = d.now.Add(time.Hour)
	d.s.Regenerate(stop, Options{Scope: "one", Diagram: Overview})
	if got := d.s.Store.State(ctx); !got.Last.At.Equal(st.Last.At) {
		t.Fatalf("a hub that stops kept %+v", got.Last)
	}
}
