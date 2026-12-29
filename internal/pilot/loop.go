package pilot

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/notify"
)

// events that can give the pilot something to do.
var watched = map[string]bool{"discovered": true, "services": true, "device": true, "incident": true, "monitor": true, "container": true, "update": true}

// detectEvery is how often the detectors run on their own.
const detectEvery = 10 * time.Minute

// Start runs the loop: due verifications every 15 s, the detectors every 10
// min and shortly after something changes, the digests and the inventory
// agent's daily pass at their time. While
// something is missing but not yet for GoneAfter, detectGone runs every 15 s
// too, so a removed app is archived soon after the margin.
func (p *Pilot) Start(ctx context.Context) {
	p.began = p.now()
	p.recoverInterrupted(ctx)
	p.mu.Lock()
	if p.kick == nil {
		p.kick = make(chan struct{}, 1)
	}
	p.mu.Unlock()
	var evs <-chan struct{}
	if p.Subscribe != nil {
		ch, cancel := p.Subscribe()
		relay := make(chan struct{}, 1)
		evs = relay
		go func() {
			defer cancel()
			for {
				select {
				case <-ctx.Done():
					return
				case e, ok := <-ch:
					if !ok {
						return
					}
					// "monitor" fires on every check: only status changes matter,
					// and incidents bring those.
					if watched[e.Type] && e.Type != "monitor" {
						select {
						case relay <- struct{}{}:
						default:
						}
					}
				}
			}
		}()
	}
	go func() {
		verify := time.NewTicker(15 * time.Second)
		detect := time.NewTicker(detectEvery)
		digest := time.NewTicker(time.Minute)
		defer verify.Stop()
		defer detect.Stop()
		defer digest.Stop()
		var debounce <-chan time.Time
		first := time.After(20 * time.Second)
		for {
			select {
			case <-ctx.Done():
				return
			case <-verify.C:
				p.verifyDue(ctx)
				p.settle(ctx)
				p.resume(ctx)
				if p.goneWaiting.Load() {
					p.DetectGone(ctx)
				}
			case <-p.kick:
				p.verifyDue(ctx)
			case <-evs:
				if debounce == nil {
					debounce = time.After(5 * time.Second)
				}
			case <-debounce:
				debounce = nil
				p.Detect(ctx)
			case <-first:
				p.Detect(ctx)
			case <-detect.C:
				p.Detect(ctx)
			case <-digest.C:
				p.minute(ctx)
			}
		}
	}()
}

// minute is what goes out at a time of day. The day's pass of the inventory
// agent doesn't wait for the next round of the detectors: near midnight that
// round falls on another day, and the pass would never go out.
func (p *Pilot) minute(ctx context.Context) {
	p.digestDue(ctx)
	if p.aiRound(ctx, false).owed {
		p.Detect(ctx)
	}
}

// --- digest ---

// DigestChange is one line of "what changed".
type DigestChange struct {
	At      time.Time `json:"at"`
	Summary string    `json:"summary"`
}

type Digest struct {
	Period    string           `json:"period"`
	From      time.Time        `json:"from"`
	To        time.Time        `json:"to"`
	Text      string           `json:"text"`
	Empty     bool             `json:"empty"`
	Changes   []DigestChange   `json:"changes"`
	Actions   []*Action        `json:"actions"`
	Awaiting  []Awaiting       `json:"awaiting"`
	Incidents []DigestIncident `json:"incidents"`
}

type Awaiting struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

type DigestIncident struct {
	ID          int64      `json:"id"`
	MonitorName string     `json:"monitorName"`
	StartedAt   time.Time  `json:"startedAt"`
	EndedAt     *time.Time `json:"endedAt"`
}

// BuildDigest gathers a day's or a week's summary, its text in lang.
func (p *Pilot) BuildDigest(ctx context.Context, period, lang string) Digest {
	to := p.now()
	from := to.Add(-24 * time.Hour)
	if period == "week" {
		from = to.Add(-7 * 24 * time.Hour)
	} else {
		period = "day"
	}
	d := Digest{Period: period, From: from, To: to, Changes: []DigestChange{}, Actions: []*Action{}, Awaiting: []Awaiting{}, Incidents: []DigestIncident{}}
	if p.Changes != nil {
		d.Changes = append(d.Changes, p.Changes(ctx, from)...)
	}
	if acts, err := p.query(ctx, `SELECT `+actionCols+` FROM pilot_actions WHERE created_at>=? AND state NOT IN ('skipped') ORDER BY id DESC LIMIT 200`, from.UnixMilli()); err == nil {
		d.Actions = acts
	}
	if p.Review != nil {
		if items, err := p.Review.List(ctx, false); err == nil {
			for _, it := range items {
				if it.Kind == "approval" && it.State == "open" && !it.Deciding {
					d.Awaiting = append(d.Awaiting, Awaiting{ID: it.ID, Title: it.Title})
				}
			}
		}
	}
	var incs []Incident
	if p.read(ctx, "/api/v1/incidents", &incs) == nil {
		for _, in := range incs {
			if in.StartedAt.After(from) && in.SuppressedBy == nil {
				d.Incidents = append(d.Incidents, DigestIncident{ID: in.ID, MonitorName: in.MonitorName, StartedAt: in.StartedAt, EndedAt: in.EndedAt})
			}
		}
	}
	d.Empty = len(d.Changes) == 0 && len(d.Actions) == 0 && len(d.Awaiting) == 0 && len(d.Incidents) == 0
	d.Text = digestText(d, lang)
	return d
}

