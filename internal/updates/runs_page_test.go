package updates

import (
	"context"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/store"
)

// Runs are paged by a cursor (the id of the last run seen), so a page does
// not move when newer runs arrive in between.
func TestRunsBeforeContinuesAfterTheCursor(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Unix(1_700_000_000, 0)
	m := &Manager{DB: st.DB, Now: func() time.Time { return now }}
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if err := m.saveRun(ctx, &Run{ContainerID: "1:app", State: "succeeded", StartedAt: now.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	first, _ := m.RunsBefore(ctx, "", 2, 0)
	// A newer run arrives between the two requests.
	if err := m.saveRun(ctx, &Run{ContainerID: "1:app", State: "succeeded", StartedAt: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	next, _ := m.RunsBefore(ctx, "", 2, first[1].ID)
	last, _ := m.RunsBefore(ctx, "", 2, next[1].ID)
	var ids []int64
	for _, r := range append(append(first, next...), last...) {
		ids = append(ids, r.ID)
	}
	if len(ids) != 5 || ids[0] != 5 || ids[4] != 1 {
		t.Fatalf("pages gave ids %v, want 5 4 3 2 1 with no repeat of the new run 6", ids)
	}
}
