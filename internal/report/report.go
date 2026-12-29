// Package report writes the monthly report: last month's availability and
// outages, and the state of the backups, sent once through the notification
// channels (docs/architecture/notifications.md).
package report

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/uptime"
)

// shown is how many monitors, outages or backups each part names, so that
// the report fits a phone.
const shown = 5

// sendHour is when the report goes out on the 1st, in the general time zone.
const sendHour = 9

// grace is how long after its parent a monitor may take to be seen back up
// without counting as an outage of its own: each is checked at its own time.
const grace = 5 * time.Minute

// Monthly builds the report and sends it once a month.
type Monthly struct {
	Store    *store.Store
	Engine   *uptime.Engine
	Backups  func() []fleet.JobView
	Settings *settings.Service
	Notify   *notify.Dispatcher
	Log      *slog.Logger
	now      func() time.Time
}

// stateName is the kv row with the last month that needs no report.
const stateName = "report.monthly"

type state struct {
	Month string `json:"month"` // "2026-11"
	// The last month reported. Month alone would send it again after a while
	// with the clock behind.
	Sent string `json:"sent,omitempty"`
}

func (m *Monthly) clock() time.Time {
	now := time.Now
	if m.now != nil {
		now = m.now
	}
	loc, err := time.LoadLocation(m.Settings.Get().General.Timezone)
	if err != nil {
		loc = time.UTC
	}
	return now().In(loc)
}

func monthStart(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, t.Location())
}

// Run looks every ten minutes for a month that ended and was not reported.
// The first look waits too: right after a start no agent has reported yet,
// and a late report would say that every backup is in an unknown state.
func (m *Monthly) Run(ctx context.Context) {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := m.Tick(ctx); err != nil && ctx.Err() == nil {
			m.Log.Warn("monthly report", "err", err)
		}
	}
}

// Tick sends last month's report when it is due.
func (m *Monthly) Tick(ctx context.Context) error {
	now := m.clock()
	last := monthStart(now).AddDate(0, -1, 0)
	month := last.Format("2006-01")
	var st state
	known, err := m.Store.GetJSON(ctx, stateName, &st)
	if err != nil {
		return err
	}
	// Settled in a future month: the clock was ahead for a while. Without this
	// there would be no report until that month. One month ahead is left alone,
	// since a change of time zone on the 1st is enough for it.
	if st.Month > last.AddDate(0, 1, 0).Format("2006-01") {
		return m.Store.PutJSON(ctx, stateName, state{month, st.Sent})
	}
	conf := m.Settings.Get()
	if !conf.Notifications.MonthlyReport || !known {
		// Months that end while the report is off are not owed: turning it on
		// starts with the month in course.
		if st.Month >= month {
			return nil
		}
		return m.Store.PutJSON(ctx, stateName, state{month, st.Sent})
	}
	if st.Month >= month || st.Sent == month || now.Before(time.Date(now.Year(), now.Month(), 1, sendHour, 0, 0, 0, now.Location())) {
		return nil
	}
	// Held by quiet hours, the report would arrive as its title alone.
	if conf.Notifications.Quiet.Active(now, conf.General.Timezone) {
		return nil
	}
	if !m.Notify.Reaches(notify.Notification{Severity: notify.SeverityInfo}) {
		return nil
	}
	n, _, err := m.build(ctx, last, now)
	if err != nil {
		return err
	}
	// Recorded before it is queued: a crash in between loses a report that the
	// web still shows, where the other order would send it twice.
	if err := m.Store.PutJSON(ctx, stateName, state{month, month}); err != nil {
		return err
	}
	m.Notify.Send(n)
	return nil
}

// Preview is last month's report or, when nothing was checked that month
// (Farranest is new), the one of the month in course.
func (m *Monthly) Preview(ctx context.Context) (notify.Notification, error) {
	now := m.clock()
	n, data, err := m.build(ctx, monthStart(now).AddDate(0, -1, 0), now)
	if err != nil || data {
		return n, err
	}
	n, _, err = m.build(ctx, monthStart(now), now)
	return n, err
}

