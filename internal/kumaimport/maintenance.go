package kumaimport

import (
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/uptime"
)

// Maintenance is a row of Kuma's maintenance table. Dates are wall-clock
// times in Timezone ("SAME_AS_SERVER", "UTC" or an IANA name).
type Maintenance struct {
	ID                 int64
	Title, Strategy    string
	Active             bool
	StartDate, EndDate string // "2006-01-02 15:04:05"
	StartTime, EndTime string // "15:04"
	Weekdays           []int  // 0 = Sunday, as in cron
	IntervalDay        int
	Timezone           string
	MonitorIDs         []int64
}

func parseDate(s string, loc *time.Location) (time.Time, bool) {
	for _, l := range []string{"2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(l, strings.TrimSpace(s), loc); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func parseClock(s string) (time.Duration, bool) {
	for _, l := range []string{"15:04", "15:04:05"} {
		if t, err := time.Parse(l, strings.TrimSpace(s)); err == nil {
			return time.Duration(t.Hour())*time.Hour + time.Duration(t.Minute())*time.Minute + time.Duration(t.Second())*time.Second, true
		}
	}
	return 0, false
}

// planMaintenance returns one item per window: a Kuma maintenance on several
// weekdays becomes one weekly window per day.
func planMaintenance(mt Maintenance, created map[int64]bool, server *time.Location, now time.Time) ([]Item, []PlannedWindow) {
	it := Item{KumaID: mt.ID, Name: mt.Title, Kind: mt.Strategy, Notes: []Note{}}
	one := func(it Item) ([]Item, []PlannedWindow) { return []Item{it}, []PlannedWindow{{}} }
	if !mt.Active {
		return one(skip(it, "maintenance_inactive"))
	}
	if mt.Strategy != "single" && mt.Strategy != "recurring-interval" && mt.Strategy != "recurring-weekday" {
		return one(skip(it, "strategy_unsupported"))
	}
	var ids []int64
	for _, id := range mt.MonitorIDs {
		if created[id] {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return one(skip(it, "maintenance_no_monitors"))
	}
	loc := server
	switch tz := strings.TrimSpace(mt.Timezone); tz {
	case "", "SAME_AS_SERVER":
		it.Notes = append(it.Notes, Note{"timezone_server", ""})
	default:
		l, err := time.LoadLocation(tz)
		if err != nil {
			it.Notes = append(it.Notes, Note{"timezone_server", ""})
		} else {
			loc = l
		}
	}
	window := func(start, end time.Time, rec string) PlannedWindow {
		return PlannedWindow{KumaMonitors: ids, Window: uptime.Window{Name: mt.Title, StartsAt: start, EndsAt: end, Recurrence: rec, Reason: "Imported from Uptime Kuma", CreatedBy: "import"}}
	}

	if mt.Strategy == "single" {
		start, ok1 := parseDate(mt.StartDate, loc)
		end, ok2 := parseDate(mt.EndDate, loc)
		if !ok1 || !ok2 || !end.After(start) {
			return one(skip(it, "strategy_unsupported"))
		}
		if !end.After(now) {
			return one(skip(it, "maintenance_past"))
		}
		it.Action, it.As = "create", "none"
		return []Item{it}, []PlannedWindow{window(start, end, "none")}
	}

	day, ok1 := parseDate(mt.StartDate, loc)
	from, ok2 := parseClock(mt.StartTime)
	to, ok3 := parseClock(mt.EndTime)
	if !ok1 || !ok2 || !ok3 {
		return one(skip(it, "strategy_unsupported"))
	}
	if until, ok := parseDate(mt.EndDate, loc); ok {
		if !until.After(now) {
			return one(skip(it, "maintenance_past"))
		}
		it.Notes = append(it.Notes, Note{"until_ignored", until.Format("2006-01-02")})
	}
	length := to - from
	if length <= 0 {
		length += 24 * time.Hour // crosses midnight
	}
	day = time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, loc)
	at := func(d time.Time) time.Time {
		return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, loc).Add(from)
	}

	if mt.Strategy == "recurring-interval" {
		rec := map[int]string{1: "daily", 7: "weekly"}[mt.IntervalDay]
		if rec == "" {
			return one(skip(it, "strategy_unsupported", Note{"every_days", strconv.Itoa(mt.IntervalDay)}))
		}
		it.Action, it.As = "create", rec
		s := at(day)
		return []Item{it}, []PlannedWindow{window(s, s.Add(length), rec)}
	}

	if len(mt.Weekdays) == 0 {
		return one(skip(it, "strategy_unsupported"))
	}
	if len(mt.Weekdays) == 7 {
		it.Action, it.As = "create", "daily"
		s := at(day)
		return []Item{it}, []PlannedWindow{window(s, s.Add(length), "daily")}
	}
	if len(mt.Weekdays) > 1 {
		it.Notes = append(it.Notes, Note{"weekday_split", strconv.Itoa(len(mt.Weekdays))})
	}
	var items []Item
	var ws []PlannedWindow
	for _, wd := range mt.Weekdays {
		d := day
		for int(d.Weekday()) != wd%7 {
			d = d.AddDate(0, 0, 1)
		}
		w := it
		w.Notes = append([]Note{}, it.Notes...)
		w.Action, w.As = "create", "weekly"
		s := at(d)
		items = append(items, w)
		ws = append(ws, window(s, s.Add(length), "weekly"))
	}
	return items, ws
}
