package schedule

import (
	"testing"
	"time"
	_ "time/tzdata"
)

func madrid(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func at(t *testing.T, s string) time.Time {
	t.Helper()
	if s == "" {
		return time.Time{}
	}
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestDueAndNext(t *testing.T) {
	for _, c := range []struct {
		name, at, now, last, since, notBefore string
		due                                   bool
		next                                  string
	}{
		{name: "before its time", at: "06:00", now: "2026-12-10T05:59:00+01:00", last: "2026-12-09T06:00:00+01:00", next: "2026-12-10T06:00:00+01:00"},
		{name: "at its time", at: "06:00", now: "2026-12-10T06:00:00+01:00", last: "2026-12-09T06:03:00+01:00", due: true, next: "2026-12-10T06:00:00+01:00"},
		{name: "done today", at: "06:00", now: "2026-12-10T06:30:00+01:00", last: "2026-12-10T06:03:00+01:00", next: "2026-12-11T06:00:00+01:00"},
		{name: "the hub was off", at: "06:00", now: "2026-12-10T17:20:00+01:00", last: "2026-12-07T06:03:00+01:00", due: true, next: "2026-12-10T17:20:00+01:00"},
		{name: "never done", at: "06:00", now: "2026-12-10T17:20:00+01:00", due: true, next: "2026-12-10T17:20:00+01:00"},
		{name: "chosen after its time", at: "06:00", now: "2026-12-10T17:20:00+01:00", last: "2026-12-07T06:03:00+01:00", since: "2026-12-10T17:00:00+01:00", next: "2026-12-11T06:00:00+01:00"},
		{name: "waits to retry", at: "06:00", now: "2026-12-10T06:10:00+01:00", last: "2026-12-09T06:03:00+01:00", notBefore: "2026-12-10T09:00:00+01:00", due: true, next: "2026-12-10T09:00:00+01:00"},
		{name: "the retry falls on another day", at: "06:00", now: "2026-12-10T21:00:00+01:00", last: "2026-12-09T06:03:00+01:00", notBefore: "2026-12-11T01:00:00+01:00", due: true, next: "2026-12-11T06:00:00+01:00"},
		// 29 March 2026: 02:00 becomes 03:00.
		{name: "March, inside the gap: before", at: "02:30", now: "2026-03-29T01:59:00+01:00", last: "2026-03-28T02:31:00+01:00", next: "2026-03-29T03:00:00+02:00"},
		{name: "March, inside the gap: after", at: "02:30", now: "2026-03-29T03:00:00+02:00", last: "2026-03-28T02:31:00+01:00", due: true, next: "2026-03-29T03:00:00+02:00"},
		{name: "March, the eve", at: "06:00", now: "2026-03-28T07:00:00+01:00", last: "2026-03-28T06:01:00+01:00", next: "2026-03-29T06:00:00+02:00"},
		// 25 October 2026: 03:00 becomes 02:00, so 02:30 comes twice.
		{name: "October, the first 02:30", at: "02:30", now: "2026-10-25T02:30:00+02:00", last: "2026-10-24T02:31:00+02:00", due: true, next: "2026-10-25T02:30:00+02:00"},
		{name: "October, the second 02:30", at: "02:30", now: "2026-10-25T02:30:00+01:00", last: "2026-10-25T02:31:00+02:00", next: "2026-10-26T02:30:00+01:00"},
		{name: "October, the eve", at: "06:00", now: "2026-10-24T07:00:00+02:00", last: "2026-10-24T06:01:00+02:00", next: "2026-10-25T06:00:00+01:00"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := Daily{At: c.at, Loc: madrid(t), Since: at(t, c.since)}
			if got := d.Due(at(t, c.now), at(t, c.last)); got != c.due {
				t.Errorf("due: %v", got)
			}
			if got := d.Next(at(t, c.now), at(t, c.last), at(t, c.notBefore)); !got.Equal(at(t, c.next)) {
				t.Errorf("next: %v, expected %s", got, c.next)
			}
		})
	}
}

// Whatever the clocks do, a year has one pass a day.
func TestOncePerDayAllYear(t *testing.T) {
	loc := madrid(t)
	for _, tod := range []string{"00:00", "01:59", "02:00", "02:30", "03:00", "06:00", "23:59"} {
		d := Daily{At: tod, Loc: loc}
		last := time.Date(2025, 12, 31, 23, 59, 30, 0, loc)
		days := map[string]int{}
		for now := last; now.Year() < 2027; now = now.Add(10 * time.Minute) {
			if d.Due(now, last) {
				days[now.Format(time.DateOnly)]++
				last = now
			}
		}
		if len(days) != 365 {
			t.Errorf("%s: %d days", tod, len(days))
		}
		for day, n := range days {
			if n != 1 {
				t.Errorf("%s: %d passes on %s", tod, n, day)
			}
		}
	}
}

func TestValidRetryLocation(t *testing.T) {
	for s, want := range map[string]bool{"06:00": true, "23:59": true, "6:00": false, "24:00": false, "06:60": false, "": false, "06:00:00": false} {
		if Valid(s) != want || (Daily{At: s}).On() != want {
			t.Errorf("%q: %v", s, !want)
		}
	}
	if got := Retry(time.Minute, 6*time.Hour); got != 20*time.Minute {
		t.Error(got)
	}
	if got := Retry(time.Hour, 6*time.Hour); got != 6*time.Hour {
		t.Error(got)
	}
	if Location("Etc/UTC") != time.Local || Location("") != time.Local || Location("Mars/Base") != time.Local || Location("Europe/Berlin").String() != "Europe/Berlin" {
		t.Error("location")
	}
}