// build writes the report of the month that starts at from; data says
// whether any monitor was checked in it.
func (m *Monthly) build(ctx context.Context, from, now time.Time) (n notify.Notification, data bool, err error) {
	lang := m.Settings.Get().General.Lang()
	to := from.AddDate(0, 1, 0)
	if to.After(now) {
		to = now
	}
	up, err := m.Engine.UptimeBetween(ctx, from, to)
	if err != nil {
		return n, false, err
	}
	mons := up.Monitors
	outages, err := uptime.OutagesBetween(ctx, m.Engine.DB, from, to)
	if err != nil {
		return n, false, err
	}
	title := tr(lang, "Monthly report, %s %d", from.Month(), from.Year())
	if len(mons) > 0 {
		title += ": " + percent(lang, average(mons))
	}
	n = notify.Notification{
		Kind: "report.monthly", Severity: notify.SeverityInfo, Tags: []string{"calendar"}, At: now,
		Title: title, Click: m.Notify.PageURL("/uptime"),
		Message: strings.Join([]string{availability(lang, up, to.Sub(from)), outageList(lang, mons, outages, from, to), backups(lang, m.Backups(), from.Location())}, "\n\n"),
	}
	return n, len(mons) > 0, nil
}

func average(mons []uptime.MonitorUptime) float64 {
	sum := 0.0
	for _, u := range mons {
		sum += u.Uptime
	}
	return sum / float64(len(mons))
}

func availability(lang string, up uptime.PeriodUptime, period time.Duration) string {
	mons := up.Monitors
	if len(mons) == 0 {
		return tr(lang, "There is no availability data for this month.")
	}
	var worst []uptime.MonitorUptime
	for _, u := range mons {
		if u.Uptime < 100 {
			worst = append(worst, u)
		}
	}
	sort.Slice(worst, func(i, j int) bool {
		if worst[i].Uptime != worst[j].Uptime {
			return worst[i].Uptime < worst[j].Uptime
		}
		return worst[i].Name < worst[j].Name
	})
	var lines []string
	for _, u := range worst {
		lines = append(lines, name(u.Name)+": "+percent(lang, u.Uptime))
	}
	out := section(lang, tr(lang, "Average availability: %s (monitors: %d)", percent(lang, average(mons)), len(mons)), lines)
	if ok := len(mons) - len(worst); ok > 0 && len(worst) > 0 {
		out += "\n" + tr(lang, "Without failures: %d", ok)
	}
	if up.NoData > 0 {
		out += "\n" + tr(lang, "Without data: %d", up.NoData)
	}
	// A hub that was off for a day or more must not pass for a good month.
	if total := days(period); period-time.Duration(up.Hours)*time.Hour >= 24*time.Hour && total > 1 {
		out += "\n" + tr(lang, "Data for %d of %d days", min(total-1, max(1, days(time.Duration(up.Hours)*time.Hour))), total)
	}
	return out
}

func days(d time.Duration) int { return int(math.Round(d.Hours() / 24)) }

// ownPart drops the outages that another one in the list explains. A monitor
// that is still down after its parent came back is down on its own account
// from then on. One whose parent has no outage to show (a machine, an archived
// monitor) stays whole, or the report would say that nothing happened.
func ownPart(names map[int64]string, all []uptime.Outage, to time.Time) []uptime.Outage {
	var out []uptime.Outage
next:
	for _, o := range all {
		if names[o.MonitorID] == "" {
			continue // a system or archived monitor
		}
		if o.Parent != 0 && names[o.Parent] != "" {
			end := to
			if o.End != nil && o.End.Before(to) {
				end = *o.End
			}
			for _, p := range all {
				if p.MonitorID != o.Parent || p.Start.After(o.Start.Add(grace)) || (p.End != nil && !p.End.After(o.Start)) {
					continue
				}
				if p.End == nil || end.Before(p.End.Add(grace)) {
					continue next
				}
				o.Start = *p.End
			}
		}
		out = append(out, o)
	}
	return out
}

