package statuspage

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/uptime"
)

const (
	days = 30
	// maintAhead is how far ahead a planned maintenance is announced.
	maintAhead   = 14 * 24 * time.Hour
	maxMaint     = 10
	maxIncidents = 20
	// staleSlack is what a check may be late beyond two of its intervals.
	staleSlack = 10 * time.Minute
)

// page is everything the template may print. It holds finished text only, so
// a monitor's configuration, ids and messages cannot reach the template.
type page struct {
	Lang, OtherLang, OtherName string
	CSS                        string
	Title, Overall, Detail     string
	State                      uptime.Status
	Updated                    string
	Open, Recent               []incident
	Maintenance                []maintenance
	Groups                     []group
}

type group struct {
	Name  string
	Items []item
}

type item struct {
	Name, Word, Uptime, Summary string
	State                       uptime.Status
	Days                        []day
}

// day is one cell of the bar: State is "up", "degraded", "down" or "none".
type day struct{ State, Label string }

type incident struct {
	Name, Word, When string
	State            uptime.Status
}

type maintenance struct {
	Names, When string
	Active      bool
}

// T is a text of the page in its language; the English text is the key.
func (p page) T(en string, args ...any) string { return text(p.Lang, en, args...) }

func text(lang, en string, args ...any) string {
	if lang == l10n.ES {
		if es, ok := l10n.StatusPage[en]; ok {
			en = es
		}
	}
	if len(args) == 0 {
		return en
	}
	return fmt.Sprintf(en, args...)
}

// words are the states as a visitor reads them.
var words = map[uptime.Status]string{
	uptime.StatusUp:          "Working",
	uptime.StatusDegraded:    "With problems",
	uptime.StatusDown:        "Down",
	uptime.StatusMaintenance: "Under maintenance",
	uptime.StatusPaused:      "Not being checked",
	uptime.StatusRetired:     "Stopped",
	uptime.StatusOff:         "Switched off",
	uptime.StatusUnknown:     "No data",
}

// chosen is a monitor on the page with the data the page is computed from.
type chosen struct {
	settings.StatusItem
	view  uptime.View // Status is "unknown" when stale
	stale bool        // its last conclusive check is too old to say how it is now
}

// location is the time zone the page is read in. "Etc/UTC" is also the
// setting's default, so then the server's own zone (TZ) counts: the hub's
// maintenance windows and tasks run on it.
func location(name string) *time.Location {
	if loc, err := time.LoadLocation(name); err == nil && name != "" && name != "Etc/UTC" {
		return loc
	}
	return time.Local
}

func (s *Server) build(ctx context.Context, conf settings.All, lang string, now time.Time) (page, error) {
	loc := location(conf.General.Timezone)
	local := now.In(loc)
	p := page{Lang: lang, OtherLang: l10n.ES, OtherName: "Español", CSS: s.cssVersion, Title: conf.StatusPage.Title} // spanish:ok
	if lang == l10n.ES {
		p.OtherLang, p.OtherName = l10n.EN, "English"
	}
	if p.Title == "" {
		p.Title = p.T("Service status")
	}
	p.Updated = p.T("Updated %s", when(lang, local)+" "+local.Format("MST"))

	list, err := s.chosen(ctx, conf.StatusPage, now)
	if err != nil {
		return p, err
	}
	incs, err := s.incidents(ctx, list, local.AddDate(0, 0, -days))
	if err != nil {
		return p, err
	}
	starts := make([]time.Time, days+1) // local midnights; the last one ends today
	for i := range starts {
		starts[i] = time.Date(local.Year(), local.Month(), local.Day()-days+1+i, 0, 0, 0, 0, loc)
	}
	seenDays, err := s.checkedDays(ctx, list, starts)
	if err != nil {
		return p, err
	}

	byID := map[int64]chosen{}
	for _, c := range list {
		byID[c.MonitorID] = c
		i := slices.IndexFunc(p.Groups, func(g group) bool { return g.Name == c.Group })
		if i < 0 {
			i = len(p.Groups)
			p.Groups = append(p.Groups, group{Name: c.Group})
		}
		p.Groups[i].Items = append(p.Groups[i].Items, p.item(c, incs, starts, seenDays, now))
	}
	if len(p.Groups) > 1 {
		for i := range p.Groups {
			if p.Groups[i].Name == "" {
				p.Groups[i].Name = p.T("Other services")
			}
		}
	}
	for _, in := range incs {
		c := byID[in.monitor]
		out := incident{Name: c.Name, State: in.status, Word: p.T(words[in.status])}
		start := when(lang, in.start.In(loc))
		if in.end.IsZero() {
			out.When = p.T("Since %s (%s)", start, span(now.Sub(in.start)))
			if c.stale {
				out.When = p.T("Last known state: %s, since %s", strings.ToLower(out.Word), start)
				out.State, out.Word = uptime.StatusUnknown, p.T("No data")
			}
			p.Open = append(p.Open, out)
		} else if len(p.Recent) < maxIncidents {
			out.When = p.T("%s, lasted %s", start, span(in.end.Sub(in.start)))
			p.Recent = append(p.Recent, out)
		}
	}
	if p.Maintenance, err = s.maintenance(ctx, p, list, now, loc); err != nil {
		return p, err
	}
	p.overall(list)
	return p, nil
}