// plural picks the format for n: one is used as is for 1, many takes n.
func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return fmt.Sprintf(many, n)
}

// digestText writes the digest in lang. It is several lines, and l10n
// translates a message as a whole, so each line is translated here.
func digestText(d Digest, lang string) string {
	tr := func(s string) string { return l10n.Translate(lang, s) }
	week := d.Period == "week"
	if d.Empty {
		if week {
			return tr("Nothing worth telling happened this week.")
		}
		return tr("Nothing worth telling happened today.")
	}
	when := "Today"
	if week {
		when = "This week"
	}
	var b strings.Builder
	done, failed, undone := 0, 0, 0
	for _, a := range d.Actions {
		switch a.State {
		case "done", "verifying":
			done++
		case "failed":
			failed++
		case "undone":
			undone++
		}
	}
	open := 0
	for _, in := range d.Incidents {
		if in.EndedAt == nil {
			open++
		}
	}
	b.WriteString(tr(fmt.Sprintf("%s: %s in the homelab, %s and %s by the pilot.", when,
		plural(len(d.Changes), "1 change", "%d changes"), plural(len(d.Incidents), "1 alert", "%d alerts"), plural(done, "1 action done", "%d actions done"))))
	if n := failed + undone; n > 0 {
		b.WriteString("\n" + tr(plural(n, "1 action failed or was undone.", "%d actions failed or were undone.")))
	}
	if open > 0 {
		b.WriteString("\n" + tr(plural(open, "1 alert is still open.", "%d alerts are still open.")))
	}
	lines := 0
	for _, a := range d.Actions {
		if lines == 5 {
			break
		}
		if a.State == "done" || a.State == "verifying" || a.State == "undone" || a.State == "failed" {
			mark := "✓"
			if a.State == "undone" || a.State == "failed" {
				mark = "↩"
			}
			fmt.Fprintf(&b, "\n%s %s", mark, tr(a.Title))
			lines++
		}
	}
	for i, c := range d.Changes {
		if i == 3 {
			break
		}
		fmt.Fprintf(&b, "\n· %s", tr(c.Summary))
	}
	if n := len(d.Awaiting); n > 0 {
		b.WriteString("\n" + tr(plural(n, "1 thing awaits your approval.", "%d things await your approval.")))
		for i, a := range d.Awaiting {
			if i == 3 {
				break
			}
			fmt.Fprintf(&b, "\n? %s", tr(a.Title))
		}
	}
	return b.String()
}

// SendDigest builds and sends one digest; it says whether it sent anything.
func (p *Pilot) SendDigest(ctx context.Context, period string, force bool) bool {
	d := p.BuildDigest(ctx, period, p.lang())
	if d.Empty && !force {
		return false
	}
	title := "Farranest: daily summary"
	if d.Period == "week" {
		title = "Farranest: weekly summary"
	}
	p.notify(notify.Notification{Kind: "pilot.digest", Title: title, Message: d.Text, Tags: []string{"lighthouse"}})
	key := "last_daily"
	if d.Period == "week" {
		key = "last_weekly"
	}
	p.putState(ctx, key, p.now().Format(time.RFC3339))
	return true
}

// digestDue sends the digests whose time has come, once per period.
func (p *Pilot) digestDue(ctx context.Context) {
	set := p.settings().Digest
	at, err := time.Parse("15:04", set.At)
	if err != nil {
		return
	}
	now := p.now().In(p.loc())
	due := time.Date(now.Year(), now.Month(), now.Day(), at.Hour(), at.Minute(), 0, 0, now.Location())
	if now.Before(due) {
		return
	}
	if set.Daily {
		if last := p.stateTime(ctx, "last_daily"); last == nil || last.Before(due) {
			if !p.SendDigest(ctx, "day", false) {
				p.putState(ctx, "last_daily", p.now().Format(time.RFC3339))
			}
		}
	}
	wd := int(now.Weekday())
	if wd == 0 {
		wd = 7
	}
	if set.Weekly && wd == set.Weekday {
		if last := p.stateTime(ctx, "last_weekly"); last == nil || last.Before(due) {
			if !p.SendDigest(ctx, "week", false) {
				p.putState(ctx, "last_weekly", p.now().Format(time.RFC3339))
			}
		}
	}
}

// counts for the status.
func (p *Pilot) counts(ctx context.Context) map[string]int {
	now := p.now().In(p.loc())
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	out := map[string]int{}
	q := func(sql string, args ...any) int {
		var n int
		p.DB.QueryRowContext(ctx, sql, args...).Scan(&n)
		return n
	}
	out["today"] = q(`SELECT count(*) FROM pilot_actions WHERE applied_at>=? AND state IN ('done','verifying')`, day.UnixMilli())
	out["week"] = q(`SELECT count(*) FROM pilot_actions WHERE applied_at>=? AND state IN ('done','verifying')`, now.Add(-7*24*time.Hour).UnixMilli())
	out["awaiting"] = q(`SELECT count(*) FROM pilot_actions WHERE state='awaiting'`)
	out["failed"] = q(`SELECT count(*) FROM pilot_actions WHERE state IN ('failed','undone') AND created_at>=?`, now.Add(-7*24*time.Hour).UnixMilli())
	return out
}
