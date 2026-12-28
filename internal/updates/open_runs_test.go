package updates

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/store"
)

func itemsManager(t testing.TB, items ...Item) *Manager {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	m := &Manager{DB: st.DB}
	m.init()
	for i := range items {
		m.items[items[i].ContainerID] = &items[i]
	}
	return m
}

func TestItemsShowTheRunOfEachContainer(t *testing.T) {
	ctx := context.Background()
	m := itemsManager(t,
		Item{ContainerID: "1:active", State: StAvailable},
		Item{ContainerID: "1:awaiting", State: StAwaiting},
		Item{ContainerID: "1:done", State: StInProgress},
		Item{ContainerID: "1:none", State: StUpToDate})
	save := func(container, state string) *Run {
		t.Helper()
		r := &Run{ContainerID: container, State: state, StartedAt: time.Now(), To: Version{Tag: "2.0"}}
		if err := m.saveRun(ctx, r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	want := func(when, container, state string, run int64) {
		t.Helper()
		one, _, err := m.Item(ctx, container)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range append(m.Items(ctx, ""), one) {
			if it.ContainerID != container {
				continue
			}
			var id int64
			if it.RunID != nil {
				id = *it.RunID
			}
			if it.State != state || id != run {
				t.Fatalf("%s: %s is %s with run %d, want %s with run %d", when, container, it.State, id, state, run)
			}
		}
	}
	save("1:active", RSucceeded)
	save("1:active", RApplying)
	active := save("1:active", RApplying)
	save("1:awaiting", RAwaiting)
	awaiting := save("1:awaiting", RAwaiting)
	done := save("1:done", RSucceeded)
	want("latest active run", "1:active", StInProgress, active.ID)
	want("latest awaiting run", "1:awaiting", StAwaiting, awaiting.ID)
	want("finished since the check", "1:done", StUpToDate, done.ID)
	want("no run", "1:none", StUpToDate, 0)

	awaiting.State = RApplying
	if err := m.saveRun(ctx, awaiting); err != nil {
		t.Fatal(err)
	}
	want("approved", "1:awaiting", StInProgress, awaiting.ID)
}

func BenchmarkItems(b *testing.B) {
	ctx := context.Background()
	var items []Item
	for i := range 250 {
		items = append(items, Item{ContainerID: fmt.Sprintf("1:app%d", i), Name: fmt.Sprint("app", i), State: StAvailable})
	}
	m := itemsManager(b, items...)
	for i := range 1000 {
		if err := m.saveRun(ctx, &Run{ContainerID: fmt.Sprintf("1:app%d", i%250), State: RSucceeded, StartedAt: time.Now(), Name: strings.Repeat("x", 4000)}); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		m.Items(ctx, "")
	}
}
