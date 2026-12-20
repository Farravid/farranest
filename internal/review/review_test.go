package review_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/store"
)

func newReview(t *testing.T) *review.Store {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return review.New(st.DB, events.NewHub())
}

// S45: a double click, or the web and ntfy at once, must run an approval once.
func TestReviewDecideRunsOnce(t *testing.T) {
	s := newReview(t)
	ctx := context.Background()
	var runs atomic.Int32
	s.HandleApprove("thing.apply", func(context.Context, json.RawMessage) error {
		runs.Add(1)
		time.Sleep(20 * time.Millisecond) // the work the second click overlaps
		return nil
	})
	id := s.NeedsApproval(ctx, "container", "1:app", "Apply", "", review.NewAction("thing.apply", nil))
	var wg sync.WaitGroup
	var ok, decided atomic.Int32
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			switch _, err := s.Decide(ctx, id, "approve", "sam"); {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, review.ErrDecided):
				decided.Add(1)
			default:
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if runs.Load() != 1 || ok.Load() != 1 || decided.Load() != 3 {
		t.Fatalf("ran %d times, %d ok, %d already decided", runs.Load(), ok.Load(), decided.Load())
	}
	if it, _, _ := s.Get(ctx, id); it.State != "approved" || it.DecidedBy != "sam" {
		t.Fatalf("%+v", it)
	}
}

// A handler that fails leaves the item open, to be decided again.
func TestReviewDecideFailureStaysOpen(t *testing.T) {
	s := newReview(t)
	ctx := context.Background()
	fail := true
	s.HandleApprove("thing.apply", func(context.Context, json.RawMessage) error {
		if fail {
			return errors.New("the machine is offline")
		}
		return nil
	})
	id := s.NeedsApproval(ctx, "container", "1:app", "Apply", "", review.NewAction("thing.apply", nil))
	if _, err := s.Decide(ctx, id, "approve", "sam"); err == nil {
		t.Fatal("the handler's error must reach the caller")
	}
	if it, _, _ := s.Get(ctx, id); it.State != "open" || it.DecidedAt != nil {
		t.Fatalf("%+v", it)
	}
	fail = false
	if _, err := s.Decide(ctx, id, "approve", "sam"); err != nil {
		t.Fatal(err)
	}
}

// A hub that stops while a handler runs leaves the item «deciding», not
// approved: at start it is open again, so the approval isn't lost.
func TestReviewDecideInterruptedIsReopened(t *testing.T) {
	s := newReview(t)
	ctx := context.Background()
	var during review.Item
	var id int64
	s.HandleApprove("thing.apply", func(context.Context, json.RawMessage) error {
		during, _, _ = s.Get(ctx, id)
		return nil
	})
	id = s.NeedsApproval(ctx, "container", "1:app", "Apply", "", review.NewAction("thing.apply", nil))
	if _, err := s.Decide(ctx, id, "approve", "sam"); err != nil {
		t.Fatal(err)
	}
	if during.State != "open" || during.DecidedAt == nil {
		t.Fatalf("while the handler runs: %+v", during)
	}
	if it, _, _ := s.Get(ctx, id); it.State != "approved" {
		t.Fatalf("after: %+v", it)
	}
	// The hub died inside the handler of a second item.
	id2 := s.NeedsApproval(ctx, "container", "1:web", "Apply", "", review.NewAction("thing.apply", nil))
	s.DB.Exec(`UPDATE review_items SET decided_at=1, decided_by='sam' WHERE id=?`, id2)
	if _, err := s.Decide(ctx, id2, "approve", "kim"); !errors.Is(err, review.ErrDecided) {
		t.Fatalf("a claimed item decided again: %v", err)
	}
	s.Reopen(ctx)
	if it, _, _ := s.Get(ctx, id2); it.State != "open" || it.DecidedBy != "" || it.DecidedAt != nil {
		t.Fatalf("not reopened: %+v", it)
	}
	if it, _, _ := s.Get(ctx, id); it.State != "approved" {
		t.Fatalf("a finished decision was reopened: %+v", it)
	}
}

// While a handler runs, the item says so (no buttons, not counted), other
// code that closes open items leaves it alone, and if one still closes it,
// the handler's end doesn't overwrite that.
func TestReviewClaimedItemIsLeftAlone(t *testing.T) {
	s := newReview(t)
	ctx := context.Background()
	var id int64
	var during review.Item
	var acked int64
	s.HandleUndo("thing.remove", func(context.Context, json.RawMessage) error {
		during, _, _ = s.Get(ctx, id)
		acked = s.AckAll(ctx, "kim")
		return nil
	})
	id = s.Added(ctx, "service", 7, "Added", "", review.NewAction("thing.remove", nil))
	if _, err := s.Decide(ctx, id, "undo", "sam"); err != nil {
		t.Fatal(err)
	}
	if !during.Deciding || during.Undoable || acked != 0 {
		t.Fatalf("during: %+v, acked %d", during, acked)
	}
	if it, _, _ := s.Get(ctx, id); it.State != "undone" || it.Deciding {
		t.Fatalf("after: %+v", it)
	}

	// Someone closes it anyway (code without the guard): theirs stays.
	s.HandleApprove("thing.apply", func(context.Context, json.RawMessage) error {
		s.DB.Exec(`UPDATE review_items SET state='rejected', decided_by='web' WHERE id=?`, id)
		return nil
	})
	id = s.NeedsApproval(ctx, "container", "1:app", "Apply", "", review.NewAction("thing.apply", nil))
	it, err := s.Decide(ctx, id, "approve", "ntfy")
	if err != nil || it.State != "rejected" {
		t.Fatalf("%+v %v", it, err)
	}
	if it, _, _ := s.Get(ctx, id); it.State != "rejected" || it.DecidedBy != "web" {
		t.Fatalf("the handler's end overwrote it: %+v", it)
	}
}

// A new approval for a resource whose item is being decided is a new item: the
// one in progress is about what was decided, not the new thing.
func TestNeedsApprovalDoesNotReuseAClaimedItem(t *testing.T) {
	s := newReview(t)
	ctx := context.Background()
	id := s.NeedsApproval(ctx, "update", "1:app", "Update app?", "1.2.3", review.NewAction("update", nil))
	if again := s.NeedsApproval(ctx, "update", "1:app", "Update app?", "1.2.3", review.NewAction("update", nil)); again != id {
		t.Fatalf("an open item is reused: %d %d", id, again)
	}
	s.DB.Exec(`UPDATE review_items SET decided_at=1, decided_by='sam' WHERE id=?`, id)
	if again := s.NeedsApproval(ctx, "update", "1:app", "Update app?", "1.2.4", review.NewAction("update", nil)); again == id || again == 0 {
		t.Fatalf("the new version stuck to the approval in progress: %d", again)
	}
}
