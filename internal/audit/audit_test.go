package audit

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/store"
)

func newLog(t *testing.T) *Log {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return New(st.DB, events.NewHub())
}

// Two «Undo» at once run the undo once: the entry is claimed before.
func TestUndoRunsOnce(t *testing.T) {
	l := newLog(t)
	ctx := context.Background()
	var runs atomic.Int32
	l.Handle("x", func(context.Context, json.RawMessage) error {
		runs.Add(1)
		time.Sleep(50 * time.Millisecond)
		return nil
	})
	id := l.Record(ctx, "sam", "x.do", "", "algo", NewUndo("x", 1))
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); l.Undo(ctx, id, "sam") }()
	}
	wg.Wait()
	if n := runs.Load(); n != 1 {
		t.Fatalf("undo ran %d times", n)
	}
}

// A failed undo releases the entry so it can be tried again.
func TestFailedUndoCanBeRetried(t *testing.T) {
	l := newLog(t)
	ctx := context.Background()
	fail := true
	l.Handle("x", func(context.Context, json.RawMessage) error {
		if fail {
			return errors.New("no")
		}
		return nil
	})
	id := l.Record(ctx, "sam", "x.do", "", "algo", NewUndo("x", 1))
	if err := l.Undo(ctx, id, "sam"); err == nil {
		t.Fatal("expected the handler error")
	}
	fail = false
	if err := l.Undo(ctx, id, "sam"); err != nil {
		t.Fatalf("retry: %v", err)
	}
}

// A snapshot kind only undoes its newest entry: an older snapshot would also
// throw away the later changes.
func TestSnapshotUndoOnlyNewest(t *testing.T) {
	l := newLog(t)
	ctx := context.Background()
	l.HandleLatest("snap", func(context.Context, json.RawMessage) error { return nil })
	l.Handle("other", func(context.Context, json.RawMessage) error { return nil })
	old := l.Record(ctx, "sam", "settings.weather", "", "tiempo", NewUndo("snap", 1))
	l.Record(ctx, "sam", "monitor.create", "", "another kind", NewUndo("other", 1))
	newer := l.Record(ctx, "sam", "settings.ai", "", "ia", NewUndo("snap", 2))
	if err := l.Undo(ctx, old, "sam"); !errors.Is(err, ErrSuperseded) {
		t.Fatalf("older snapshot: %v", err)
	}
	if err := l.Undo(ctx, newer, "sam"); err != nil {
		t.Fatalf("newest: %v", err)
	}
	if err := l.Undo(ctx, old, "sam"); err != nil {
		t.Fatalf("older once the newer is undone: %v", err)
	}
}

func TestActorKind(t *testing.T) {
	for actor, want := range map[string]string{
		"sistema":        "system",
		"agente:revisor": "system", // the update reviewer must not count as a person
		"key:hermes":     "apikey",
		"sam":            "user",
	} {
		if got := ActorKind(actor); got != want {
			t.Errorf("ActorKind(%q) = %q, want %q", actor, got, want)
		}
	}
}
