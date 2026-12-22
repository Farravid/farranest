package demo

import (
	"context"
	"math"
	"testing"
	"time"
)

// The demo charts should look like readings, not a drawn curve: the same
// minute always gives the same value, and a day has a few spikes.
func TestWaveIsRepeatableAndNoisy(t *testing.T) {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	spikes := 0
	for i := range 24 * 60 {
		at := start.Add(time.Duration(i) * time.Minute)
		v := wave(at, 50, 10, 37, 0)
		if v != wave(at, 50, 10, 37, 0) {
			t.Fatalf("wave(%v) is not repeatable", at)
		}
		// Sines and noise stay within 1.75 amp of base; past that is a spike.
		if math.Abs(v-50) > 17.5 {
			spikes++
		}
	}
	if spikes < 5 || spikes > 120 {
		t.Errorf("%d spiky minutes in a day, want a few dozen", spikes)
	}
}

// Before 04:30 the store's last cleanup is yesterday's, not today's yet to come.
func TestAtlasJobsPastTimesStayInThePast(t *testing.T) {
	now := time.Date(2026, 12, 19, 2, 4, 0, 0, time.UTC)
	r := atlasJobs(now, "copy-2-00000000")
	s := r.Stores[0]
	if s.GC.At > now.UnixMilli() {
		t.Errorf("last GC at %v, after now", time.UnixMilli(s.GC.At))
	}
	for _, g := range s.Groups {
		if g.Last > now.UnixMilli() {
			t.Errorf("group %s last backup at %v, after now", g.ID, time.UnixMilli(g.Last))
		}
	}
}

// A negative count reads no lines instead of panicking in make (CodeQL
// go/uncontrolled-allocation-size); a large one stops at 300.
func TestHostLogsBoundsCount(t *testing.T) {
	h := newHost(time.Now())
	name := h.cs[0].name
	if ls, err := h.Logs(context.Background(), name, -1); err != nil || len(ls) != 0 {
		t.Errorf("n=-1: %d lines, %v", len(ls), err)
	}
	if ls, err := h.Logs(context.Background(), name, 1<<40); err != nil || len(ls) != 300 {
		t.Errorf("n=2^40: %d lines, %v", len(ls), err)
	}
}
