package pilot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/schedule"
)

type fakeAI struct {
	asked []string // "kind n"
	fail  error
}

func (f *fakeAI) Suggest(_ context.Context, kind string, items []map[string]string) (map[string]map[string]string, error) {
	f.asked = append(f.asked, fmt.Sprintf("%s %d", kind, len(items)))
	return nil, f.fail
}

// aiWorld is a home with n devices only the AI can name.
func aiWorld(t *testing.T, at string, n int) (*world, *fakeAI) {
	w := newWorld(t)
	w.set.UseAI = true
	ai := &fakeAI{}
	w.p.AI = func() (Suggester, AIInfo) { return ai, AIInfo{} }
	w.p.AIDaily = func() schedule.Daily { return schedule.Daily{At: at, Loc: time.UTC} }
	w.devices(n)
	return w, ai
}

func (w *world) devices(n int) {
	var ds []string
	for i := range n {
		ds = append(ds, fmt.Sprintf(`{"mac":"02:00:00:00:00:%02x","ip":"192.0.2.%d","vendor":"Acme"}`, i, i+10))
	}
	w.doer.resp = map[string]string{"GET /api/v1/devices?filter=all": "[" + strings.Join(ds, ",") + "]", "GET /api/v1/services": "[]"}
}

func (w *world) round(h, m int) {
	w.now = time.Date(2026, 11, w.now.Day(), h, m, 0, 0, time.UTC)
	w.p.Detect(context.Background())
}

// named is how many devices the pilot has dealt with.
func (w *world) named() int {
	var n int
	w.p.DB.QueryRow(`SELECT COUNT(*) FROM pilot_actions WHERE action LIKE '%name%'`).Scan(&n)
	return n
}

func (f *fakeAI) want(t *testing.T, what string, want ...string) {
	t.Helper()
	if fmt.Sprint(f.asked) != fmt.Sprint(want) {
		t.Fatalf("%s: asked %v, expected %v", what, f.asked, want)
	}
	f.asked = nil
}

func TestInventoryRightAway(t *testing.T) {
	w, ai := aiWorld(t, "", 50)
	w.round(10, 0)
	ai.want(t, "each round", "device 40")
	if w.p.NextAI(context.Background()) != nil {
		t.Fatal("right away has no next pass")
	}
}

// Once a day it is asked about everything there is, in one go; until then the
// rules leave those devices for it.
func TestInventoryOnceADay(t *testing.T) {
	w, ai := aiWorld(t, "20:00", 50)
	w.round(10, 0)
	w.round(19, 59)
	ai.want(t, "before its time")
	if n := w.named(); n != 0 {
		t.Fatalf("the rules named %d devices the AI has not seen", n)
	}
	if n := w.p.NextAI(context.Background()); n == nil || !n.Equal(time.Date(2026, 11, 28, 20, 0, 0, 0, time.UTC)) {
		t.Fatalf("next at %v", n)
	}
	w.round(20, 1)
	ai.want(t, "at its time", "device 40", "device 10")
	if w.named() == 0 {
		t.Fatal("what the AI leaves out gets the maker's name")
	}
	w.devices(51)
	w.round(21, 0)
	ai.want(t, "a new device the same day")
	w.now = w.now.AddDate(0, 0, 1)
	w.round(20, 0)
	ai.want(t, "the next day", "device 40", "device 11")
	w.now = w.now.AddDate(0, 0, 1)
	w.round(20, 0)
	ai.want(t, "the same devices another day")
}

func TestInventoryPersonDoesNotWait(t *testing.T) {
	w, ai := aiWorld(t, "20:00", 2)
	w.p.detect(context.Background(), true)
	ai.want(t, "a person's round", "device 2")
	w.round(20, 0)
	ai.want(t, "already asked")
}

func TestInventoryModelDown(t *testing.T) {
	w, ai := aiWorld(t, "20:00", 2)
	ai.fail = errors.New("connection refused")
	w.round(20, 0)
	ai.want(t, "down", "device 2")
	if w.named() != 0 {
		t.Fatal("the rules did not wait for the AI")
	}
	ai.fail = nil
	w.round(20, 30)
	ai.want(t, "back the same day", "device 2")
	w.round(21, 0)
	ai.want(t, "once")
}