// chosen joins the configured items with their monitors. An item whose
// monitor is gone or archived is left out, and so is one whose monitor was
// created after a person chose it: SQLite reuses ids, so that is another
// monitor nobody published.
func (s *Server) chosen(ctx context.Context, conf settings.StatusPage, now time.Time) ([]chosen, error) {
	created, err := CreatedAt(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	views := map[int64]uptime.View{}
	for _, v := range s.Views() {
		views[v.ID] = v
	}
	var out []chosen
	for _, it := range conf.Items {
		v, ok := views[it.MonitorID]
		if ok && v.ArchivedAt == nil && Current(it, created) {
			out = append(out, chosen{StatusItem: it, view: v})
		}
	}
	return out, s.markStale(ctx, out, now)
}

// markStale turns up, degraded and down into "unknown" where the last check
// that told anything is too old: a monitor keeps its last state through
// inconclusive checks and while Farranest is off.
func (s *Server) markStale(ctx context.Context, list []chosen, now time.Time) error {
	rows, err := s.DB.QueryContext(ctx, `SELECT m.value, coalesce((SELECT h.t FROM heartbeats h
		WHERE h.monitor_id=m.value AND h.status IN ('up','degraded','down') ORDER BY h.t DESC LIMIT 1),0) FROM json_each(?) m`, idsJSON(list))
	if err != nil {
		return err
	}
	defer rows.Close()
	last := map[int64]time.Time{}
	for rows.Next() {
		var id, t int64
		if err := rows.Scan(&id, &t); err != nil {
			return err
		}
		last[id] = time.UnixMilli(t)
	}
	for i := range list {
		c := &list[i]
		wait := time.Duration(2*c.view.Interval+c.view.Grace)*time.Second + staleSlack
		if checked(c.view.Status) && now.Sub(last[c.MonitorID]) > wait {
			c.view.Status, c.stale = uptime.StatusUnknown, true
		}
	}
	return rows.Err()
}

// checked: the states that come from a check of the service itself.
func checked(st uptime.Status) bool {
	return st == uptime.StatusUp || st == uptime.StatusDegraded || st == uptime.StatusDown
}

func (p page) item(c chosen, incs []incidentRow, starts []time.Time, seenDays map[[2]int64]bool, now time.Time) item {
	st := c.view.Status
	it := item{Name: c.Name, State: st, Word: p.T(words[st])}
	var down, degraded int
	var downFor time.Duration
	for i := range days {
		from, to := starts[i], starts[i+1]
		var bad, worse time.Duration
		for _, in := range incs {
			if in.monitor != c.MonitorID {
				continue
			}
			end := in.end
			if end.IsZero() {
				end = now
			}
			d := earlier(end, to).Sub(later(in.start, from))
			if d <= 0 {
				continue
			}
			if in.status == uptime.StatusDown {
				worse += d
			} else {
				bad += d
			}
		}
		// Today counts from the first check, before the hour is summed up.
		seen := seenDays[[2]int64{c.MonitorID, int64(i)}] || i == days-1 && checked(st)
		date := shortDate(p.Lang, from)
		switch {
		case worse > 0:
			down++
			downFor += worse
			it.Days = append(it.Days, day{"down", p.T("%s: down for %s", date, span(worse))})
		case bad > 0:
			degraded++
			it.Days = append(it.Days, day{"degraded", p.T("%s: with problems for %s", date, span(bad))})
		case seen:
			it.Days = append(it.Days, day{"up", ""})
		default:
			it.Days = append(it.Days, day{"none", ""})
		}
	}
	if u := c.view.Uptime30d; u != nil {
		// The checks are summed up every few minutes, and inconclusive ones not
		// at all: an outage shown here has to show in the figure too.
		v := *u
		if down > 0 || st == uptime.StatusDown {
			v = min(v, 100*(1-downFor.Hours()/(days*24)), 99.99)
		}
		it.Uptime = percent(p.Lang, max(v, 0))
	}
	var parts []string
	if down > 0 {
		parts = append(parts, plural(p, down, "Some downtime on 1 day", "Some downtime on %d days"))
	}
	if degraded > 0 {
		parts = append(parts, plural(p, degraded, "Some problems on 1 day", "Some problems on %d days"))
	}
	switch {
	case len(parts) > 0:
	case slices.ContainsFunc(it.Days, func(d day) bool { return d.State == "up" }):
		parts = []string{p.T("No outages")}
	default:
		parts = []string{p.T("No data")}
	}
	it.Summary = strings.Join(parts, " · ")
	return it
}

// overall sums up the chosen monitors only: a hidden one never shows.
func (p *page) overall(list []chosen) {
	n := map[uptime.Status]int{}
	for _, c := range list {
		n[c.view.Status]++
	}
	up := n[uptime.StatusUp]
	stopped, noData := n[uptime.StatusRetired]+n[uptime.StatusOff], n[uptime.StatusPaused]+n[uptime.StatusUnknown]
	switch {
	case len(list) == 0:
		p.State, p.Overall = uptime.StatusUnknown, p.T("There is nothing to show yet")
		return
	case n[uptime.StatusDown] > 0:
		p.State, p.Overall = uptime.StatusDown, plural(*p, n[uptime.StatusDown], "1 service is down", "%d services are down")
	case n[uptime.StatusDegraded] > 0:
		p.State, p.Overall = uptime.StatusDegraded, plural(*p, n[uptime.StatusDegraded], "1 service has problems", "%d services have problems")
	case n[uptime.StatusMaintenance] > 0:
		p.State, p.Overall = uptime.StatusMaintenance, p.T("Maintenance in progress")
	case up == len(list):
		p.State, p.Overall = uptime.StatusUp, p.T("Everything is working")
		return
	case stopped > 0:
		p.State, p.Overall = uptime.StatusUnknown, plural(*p, stopped, "1 service is not running", "%d services are not running")
	case up > 0:
		p.State, p.Overall = uptime.StatusUnknown, plural(*p, noData, "No data for 1 service", "No data for %d services")
	default:
		p.State, p.Overall = uptime.StatusUnknown, p.T("There is no data right now")
		return
	}
	p.Detail = p.T("%d of %d services are working normally", up, len(list))
}

// maintenance lists the runs in progress or soon that cover a chosen monitor.
// The window's own name and reason are the administrator's notes: never shown.
func (s *Server) maintenance(ctx context.Context, p page, list []chosen, now time.Time, loc *time.Location) ([]maintenance, error) {
	ws, err := uptime.ListWindows(ctx, s.DB, now)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(ws, func(a, b uptime.Window) int { return a.NextStartsAt.Compare(b.NextStartsAt) })
	var out []maintenance
	for _, w := range ws {
		if !w.NextEndsAt.After(now) || w.NextStartsAt.After(now.Add(maintAhead)) {
			continue
		}
		var names []string
		for _, c := range list {
			if w.Covers(c.MonitorID) {
				names = append(names, c.Name)
			}
		}
		if len(names) == 0 {
			continue
		}
		m := maintenance{Names: strings.Join(names, ", "), Active: w.Active}
		if len(names) == len(list) && len(list) > 1 {
			m.Names = p.T("All services")
		}
		start, end := w.NextStartsAt.In(loc), w.NextEndsAt.In(loc)
		if start.Format(time.DateOnly) == end.Format(time.DateOnly) {
			m.When = p.T("%s until %s", when(p.Lang, start), end.Format("15:04"))
		} else {
			m.When = p.T("%s to %s", when(p.Lang, start), when(p.Lang, end))
		}
		// Two windows that read the same would tell there is something else in one of them.
		if !slices.Contains(out, m) && len(out) < maxMaint {
			out = append(out, m)
		}
	}
	return out, nil
}

type incidentRow struct {
	monitor    int64
	status     uptime.Status
	start, end time.Time // zero end: open
}

// incidents of the chosen monitors that were open at some point since from, newest first.
func (s *Server) incidents(ctx context.Context, list []chosen, from time.Time) ([]incidentRow, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT monitor_id,status,started_at,coalesce(ended_at,0) FROM incidents
		WHERE monitor_id IN (SELECT value FROM json_each(?)) AND (ended_at IS NULL OR ended_at>?)
		ORDER BY started_at DESC`, idsJSON(list), from.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []incidentRow
	for rows.Next() {
		var r incidentRow
		var a, b int64
		if err := rows.Scan(&r.monitor, &r.status, &a, &b); err != nil {
			return nil, err
		}
		r.start = time.UnixMilli(a)
		if b > 0 {
			r.end = time.UnixMilli(b)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// checkedDays tells on which of the days between starts each monitor was
// checked. Days are colored by confirmed incidents, not by failed checks: one
// lost check is not an outage and never alerted anybody.
func (s *Server) checkedDays(ctx context.Context, list []chosen, starts []time.Time) (map[[2]int64]bool, error) {
	type span struct {
		D int   `json:"d"`
		A int64 `json:"a"`
		B int64 `json:"b"`
	}
	var ds []span
	for i := range days {
		ds = append(ds, span{i, starts[i].UnixMilli(), starts[i+1].UnixMilli()})
	}
	dj, _ := json.Marshal(ds)
	rows, err := s.DB.QueryContext(ctx, `SELECT m.value, d.value->>'d' FROM json_each(?) m, json_each(?) d
		WHERE EXISTS (SELECT 1 FROM rollups r WHERE r.monitor_id=m.value AND r.res=3600
			AND r.t>=d.value->>'a' AND r.t<d.value->>'b' AND r.up_n+r.degraded_n+r.down_n>0)`, idsJSON(list), string(dj))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[[2]int64]bool{}
	for rows.Next() {
		var k [2]int64
		if err := rows.Scan(&k[0], &k[1]); err != nil {
			return nil, err
		}
		out[k] = true
	}
	return out, rows.Err()
}

func idsJSON(list []chosen) string {
	ids := []int64{}
	for _, c := range list {
		ids = append(ids, c.MonitorID)
	}
	b, _ := json.Marshal(ids)
	return string(b)
}

func plural(p page, n int, one, many string) string {
	if n == 1 {
		return p.T(one)
	}
	return p.T(many, n)
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// percent cuts instead of rounding: 99.996 % next to an outage must not read 100 %.
func percent(lang string, v float64) string {
	s := strconv.FormatFloat(math.Floor(v*100)/100, 'f', -1, 64)
	if lang == l10n.ES {
		s = strings.Replace(s, ".", ",", 1)
	}
	return s + "\u00a0%"
}

func shortDate(lang string, t time.Time) string {
	return strconv.Itoa(t.Day()) + " " + text(lang, t.Format("Jan"))
}

func when(lang string, t time.Time) string { return shortDate(lang, t) + ", " + t.Format("15:04") }

// span reads the same in both languages: 45 min, 3 h 5 min, 2 d 4 h.
func span(d time.Duration) string {
	m := max(int(d.Round(time.Minute).Minutes()), 1)
	two := func(a int, ua string, b int, ub string) string {
		if b == 0 {
			return fmt.Sprintf("%d %s", a, ua)
		}
		return fmt.Sprintf("%d %s %d %s", a, ua, b, ub)
	}
	switch {
	case m < 60:
		return fmt.Sprintf("%d min", m)
	case m < 24*60:
		return two(m/60, "h", m%60, "min")
	}
	return two(m/(24*60), "d", m/60%24, "h")
}
