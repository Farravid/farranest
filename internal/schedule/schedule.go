// Package schedule says when work that goes out once a day is due. It is pure:
// the caller keeps when the last pass was and how it went.
package schedule

import (
	"regexp"
	"strconv"
	"time"
)

var hhmm = regexp.MustCompile(`^([01]\d|2[0-3]):([0-5]\d)$`)

// Valid says whether at is a time of day ("06:00").
func Valid(at string) bool { return hhmm.MatchString(at) }

// Daily is work that goes out once a day at At, in Loc. The zero value is not
// daily.
type Daily struct {
	At  string // "HH:MM"; "": not daily
	Loc *time.Location
	// Since is when a person chose At: a time of day already past by then does
	// not count as missed.
	Since time.Time
}

// On: the work waits for its time of day.
func (d Daily) On() bool { return Valid(d.At) }

// slot is the day's moment for the work: At on the clock of day's date. When
// the clocks go forward over At, the moment they do; when they go back over it,
// the first of the two.
func (d Daily) slot(day time.Time) time.Time {
	loc := d.Loc
	if loc == nil {
		loc = time.Local
	}
	m := hhmm.FindStringSubmatch(d.At)
	h, _ := strconv.Atoi(m[1])
	min, _ := strconv.Atoi(m[2])
	y, mo, dd := day.In(loc).Date()
	t := time.Date(y, mo, dd, h, min, 0, 0, loc)
	start, end := t.ZoneBounds()
	if want := h*60 + min; t.Hour()*60+t.Minute() != want || t.Day() != dd {
		// time.Date lands on either side of the gap.
		if t.Day() < dd || t.Day() == dd && t.Hour()*60+t.Minute() < want {
			return end
		}
		return start
	}
	if !start.IsZero() {
		_, off := t.Zone()
		_, before := start.Add(-time.Second).Zone()
		if first := t.Add(time.Duration(off-before) * time.Second); first.Before(start) && first.Hour() == h && first.Minute() == min {
			return first
		}
	}
	return t
}

// Due says whether today's pass is still owed at now: its time has come and the
// last one (zero: none) was before it. A pass missed on another day is not owed:
// its changes go out with today's.
func (d Daily) Due(now, last time.Time) bool {
	if last.Before(d.Since) {
		last = d.Since
	}
	s := d.slot(now)
	return !now.Before(s) && last.Before(s)
}

// Next is when the next pass goes out: now if today's is owed, but not before
// notBefore (the wait after a failure), which may leave it for another day.
func (d Daily) Next(now, last, notBefore time.Time) time.Time {
	if notBefore.After(now) {
		now = notBefore
	}
	s := d.slot(now)
	if now.Before(s) {
		return s
	}
	if d.Due(now, last) {
		return now
	}
	y, m, day := s.Date()
	return d.slot(time.Date(y, m, day+1, 12, 0, 0, 0, s.Location()))
}

// Retry is how long to wait after a pass that took took and got no answer from
// the model, at most most. It grows with the time spent: a model that is off is
// tried again soon, and one that fails after minutes of work keeps nothing busy
// more than 5% of the time.
func Retry(took, most time.Duration) time.Duration { return min(most, 20*took) }

// Location is the time zone of Settings › General. "Etc/UTC" is also the
// setting's default, so then the server's own zone (TZ) counts: the hub's
// maintenance windows and tasks run on it.
func Location(name string) *time.Location {
	if loc, err := time.LoadLocation(name); err == nil && name != "" && name != "Etc/UTC" {
		return loc
	}
	return time.Local
}