func outageList(lang string, mons []uptime.MonitorUptime, all []uptime.Outage, from, to time.Time) string {
	names := map[int64]string{}
	for _, u := range mons {
		names[u.ID] = u.Name
	}
	type item struct {
		uptime.Outage
		inMonth time.Duration
	}
	var list []item
	var total time.Duration
	for _, o := range ownPart(names, all, to) {
		start, end := o.Start, to
		if start.Before(from) {
			start = from
		}
		if o.End != nil && o.End.Before(to) {
			end = *o.End
		}
		list = append(list, item{o, end.Sub(start)})
		total += end.Sub(start)
	}
	if len(list) == 0 {
		return tr(lang, "No outages")
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].inMonth > list[j].inMonth })
	var lines []string
	for _, o := range list {
		s := duration(lang, o.inMonth)
		if o.Start.Before(from) {
			s = tr(lang, "%s, since before this month", s)
		} else {
			at := o.Start.In(from.Location())
			s = tr(lang, "%s on day %d, %s", s, at.Day(), at.Format("15:04"))
		}
		if o.End == nil {
			s = tr(lang, "%s, still down", s)
		}
		lines = append(lines, name(names[o.MonitorID])+": "+s)
	}
	return section(lang, tr(lang, "Outages: %d, %s in total", len(list), duration(lang, total)), lines)
}

// backups counts as fine only a backup whose machine reports, whose last
// verdict is good and that has finished well at least once.
func backups(lang string, jobs []fleet.JobView, loc *time.Location) string {
	if len(jobs) == 0 {
		return tr(lang, "No backups are watched")
	}
	var lines []string
	for _, j := range jobs {
		why := ""
		switch {
		case j.Status == uptime.StatusPaused:
			why = "not watched"
		case j.MachineStatus != "up":
			why = "the machine is not reporting"
		case j.Status == uptime.StatusDown:
			why = "not working"
		case j.Status == uptime.StatusDegraded:
			why = "with warnings"
		case j.Status != uptime.StatusUp:
			why = "state unknown"
		}
		if why == "" && j.LastOK != nil {
			continue
		}
		if why == "" {
			why = "state unknown"
		}
		s := tr(lang, "%s, no good copy yet", why)
		if j.LastOK != nil {
			s = tr(lang, "%s, last good copy %s", why, time.UnixMilli(j.LastOK.Start).In(loc).Format("2006-01-02"))
		}
		lines = append(lines, name(j.Title)+" ("+name(j.MachineName)+"): "+s)
	}
	return section(lang, tr(lang, "Backups today: %d of %d fine", len(jobs)-len(lines), len(jobs)), lines)
}

// section is a heading and its first lines.
func section(lang, head string, lines []string) string {
	more := len(lines) - shown
	if more > 0 {
		lines = append(lines[:shown:shown], tr(lang, "And %d more.", more))
	}
	return strings.Join(append([]string{head}, lines...), "\n")
}

// tr translates the arguments too when they are messages.
func tr(lang, format string, args ...any) string {
	return l10n.Translate(lang, fmt.Sprintf(format, args...))
}

func duration(lang string, d time.Duration) string {
	return l10n.Translate(lang, uptime.HumanDuration(d))
}

// percent rounds down: 99.999 % must not read as a month without failures.
func percent(lang string, v float64) string {
	if v >= 100 {
		return "100 %"
	}
	s := fmt.Sprintf("%.2f %%", math.Floor(v*100+1e-6)/100)
	if lang == l10n.ES {
		s = strings.Replace(s, ".", ",", 1)
	}
	return s
}

// name keeps a name on one short line.
func name(s string) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > 40 {
		return string(r[:39]) + "…"
	}
	return string(r)
}
