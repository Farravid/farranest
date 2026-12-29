package updates

import (
	"context"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/settings"
)

// A date that cannot be true (reproducible builds write 1970 or 1980) or no
// date at all: the minimum age counts from the first time the image was seen.
func TestMinAgeWithoutRealDate(t *testing.T) {
	start := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	for name, created := range map[string]time.Time{
		"1970": time.Unix(0, 0).UTC(), "1980": time.Date(1980, 1, 1, 0, 0, 1, 0, time.UTC),
		"none": {}, "future": start.AddDate(1, 0, 0),
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			tg := gitTarget("1:app", "acme/app:1.2.3")
			tg.Labels["farranest.update.auto"] = "patch"
			w.add(tg)
			w.created["acme/app:1.2.4"] = created
			w.digests["acme/app:1.2.4"] = "sha256:one"
			// A window that never opens here: nothing starts by itself.
			m, _ := setup(t, w, func(s *settings.Updates) {
				s.MinAgeDays = 3
				s.Windows = []settings.UpdateWindow{{From: "03:00", To: "03:01"}}
			})
			now := start
			m.Now = func() time.Time { return now }
			ctx := context.Background()
			check := func(day int, waiting bool) {
				t.Helper()
				now = start.AddDate(0, 0, day)
				m.Check(ctx)
				it, _, _ := m.Item(ctx, "1:app")
				if it.Available == nil || (it.State == StWaitingAge) != waiting {
					t.Fatalf("day %d: %s %+v", day, it.State, it.Available)
				}
				if waiting && it.EligibleAt == nil {
					t.Fatalf("day %d: no date to wait for", day)
				}
			}
			check(0, true)
			check(2, true)
			// A restart of Farranest and a check that fails keep the count.
			m.items = nil
			m.init()
			m.loadItems(ctx)
			tags := w.tags["acme/app"]
			w.tags["acme/app"] = nil
			w.tagsErr = context.DeadlineExceeded
			now = start.AddDate(0, 0, 2)
			m.Check(ctx)
			w.tags["acme/app"], w.tagsErr = tags, nil
			check(3, false)
			// The same tag carries another image: it starts again.
			w.digests["acme/app:1.2.4"] = "sha256:two"
			check(4, true)
			check(7, false)
		})
	}
}