// hub runs the loop's work until a time of another day: the detectors at the
// minutes that end in 3, and what goes out every minute. It returns when the AI
// was asked.
func (w *world) hub(ai *fakeAI, days, h, m int) []string {
	var at []string
	for end := time.Date(2026, 11, w.now.Day()+days, h, m, 0, 0, time.UTC); w.now.Before(end); w.now = w.now.Add(time.Minute) {
		n := len(ai.asked)
		w.p.minute(context.Background())
		if w.now.Minute()%10 == 3 {
			w.p.Detect(context.Background())
		}
		for range len(ai.asked) - n {
			at = append(at, w.now.Format("02 15:04"))
		}
	}
	ai.asked = nil
	return at
}

func wantAt(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%s: asked at %v, expected %v", what, got, want)
	}
}

// The last minutes of the day have no round of the detectors after them.
func TestInventoryJustBeforeMidnight(t *testing.T) {
	for m := 50; m < 60; m++ {
		w, ai := aiWorld(t, fmt.Sprintf("23:%d", m), 2)
		w.now = time.Date(2026, 11, 28, 23, 40, 0, 0, time.UTC)
		wantAt(t, "the first day", w.hub(ai, 1, 1, 0), fmt.Sprintf("28 23:%d", m))
		w.devices(3)
		wantAt(t, "the second", w.hub(ai, 1, 1, 0), fmt.Sprintf("29 23:%d", m))
	}
}

// A model that is off fails at once: it is tried again with each round of the
// detectors, not every minute.
func TestInventoryModelDownWaits(t *testing.T) {
	w, ai := aiWorld(t, "20:00", 2)
	ai.fail = errors.New("connection refused")
	wantAt(t, "down", w.hub(ai, 0, 20, 25), "28 20:00", "28 20:10", "28 20:20")
	ai.fail = nil
	wantAt(t, "back", w.hub(ai, 0, 23, 0), "28 20:30")
}

// With the budget spent the rules decide, as without AI, and it is not asked
// again for hours.
func TestInventoryBudgetSpent(t *testing.T) {
	w, ai := aiWorld(t, "10:30", 2)
	w.doer.resp["GET /api/v1/services"] = `[{"id":1,"name":"zzz"}]`
	ai.fail = fmt.Errorf("%w: monthly budget used up", perfiles.ErrOff)
	wantAt(t, "no budget", w.hub(ai, 1, 10, 0), "28 10:30", "28 16:30", "28 22:30")
	if w.named() == 0 {
		t.Fatal("the rules did not decide")
	}
}

type badJSON struct{}

func (badJSON) Run(_ context.Context, c perfiles.Call) (perfiles.Reply, error) {
	_, err := c.Outcome("I would call it a plug")
	return perfiles.Reply{Text: "I would call it a plug"}, err
}
func (badJSON) Correct(context.Context, perfiles.Correction) {}

// An answer that cannot be read is an answer: asking again the same day would
// spend the same again.
func TestUnreadableAnswerCountsAsAnswered(t *testing.T) {
	if _, err := (AISuggester{Agents: badJSON{}}).Suggest(context.Background(), "device", []map[string]string{{"id": "a"}}); err != nil {
		t.Fatal(err)
	}
}

// twice answers with a shape that is only half right, and then well.
type twice struct{}

func (twice) Run(_ context.Context, c perfiles.Call) (perfiles.Reply, error) {
	c.Outcome(`{"a":{"name":"Wrong"},"b":7}`)
	const good = `{"c":{"name":"Shelly plug"}}`
	_, err := c.Outcome(good)
	return perfiles.Reply{Text: good}, err
}

func (twice) Correct(context.Context, perfiles.Correction) {}

func TestCorrectedAnswerStandsAlone(t *testing.T) {
	got, err := (AISuggester{Agents: twice{}}).Suggest(context.Background(), "device", []map[string]string{{"id": "c"}})
	if err != nil || len(got) != 1 || got["c"]["name"] != "Shelly plug" {
		t.Fatalf("%v %v", got, err)
	}
}
