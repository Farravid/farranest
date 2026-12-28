package uptime

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestReplaceHandsOverDependentsAndWindows(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	create := func(name string, parents ...int64) int64 {
		t.Helper()
		v, err := te.Create(ctx, Config{Name: name, Type: "push", Interval: 3600, ParentIDs: parents})
		if err != nil {
			t.Fatal(err)
		}
		return v.ID
	}
	other, old := create("other"), create("old")
	kid := create("kid", other, old)
	heir := create("heir")
	twice := create("twice", old, heir)
	under := create("under", old)
	managed := create("managed", old)
	te.mu.Lock()
	te.mons[managed].configKey = "managed" // its parents are the file's
	te.mu.Unlock()
	c, _, _ := te.Snapshot(heir)
	c.ParentIDs = []int64{under} // the heir hangs from one that hung from the old one
	if _, err := te.Update(ctx, c); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	window := func(from time.Duration, ids ...int64) int64 {
		t.Helper()
		id, err := te.OpenWindow(ctx, Window{Name: "w", MonitorIDs: ids, StartsAt: now.Add(from), EndsAt: now.Add(from + time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	named, repeated, foreign := window(-time.Minute, other, old), window(24*time.Hour, old, heir), window(-time.Minute, other)

	parents := func(id int64) []int64 {
		c, _, _ := te.Snapshot(id)
		return c.ParentIDs
	}
	windows := func() map[int64][]int64 {
		ws, err := ListWindows(ctx, te.DB, now)
		if err != nil {
			t.Fatal(err)
		}
		out := map[int64][]int64{}
		for _, w := range ws {
			out[w.ID] = w.MonitorIDs
		}
		return out
	}

	// All of it or nothing.
	no := errors.New("no")
	if err := te.Replace(ctx, old, heir, func(*sql.Tx) error { return no }); !errors.Is(err, no) {
		t.Fatal(err)
	}
	if got := windows()[named]; !slices.Equal(got, []int64{other, old}) || !slices.Equal(parents(kid), []int64{other, old}) {
		t.Fatalf("after a refusal: window %v, parents %v", got, parents(kid))
	}

	if err := te.Replace(ctx, old, heir, nil); err != nil {
		t.Fatal(err)
	}
	if _, there := te.View(old); there {
		t.Error("the old one is still there")
	}
	for name, x := range map[string]struct{ got, want []int64 }{
		"dependent":              {parents(kid), []int64{other, heir}},
		"dependent on both":      {parents(twice), []int64{heir}},
		"the heir depends on it": {parents(under), []int64{}},
		"managed by the file":    {parents(managed), []int64{old}},
		"window":                 {windows()[named], []int64{other, heir}},
		"window with both":       {windows()[repeated], []int64{heir}},
		"window of another one":  {windows()[foreign], []int64{other}},
	} {
		if !slices.Equal(x.got, x.want) {
			t.Errorf("%s: %v, want %v", name, x.got, x.want)
		}
	}
	te.mu.Lock()
	silent := te.inMaintenanceLocked(heir, now)
	te.mu.Unlock()
	if !silent {
		t.Error("the window does not cover the heir until the next start")
	}
}
