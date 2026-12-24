package diagnose

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/updates"
	"github.com/farravid/farranest/internal/uptime"
)

const (
	recent  = time.Hour        // a change this close to a failure is a suspect
	atOnce  = 10 * time.Minute // incidents this close started together
	fileAge = 7 * 24 * time.Hour
)

var errCut = errors.New("there are more than fit in one read")

type incident struct {
	uptime.Incident
	Remediations []struct {
		At                     time.Time
		Actor, Action, Outcome string
	}
	Diagnoses []struct {
		At      time.Time
		Summary string
	}
}

// subject is what the run found out about what it was asked for. Written while
// only one goroutine runs.
type subject struct {
	incident  *incident
	monitor   *uptime.View
	container *fleet.ContainerView
	machine   *fleet.Machine

	incidents  []incident
	monitors   []uptime.View
	containers []fleet.ContainerView

	// failing: it is failing now. past: the incident asked for is over.
	failing, past bool
	// t0 is when it broke, if dated; else it is now. end is until when what
	// happened may have to do with it.
	dated   bool
	t0, end time.Time

	links  []link
	mounts []agentproto.LookMount

	once    sync.Once
	storage []agentproto.LookFilesystem
}

func escape(id string) string { return url.PathEscape(id) }

func (r *run) collect(s Subject) error {
	var err error
	together(
		func() {
			if s.Kind == "incident" {
				err = r.fetch(0, "/incidents/"+s.ID, &r.incident)
			}
		},
		func() { r.get(0, "incidents", "/incidents", &r.incidents) },
		func() { r.get(0, "monitors", "/monitors?all=1&state=any", &r.monitors) },
		func() { r.get(0, "containers", "/containers", &r.containers) },
	)
	if err != nil {
		return err
	}
	id, _ := strconv.ParseInt(s.ID, 10, 64)
	machine := int64(0)
	switch s.Kind {
	case "incident":
		r.monitor = r.monitorOf(r.incident.MonitorID)
	case "monitor":
		if r.monitor = r.monitorOf(id); r.monitor == nil {
			// The list may be what failed: this says it with its reason.
			var m uptime.View
			if err := r.fetch(0, "/monitors/"+s.ID, &m); err != nil {
				return err
			}
			r.monitor = &m
		}
	case "container":
		if r.container = r.containerOf(s.ID); r.container == nil {
			var c fleet.ContainerView
			if err := r.fetch(0, "/containers/"+escape(s.ID), &c); err != nil {
				return err
			}
			r.container = &c
		}
	case "machine":
		machine = id
	}
	r.relate()
	switch {
	case r.container != nil:
		machine = r.container.MachineID
	case machine == 0 && r.monitor != nil:
		machine = cmp.Or(r.monitor.MachineID, r.monitor.CheckFrom)
	}
	if machine != 0 {
		var m fleet.Machine
		if err := r.fetch(0, fmt.Sprintf("/machines/%d", machine), &m); err == nil {
			r.machine = &m
		} else if s.Kind == "machine" {
			return err
		} else {
			r.miss("machine", err)
		}
	}
	if s.Kind == "machine" && r.machine.MonitorID != 0 {
		r.monitor = r.monitorOf(r.machine.MonitorID)
	}
	r.when()
	r.describe()

	// The state and the log of the subject go first: in a slow machine there may
	// be no time for the rest.
	fs := []func(){r.changesInFarranest, r.updates, r.attempts, r.linked}
	if r.container != nil {
		fs = append(fs, func() { r.inside(*r.container, 0) })
	} else if r.monitor != nil {
		fs = append(fs, r.unitOrJob)
	}
	together(fs...)
	fs = []func(){r.topology}
	if r.container != nil {
		fs = append(fs, func() { r.files(*r.container) })
	}
	if r.machine != nil {
		fs = append(fs, r.host)
	}
	together(fs...)
	return nil
}

func (r *run) monitorOf(id int64) *uptime.View {
	for i := range r.monitors {
		if r.monitors[i].ID == id {
			return &r.monitors[i]
		}
	}
	return nil
}

func (r *run) containerOf(id string) *fleet.ContainerView {
	for i := range r.containers {
		if r.containers[i].ID == id {
			return &r.containers[i]
		}
	}
	return nil
}

func same(a, b *int64) bool { return a != nil && b != nil && *a == *b }

// match says how sure it is that a monitor watches a container: its own, one of
// the same service, or one that depends on its own. A monitor may depend on
// several containers, and then the one with its name goes first.
func match(c fleet.ContainerView, m uptime.View) int {
	sure := 0
	if same(c.MonitorID, &m.ID) {
		sure += own
	}
	if same(c.ServiceID, m.ServiceID) {
		sure += service
	}
	if c.MonitorID != nil && slices.Contains(m.ParentIDs, *c.MonitorID) {
		sure += parent
	}
	if sure > 0 && strings.EqualFold(c.Name, m.Name) {
		sure++
	}
	return sure
}

const (
	parent  = 2
	service = 4
	own     = 8
)

// watched is the container a monitor watches.
func (r *run) watched(m uptime.View) *fleet.ContainerView {
	var out *fleet.ContainerView
	best := 0
	for i, c := range r.containers {
		if sure := match(c, m); sure > best {
			best, out = sure, &r.containers[i]
		}
	}
	return out
}

// relate finds the container a monitor watches, or the monitor that watches a
// container from outside.
func (r *run) relate() {
	if r.monitor != nil && r.container == nil {
		r.container = r.watched(*r.monitor)
		return
	}
	c := r.container
	if c == nil || r.monitor != nil {
		return
	}
	best := -1
	for i, m := range r.monitors {
		// One that only depends on this container is of another one, if it has it.
		if sure := match(*c, m); sure == 0 {
			continue
		} else if w := r.watched(m); sure < service && w != nil && w.ID != c.ID {
			continue
		}
		// The one that fails; then one in use; then the one that sees it from outside.
		rank := 0
		if m.Status.Bad() {
			rank += 4
		}
		if m.ArchivedAt == nil {
			rank += 2
		}
		if !same(c.MonitorID, &m.ID) {
			rank++
		}
		if rank > best {
			best, r.monitor = rank, &r.monitors[i]
		}
	}
}

// when says whether it fails and since when.
func (r *run) when() {
	r.t0, r.end = r.now, r.now
	since := func(at time.Time) {
		if r.dated = !at.IsZero() && !at.After(r.now); r.dated {
			r.t0 = at
		}
	}
	if in := r.incident; in != nil {
		r.failing, r.past = in.EndedAt == nil, in.EndedAt != nil
		since(in.StartedAt)
		if r.past {
			r.end = in.EndedAt.Add(5 * time.Minute)
		}
		return
	}
	if m := r.monitor; m != nil && m.Status.Bad() {
		r.failing = true
		since(moment(m.StatusSince))
		for i, in := range r.incidents {
			if in.MonitorID == m.ID && in.EndedAt == nil {
				r.incident = &r.incidents[i]
				since(in.StartedAt)
			}
		}
	}
	if c := r.container; c != nil && !r.failing && broken(*c) {
		r.failing = true
		since(r.broke(*c))
	}
	if m := r.machine; m != nil && r.container == nil && !r.failing && m.Status == "down" {
		r.failing = true
		since(m.StatusSince)
	}
}

// close: it happened around the failure.
func (r *run) close(t time.Time) bool {
	return r.dated && !t.IsZero() && t.After(r.t0.Add(-recent)) && t.Before(r.t0.Add(recent)) && !t.After(r.end)
}

// today marks what is so now, in the diagnosis of an incident that is over.
func (r *run) today(at time.Time, text string) string {
	if r.past && (at.IsZero() || at.After(r.end)) {
		return "now, not during the incident: " + text
	}
	return text
}

// broke is when a container that no monitor saw fail did, or zero if it can't
// be known.
func (r *run) broke(c fleet.ContainerView) time.Time {
	var d agentproto.LookContainer
	if r.offline() || r.fetch(c.MachineID, "/containers/"+escape(c.ID)+"/detail", &d) != nil {
		return time.Time{}
	}
	if d.State != "running" {
		return parse(d.FinishedAt)
	}
	if h := d.Health; h != nil && len(h.Checks) > 0 {
		return parse(h.Checks[min(max(0, len(h.Checks)-h.Failing), len(h.Checks)-1)].At)
	}
	return time.Time{}
}

// broken is a container that is not as it should: one that finished well may
// be a job that has done its work.
func broken(c fleet.ContainerView) bool {
	return unhealthy(c) || c.State == "restarting" || c.State == "dead" || c.State == "paused" || c.State == "exited" && c.ExitCode != 0
}

func unhealthy(c fleet.ContainerView) bool { return c.Health != nil && *c.Health == "unhealthy" }

func state(c fleet.ContainerView) string {
	s := c.State
	if c.State == "exited" || c.State == "restarting" || c.State == "dead" {
		s += fmt.Sprintf(", exit code %d", c.ExitCode)
	}
	if c.Health != nil && *c.Health != "" && *c.Health != "none" {
		s += ", " + *c.Health
	}
	return s
}

func val(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func moment(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

func parse(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	if t.Year() < 2000 {
		return time.Time{}
	}
	return t
}

// fresh corrects what the machine said in its last report, up to a minute ago.
func fresh(c fleet.ContainerView, d agentproto.LookContainer) fleet.ContainerView {
	c.State, c.ExitCode, c.Health = d.State, d.ExitCode, nil
	if d.State == "stopped" { // Podman's word
		c.State = "exited"
	}
	if d.Health != nil {
		c.Health = &d.Health.Status
	}
	if d.StartedAt != "" {
		c.StartedAt = &d.StartedAt
	}
	return c
}

// describe says what Farranest itself knows of the subject.
func (r *run) describe() {
	if in := r.incident; in != nil {
		text := fmt.Sprintf("incident %d is open", in.ID)
		if r.monitor == nil || r.monitor.LastMessage != in.Message {
			text += ": " + cmp.Or(in.Message, in.Cause)
		}
		if in.EndedAt != nil {
			text = fmt.Sprintf("incident %d ended at %s, it was: %s", in.ID, in.EndedAt.Local().Format(stamp), cmp.Or(in.Message, in.Cause))
		}
		r.add(item{in: about, drop: signal, at: in.StartedAt, source: "incident", text: text})
	}
	if m := r.monitor; m != nil {
		r.describeMonitor(*m)
	}
	r.alsoFailing()
}

func (r *run) describeMonitor(m uptime.View) {
	source := fmt.Sprintf("monitor %d “%s”", m.ID, m.Name)
	since := moment(m.StatusSince)
	what := m.Type
	if m.Target != "" && !m.System {
		what += " " + m.Target
	}
	if m.Type == "http" {
		what += ", expects status " + cmp.Or(m.ExpectedStatus, "200-299")
	}
	switch {
	case m.ArchivedAt != nil:
		r.add(item{in: about, drop: signal, at: *m.ArchivedAt, source: source, text: "archived: nothing checks it since then (" + what + ")"})
	case m.Status.Bad():
		r.add(item{in: abnormal, at: since, source: source, text: r.today(since, string(m.Status)+": "+cmp.Or(m.LastMessage, "without a message")+" ("+what+")")})
	default:
		r.add(item{in: about, drop: signal, at: since, source: source, text: string(m.Status) + " since then (" + what + ")"})
	}
	if m.ArchivedAt != nil {
		return
	}
	if m.Flapping {
		r.add(item{in: abnormal, at: since, source: source, text: "it keeps going down and coming back"})
	}
	for what, at := range map[string]*time.Time{"certificate": m.CertExpiresAt, "domain": m.DomainExpiresAt} {
		if at == nil {
			continue
		}
		if left := at.Sub(r.now); left < 0 {
			r.add(item{in: abnormal, at: *at, source: source, text: "its " + what + " expired " + span(-left) + " ago"})
		} else if left < 3*24*time.Hour {
			r.add(item{in: abnormal, at: *at, source: source, text: "its " + what + " expires in " + span(left)})
		} else {
			r.add(item{in: working, drop: healthy, text: what + " valid until " + at.Local().Format("2006-01-02")})
		}
	}
	for _, id := range m.ParentIDs {
		p := r.monitorOf(id)
		if p == nil || r.container != nil && same(r.container.MonitorID, &p.ID) || r.machine != nil && p.ID == r.machine.MonitorID {
			continue
		}
		r.dependency(fmt.Sprintf("monitor %d “%s”", p.ID, p.Name), "watched as what it depends on", string(p.Status)+" "+p.LastMessage, moment(p.StatusSince), verdictOf(p.Status == uptime.StatusUp, p.Status.Bad()))
	}
}

type verdict int

const (
	fine verdict = iota
	unsure
	wrong
)

func verdictOf(good, bad bool) verdict {
	switch {
	case bad:
		return wrong
	case good:
		return fine
	}
	return unsure
}

func (r *run) dependency(source, how, now string, since time.Time, v verdict) {
	switch v {
	case fine:
		r.add(item{in: working, drop: healthy, text: source + ": " + now})
	case unsure:
		r.add(item{in: depends, drop: useful, at: since, source: source, text: how + ": " + now})
	case wrong:
		r.add(item{in: abnormal, rank: 1, at: since, source: source, text: r.today(since, how+": "+now+r.away(since))})
	}
}

// alsoFailing: what went down at the same time points at a common cause.
func (r *run) alsoFailing() {
	if !r.dated {
		return
	}
	var with []incident
	for _, in := range r.incidents {
		if r.monitor != nil && in.MonitorID == r.monitor.ID || r.incident != nil && in.ID == r.incident.ID || in.StartedAt.Sub(r.t0).Abs() > atOnce {
			continue
		}
		with = append(with, in)
	}
	for _, in := range top(with, 6) {
		text := fmt.Sprintf("incident %d: %s", in.ID, cmp.Or(in.Message, in.Cause))
		if in.EndedAt != nil {
			text += " (over)"
		}
		r.add(item{in: sameTime, drop: useful, at: in.StartedAt, source: fmt.Sprintf("monitor %d “%s”", in.MonitorID, in.MonitorName), text: text})
	}
	if len(with) > 6 {
		var names []string
		for _, in := range with[6:] {
			names = append(names, in.MonitorName)
		}
		r.add(item{in: sameTime, drop: useful, source: "incidents", text: fmt.Sprintf("and %d more: %s", len(names), strings.Join(names, ", "))})
	}
}

// changesInFarranest reads who changed what, in Farranest and from it.
func (r *run) changesInFarranest() {
	put := func(es []audit.Entry, own bool) {
		for _, e := range es {
			if strings.HasPrefix(e.Action, "auth.") || strings.HasPrefix(e.Action, "incident.") {
				continue
			}
			drop := extra
			if own || r.mine(e.Target, e.Summary) {
				drop = useful
				if r.t0.Sub(e.At).Abs() < recent {
					drop = signal
				}
			}
			r.add(item{in: changes, drop: drop, at: e.At, source: "audit, by " + e.Actor, text: e.Summary + " [" + strings.TrimSpace(e.Action+" "+e.Target) + "]" + r.away(e.At)})
		}
	}
	together(
		func() {
			if r.monitor == nil {
				return
			}
			var es []audit.Entry
			if r.get(0, "audit of the monitor", fmt.Sprintf("/audit?target=monitor:%d&limit=4", r.monitor.ID), &es) {
				put(es, true)
			}
		},
		func() {
			var es []audit.Entry
			q := url.Values{"since": {r.t0.Add(-24 * time.Hour).UTC().Format(time.RFC3339)}, "until": {r.t0.Add(5 * time.Minute).UTC().Format(time.RFC3339)}, "limit": {"100"}}
			if !r.get(0, "audit", "/audit?"+q.Encode(), &es) {
				return
			}
			var mine, others []audit.Entry
			for _, e := range es {
				if r.monitor != nil && e.Target == fmt.Sprintf("monitor:%d", r.monitor.ID) {
					continue
				}
				if r.mine(e.Target, e.Summary) {
					mine = append(mine, e)
				} else {
					others = append(others, e)
				}
			}
			put(top(mine, 6), true)
			put(top(others, 5), false)
		})
}

// mine: an entry of the audit is about the subject or what it runs on.
func (r *run) mine(target, summary string) bool {
	if c := r.container; c != nil {
		if strings.HasPrefix(target, "container:") {
			return target == "container:"+c.ID
		}
		if names(summary, c.Name) || c.ServiceID != nil && target == fmt.Sprintf("service:%d", *c.ServiceID) {
			return true
		}
	}
	if m := r.monitor; m != nil && m.ServiceID != nil && target == fmt.Sprintf("service:%d", *m.ServiceID) {
		return true
	}
	return r.container == nil && r.machine != nil && (target == fmt.Sprintf("machine:%d", r.machine.ID) || strings.HasPrefix(target, fmt.Sprintf("unit:%d:", r.machine.ID)))
}

// names says whether a text names a container: "db" is not in "app-db".
func names(text, name string) bool {
	return slices.ContainsFunc(strings.FieldsFunc(text, func(c rune) bool {
		return !unicode.IsLetter(c) && !unicode.IsDigit(c) && !strings.ContainsRune("_.-/", c)
	}), func(word string) bool { return strings.Trim(word, ".-/") == name })
}

func (r *run) updates() {
	c := r.container
	if c == nil {
		return
	}
	var runs []updates.Run
	if !r.getAny("updates", "/updates/runs?limit=5&container="+url.QueryEscape(c.ID), &runs) {
		return
	}
	for _, u := range runs {
		d := r.t0.Sub(u.StartedAt)
		if d > fileAge {
			continue
		}
		drop := useful
		if d.Abs() < 24*time.Hour {
			drop = signal
		}
		r.add(item{in: changes, drop: drop, at: u.StartedAt, source: "update of " + u.Name, text: fmt.Sprintf("%s to %s by %s: %s%s", u.From.Tag, u.To.Tag, u.Actor, u.State, r.away(u.StartedAt))})
	}
}

// attempts: what was already done about it, and how it ended.
func (r *run) attempts() {
	var own []incident
	for _, in := range r.incidents {
		if r.incident != nil && in.ID == r.incident.ID || r.monitor != nil && in.MonitorID == r.monitor.ID && r.t0.Sub(in.StartedAt).Abs() < fileAge {
			own = append(own, in)
		}
	}
	if r.incident != nil && !slices.ContainsFunc(own, func(in incident) bool { return in.ID == r.incident.ID }) {
		own = append(own, *r.incident)
	}
	ids := map[string]int64{}
	for _, in := range own {
		ids[fmt.Sprintf("incident:%d", in.ID)] = in.ID
		drop := extra
		if r.incident != nil && in.ID == r.incident.ID {
			drop = useful
		} else if in.EndedAt != nil {
			r.add(item{in: tried, drop: extra, at: in.StartedAt, source: fmt.Sprintf("incident %d", in.ID), text: "it failed before, for " + span(in.EndedAt.Sub(in.StartedAt)) + ": " + cmp.Or(in.Message, in.Cause)})
		}
		for _, a := range in.Remediations {
			r.add(item{in: tried, drop: drop, at: a.At, source: fmt.Sprintf("incident %d", in.ID), text: a.Actor + " did " + a.Action + ": " + cmp.Or(a.Outcome, "not known yet how it ended")})
		}
		for _, d := range in.Diagnoses {
			if d.Summary != "" {
				r.add(item{in: tried, drop: drop + 1, at: d.At, source: fmt.Sprintf("diagnosis by the AI of incident %d", in.ID), text: d.Summary})
			}
		}
	}
	if len(ids) == 0 {
		return
	}
	var acts []struct {
		Target, Title, State, Source string
		Result                       *string
		CreatedAt                    time.Time
		AppliedAt                    *time.Time
	}
	if !r.getAny("pilot", "/pilot/actions?limit=100", &acts) {
		return
	}
	for _, a := range acts {
		target, _, _ := strings.Cut(a.Target, "/")
		id, ok := ids[target]
		if !ok {
			continue
		}
		drop := extra
		if r.incident != nil && id == r.incident.ID {
			drop = useful
		}
		text := a.Title + ": " + a.State
		if val(a.Result) != "" {
			text += ", " + *a.Result
		}
		at := a.CreatedAt
		if a.AppliedAt != nil {
			at = *a.AppliedAt
		}
		r.add(item{in: tried, drop: drop, at: at, source: "pilot, " + target, text: text})
	}
}

type link struct{ id, how string }

const (
	sameProject = "same project"
	maxLinked   = 8 // containers around the subject that are looked into
)

// linked reads what the subject depends on, and its neighbours.
func (r *run) linked() {
	node := ""
	switch {
	case r.container != nil:
		node = "ctr:" + r.container.ID
	case r.monitor != nil && r.monitor.ServiceID != nil:
		node = fmt.Sprintf("svc:%d", *r.monitor.ServiceID)
	}
	var links []link
	if node != "" {
		var n struct {
			Edges     []struct{ From, To, Kind string }
			Neighbors []struct {
				ID, Label, Status string
				StatusText        *string
			}
			Changes []struct {
				At      time.Time
				Kind    string
				Summary string
			}
		}
		r.getAny("map", "/homelab/nodes/"+escape(node), &n)
		for _, e := range n.Edges {
			if e.From != node || !slices.Contains([]string{"depends_on", "references", "vpn", "network_of"}, e.Kind) {
				continue
			}
			how := strings.ReplaceAll(e.Kind, "_", " ")
			if id, ok := strings.CutPrefix(e.To, "ctr:"); ok {
				links = append(links, link{id, how})
				continue
			}
			for _, b := range n.Neighbors {
				if b.ID == e.To && b.Status != "" {
					r.dependency(b.Label, how, strings.TrimSpace(b.Status+" "+val(b.StatusText)), time.Time{}, verdictOf(b.Status == "up", b.Status == "down" || b.Status == "degraded"))
				}
			}
		}
		for _, c := range top(n.Changes, 6) {
			if r.t0.Sub(c.At) < 24*time.Hour && c.At.Before(r.t0.Add(5*time.Minute)) {
				r.add(item{in: changes, drop: aside, at: c.At, source: "map", text: c.Summary + r.away(c.At)})
			}
		}
	}
	c := r.container
	if c == nil {
		return
	}
	if name, ok := strings.CutPrefix(c.NetworkMode, "container:"); ok {
		links = append(links, link{fmt.Sprintf("%d:%s", c.MachineID, name), "uses its network"})
	}
	for _, o := range r.containers {
		if o.MachineID == c.MachineID && o.ID != c.ID && c.ComposeProject != nil && val(o.ComposeProject) == *c.ComposeProject {
			links = append(links, link{o.ID, sameProject})
		}
	}
	seen := map[string]bool{c.ID: true}
	links = slices.DeleteFunc(links, func(l link) bool {
		was := seen[l.id]
		seen[l.id] = true
		return was
	})
	// What it needs goes first, and then what is not as it should.
	worth := func(l link) int {
		if l.how != sameProject {
			return 0
		}
		if o := r.containerOf(l.id); o != nil && broken(*o) {
			return 1
		}
		return 2
	}
	slices.SortStableFunc(links, func(a, b link) int { return cmp.Compare(worth(a), worth(b)) })
	r.links = links
}

// topology looks at what the subject depends on, and inside what fails.
func (r *run) topology() {
	type seen struct {
		*fleet.ContainerView
		stopped time.Time
	}
	now := make([]seen, len(r.links))
	var reads []func()
	for i, l := range r.links {
		o := r.containerOf(l.id)
		now[i].ContainerView = o
		if o == nil || !r.failing && !r.past || r.offline() {
			continue
		}
		if len(reads) == maxLinked {
			if broken(*o) {
				r.miss("container "+l.id, fmt.Errorf("only %d of the containers around it are looked into", maxLinked))
			}
			continue
		}
		reads = append(reads, func() {
			var d agentproto.LookContainer
			if r.get(o.MachineID, "container "+l.id, "/containers/"+escape(l.id)+"/detail", &d) {
				f := fresh(*o, d)
				now[i].ContainerView = &f
				if f.State == "exited" || f.State == "dead" {
					now[i].stopped = parse(d.FinishedAt)
				}
			}
		})
	}
	together(reads...)
	var look []func()
	for i, l := range r.links {
		o, at := now[i].ContainerView, now[i].stopped
		if o == nil {
			// The list itself may be what could not be read.
			if len(r.containers) > 0 {
				r.dependency("container "+l.id, l.how, "it does not exist", time.Time{}, wrong)
			}
			continue
		}
		over := o.State == "exited" || o.State == "dead"
		v := verdictOf(o.State == "running", broken(*o))
		// A neighbour is no suspect because it is stopped, but because it
		// stopped when this broke. Nor is, of an incident that is over, what
		// is so today.
		if v == wrong && (l.how == sameProject || r.past) && !r.close(at) && (over || !r.failing) {
			v = unsure
		}
		r.dependency("container "+o.ID, l.how, state(*o), at, v)
		if (v == wrong || v == unsure && l.how != sameProject && !r.past) && len(look) < 3 {
			look = append(look, func() { r.inside(*o, 1) })
		}
	}
	together(look...)
}

// inside reads a container and the moment it failed. rank 0 is the subject.
func (r *run) inside(c fleet.ContainerView, rank int) {
	source := "container " + c.ID
	if r.offline() {
		if rank == 0 {
			r.add(item{in: about, drop: signal, source: source, text: state(c) + " the last time its machine answered"})
		}
		return
	}
	base := "/containers/" + escape(c.ID)
	together(
		func() {
			c := c // the other reads use it meanwhile
			var d agentproto.LookContainer
			if r.get(c.MachineID, source, base+"/detail", &d) {
				if d.Note != "" {
					r.miss("events of "+source, errors.New(d.Note))
				}
				r.signs(c, d, rank)
				c = fresh(c, d)
				c.RestartCount = d.RestartCount
			} else if rank == 0 && broken(c) {
				r.add(item{in: abnormal, source: source, text: r.today(time.Time{}, state(c)+", as its machine last reported")})
			}
			if rank == 0 {
				text := state(c) + ", started then"
				if c.RestartCount > 0 {
					text += fmt.Sprintf("; Docker has restarted it %d times since it was created", c.RestartCount)
				}
				r.add(item{in: about, drop: signal, at: parse(val(c.StartedAt)), source: source, text: text})
			}
		},
		func() {
			most := 5
			if rank > 0 {
				most = 2
			}
			r.readLogs(c.MachineID, source, base+"/logs/search", most)
		})
}

// offline: its machine does not answer, and every read inside it would wait
// for nothing.
func (r *run) offline() bool {
	m := r.machine
	return m != nil && !m.Local && (m.Status == "off" || m.Status == "down")
}

func (r *run) files(c fleet.ContainerView) {
	if r.offline() {
		return
	}
	var fs agentproto.LookFiles
	what := "files of container " + c.ID
	if !r.get(c.MachineID, what, "/containers/"+escape(c.ID)+"/files", &fs) {
		return
	}
	if fs.Truncated {
		r.miss(what, errCut)
	}
	r.modified(fs.Files)
}

func (r *run) modified(files []agentproto.LookFile) {
	for _, f := range files {
		at := time.UnixMilli(f.Modified)
		d := r.t0.Sub(at)
		if f.Modified == 0 || d > fileAge || at.After(r.t0.Add(5*time.Minute)) {
			continue
		}
		drop := aside
		if d < 24*time.Hour {
			drop = signal
		}
		r.add(item{in: changes, drop: drop, at: at, source: "file", text: f.Path + " was modified" + r.away(at)})
	}
}

// signs are what the state of a container and its last day say of a failure.
func (r *run) signs(c fleet.ContainerView, d agentproto.LookContainer, rank int) {
	source := "container " + c.ID
	bad := func(at time.Time, text string) {
		r.add(item{in: abnormal, rank: rank, at: at, source: source, text: r.today(at, text)})
	}
	// Docker keeps few events, and the agent reads those of the last day.
	oldest := r.now.Add(-24 * time.Hour)
	if len(d.Events) >= 200 {
		oldest = time.UnixMilli(d.Events[0].At)
	}
	if r.dated && r.t0.Before(oldest) && d.Note == "" {
		r.miss("events of "+source+" before "+oldest.Local().Format(stamp), errors.New("only the latest ones can be read"))
	}
	finished := parse(d.FinishedAt)
	deaths, asked, codes := 0, false, map[string]bool{}
	var died time.Time
	oom := d.OOMKilled
	type did struct {
		last  time.Time
		count int
	}
	acts := map[string]*did{}
	var stops []time.Time
	for _, e := range d.Events {
		if name, _, _ := strings.Cut(e.Action, ":"); name == "kill" || name == "stop" {
			stops = append(stops, time.UnixMilli(e.At))
		}
	}
	for _, e := range d.Events {
		at := time.UnixMilli(e.At)
		name, _, _ := strings.Cut(e.Action, ":")
		if at.Before(r.t0.Add(-recent)) || at.After(r.end) || strings.HasPrefix(name, "exec") || strings.HasPrefix(name, "health_status") {
			continue
		}
		switch name {
		case "die", "died":
			// Someone who restarts what works is no failure.
			if r.failing || r.past || !slices.ContainsFunc(stops, func(s time.Time) bool { return at.Sub(s).Abs() < 30*time.Second }) {
				deaths, died = deaths+1, at
				codes[e.ExitCode] = true
			}
			name = "died with exit code " + e.ExitCode
		case "kill", "stop":
			asked = true
		case "oom":
			oom = true
		}
		if acts[name] == nil {
			acts[name] = &did{}
		}
		acts[name].last = at
		acts[name].count++
	}
	limit := ""
	if d.MemoryLimit > 0 {
		limit = "; its memory limit is " + size(uint64(d.MemoryLimit))
	}
	_, killed := codes["137"]
	stopped := d.State == "exited" || d.State == "dead" || d.State == "created" || d.State == "stopped"
	keeps := d.Restart == "always" || d.Restart == "unless-stopped"
	loops := deaths >= 3 || r.failing && deaths >= 2
	switch {
	case oom:
		bad(cmp.Or(died, finished), "killed for lack of memory"+limit)
	case loops && killed && !asked && len(codes) == 1:
		bad(died, "killed again and again (exit code 137) without anyone asking Docker for it: what a lack of memory looks like"+limit)
	case stopped && d.ExitCode == 137:
		bad(finished, "stopped, killed from outside (exit code 137); Docker records no lack of memory"+r.away(finished))
	case stopped && (d.ExitCode != 0 || keeps):
		bad(finished, fmt.Sprintf("%s with exit code %d%s", d.State, d.ExitCode, r.away(finished)))
	case d.State == "restarting" || d.State == "paused":
		bad(finished, fmt.Sprintf("%s, last exit code %d", d.State, d.ExitCode))
	}
	if loops {
		window := "since " + r.t0.Add(-recent).Local().Format(stamp)
		if r.past {
			window = "between " + r.t0.Add(-recent).Local().Format(stamp) + " and " + r.end.Local().Format(stamp)
		}
		bad(died, fmt.Sprintf("it died %d times %s; restart policy %s", deaths, window, cmp.Or(d.Restart, "no")))
	}
	// Between two deaths of a loop it runs, and there may be no events of them.
	if started := parse(d.StartedAt); r.failing && r.dated && deaths == 0 && d.RestartCount >= 2 && started.After(r.t0.Add(-recent)) {
		bad(started, fmt.Sprintf("it started again then%s; Docker has restarted it %d times since it was created", r.away(started), d.RestartCount))
	}
	if d.Error != "" {
		bad(finished, "Docker: "+d.Error)
	}
	if h := d.Health; h != nil && h.Status == "unhealthy" {
		text, at := fmt.Sprintf("its health check fails %d times in a row", h.Failing), time.Time{}
		if n := len(h.Checks); n > 0 {
			text, at = text+": "+h.Checks[n-1].Output, parse(h.Checks[n-1].At)
		}
		bad(at, text)
	}
	if c.MemBytes != nil && c.MemLimitBytes != nil && *c.MemLimitBytes > 0 && *c.MemBytes*100 >= *c.MemLimitBytes*95 {
		bad(time.Time{}, "it uses "+size(*c.MemBytes)+" of the "+size(*c.MemLimitBytes)+" of memory it may use")
	}
	for name, a := range acts {
		text := name
		if a.count > 1 {
			text = fmt.Sprintf("%s ×%d, the last at this time", name, a.count)
		}
		drop := useful
		if name == "create" && r.failing {
			text, drop = "created: it is a new container", signal
		}
		if !r.failing {
			drop = aside
		}
		r.add(item{in: changes, drop: drop, at: a.last, source: "Docker, " + c.Name, text: text + r.away(a.last)})
	}
	if rank > 0 {
		return
	}
	r.mounts = d.Mounts
}

// mounted checks the disk behind a mount of the subject.
func (r *run) mounted(m agentproto.LookMount) {
	if m.Type != "bind" {
		return
	}
	for _, f := range r.disks() {
		if f.State == "unmounted" && (m.HostPath == f.Mount || strings.HasPrefix(m.HostPath, f.Mount+"/")) {
			r.add(item{in: abnormal, rank: 1, source: "disk", text: f.Mount + ", where its " + m.Target + " is, is not mounted"})
		}
	}
}

func (r *run) disks() []agentproto.LookFilesystem {
	if r.machine == nil || r.offline() {
		return nil
	}
	r.once.Do(func() {
		var d agentproto.LookDisk
		if r.get(r.machine.ID, "disks of "+r.machine.Name, fmt.Sprintf("/machines/%d/storage", r.machine.ID), &d) {
			if d.Truncated {
				r.miss("disks of "+r.machine.Name, errCut)
			}
			r.storage = d.Filesystems
		}
	})
	return r.storage
}

// host looks at the machine: what is wrong with it is wrong for all it runs.
func (r *run) host() {
	m := r.machine
	source := "machine " + m.Name
	alone := r.container == nil && (r.monitor == nil || r.monitor.System)
	bad := func(at time.Time, text string) {
		r.add(item{in: abnormal, rank: 2, at: at, source: source, text: r.today(at, text)})
	}
	if m.Status == "down" || m.Status == "off" {
		text := "it does not answer"
		if m.Status == "off" {
			text = "it is switched off"
		}
		if m.Status == "off" && alone {
			r.add(item{in: about, drop: signal, at: m.StatusSince, source: source, text: text})
		} else {
			bad(m.StatusSince, text+r.away(m.StatusSince))
		}
		if !m.Local {
			r.miss("everything inside "+m.Name, fmt.Errorf("the machine does not answer since %s", m.StatusSince.Local().Format(stamp)))
			return
		}
	} else {
		r.add(item{in: working, drop: healthy, text: "machine " + m.Name + ": " + m.Status})
	}
	if m.UptimeSeconds != nil {
		up := time.Duration(*m.UptimeSeconds) * time.Second
		if at := r.now.Add(-up); up < 24*time.Hour || r.t0.Sub(at).Abs() < recent {
			r.add(item{in: changes, drop: useful, at: at, source: source, text: "the machine started" + r.away(at)})
		}
	}
	if p := m.Mem.Pct; p != nil {
		if *p >= 95 {
			bad(time.Time{}, fmt.Sprintf("%.0f %% of its memory is in use", *p))
		} else {
			r.add(item{in: working, drop: healthy, text: fmt.Sprintf("memory at %.0f %%", *p)})
		}
	}
	together(
		func() { r.space(bad) },
		func() {
			if r.failing || r.past || alone {
				r.readLogs(m.ID, "the kernel of "+m.Name, fmt.Sprintf("/machines/%d/logs?kernel=1", m.ID), 2)
			}
		},
		func() {
			if alone {
				r.failedUnits()
			}
		})
	if alone {
		r.heaviest()
		for _, c := range r.containers {
			if c.MachineID != m.ID || !broken(c) {
				continue
			}
			if c.State == "exited" && c.ExitCode == 143 { // it obeyed whoever asked it to stop
				r.add(item{in: depends, drop: useful, source: source, text: "container " + c.Name + ": " + state(c)})
				continue
			}
			bad(time.Time{}, "container "+c.Name+": "+state(c))
		}
	}
}

func (r *run) space(bad func(time.Time, string)) {
	for _, m := range r.mounts {
		r.mounted(m)
	}
	var room []string
	closed := 0
	for _, f := range r.disks() {
		switch {
		case f.State == "timeout":
			bad(time.Time{}, "the disk at "+f.Mount+" does not answer")
		case f.State == "error" && strings.Contains(f.Error, "permission denied"):
			// Nothing wrong with the disk: the agent may not look there.
			closed++
			continue
		case f.State == "error":
			bad(time.Time{}, "the disk at "+f.Mount+" gives an error: "+f.Error)
		case f.State != "ok" || f.ReadOnly:
			continue
		case f.TotalBytes > 0 && (f.UsedBytes*100 >= f.TotalBytes*99 || f.UsedBytes*100 >= f.TotalBytes*95 && f.FreeBytes < 10<<30):
			bad(time.Time{}, fmt.Sprintf("the disk at %s is full: %s free of %s", f.Mount, size(f.FreeBytes), size(f.TotalBytes)))
		case f.Inodes > 0 && f.InodesUsed*100 >= f.Inodes*95:
			bad(time.Time{}, fmt.Sprintf("the disk at %s has no room for more files: %d of %d inodes used", f.Mount, f.InodesUsed, f.Inodes))
		default:
			room = append(room, f.Mount)
		}
	}
	if closed > 0 {
		r.miss(fmt.Sprintf("%d mounts of %s", closed, r.machine.Name), errors.New("its agent has no permission to look there"))
	}
	if n := len(room); n > 0 {
		text := "room in the disk at " + strings.Join(top(room, 3), ", ")
		if n > 3 {
			text += fmt.Sprintf(" and %d more", n-3)
		}
		r.add(item{in: working, drop: healthy, text: text})
	}
}

// heaviest: who uses the memory or the processor when a machine runs out.
func (r *run) heaviest() {
	if r.monitor == nil || r.monitor.Type != "threshold" {
		return
	}
	cpu := strings.HasPrefix(r.monitor.Metric, "cpu") || r.monitor.Metric == "load"
	if !cpu && r.monitor.Metric != "mem" && r.monitor.Metric != "swap" {
		return
	}
	use := func(c fleet.ContainerView) float64 {
		switch {
		case cpu && c.CPUPct != nil:
			return *c.CPUPct
		case !cpu && c.MemBytes != nil:
			return float64(*c.MemBytes)
		}
		return 0
	}
	cs := slices.DeleteFunc(slices.Clone(r.containers), func(c fleet.ContainerView) bool { return c.MachineID != r.machine.ID || use(c) == 0 })
	slices.SortFunc(cs, func(a, b fleet.ContainerView) int { return cmp.Compare(use(b), use(a)) })
	var out []string
	for _, c := range top(cs, 4) {
		if cpu {
			out = append(out, fmt.Sprintf("%s %.0f %%", c.Name, use(c)))
		} else {
			out = append(out, c.Name+" "+size(uint64(use(c))))
		}
	}
	if len(out) > 0 {
		r.add(item{in: about, drop: useful, source: "machine " + r.machine.Name, text: "the containers that use the most now: " + strings.Join(out, ", ")})
	}
}

func (r *run) failedUnits() {
	id := r.machine.ID
	var us agentproto.LookUnits
	if !r.get(id, "systemd units of "+r.machine.Name, fmt.Sprintf("/machines/%d/systemd?state=failed", id), &us) {
		return
	}
	if us.Truncated {
		r.miss("systemd units of "+r.machine.Name, errCut)
	}
	var logs []func()
	for i, u := range us.Units {
		if i < 4 {
			r.add(item{in: abnormal, rank: 1, source: "systemd of " + r.machine.Name, text: u.Name + " has failed (" + u.Description + ")"})
		}
		if i < 2 {
			logs = append(logs, func() { r.unitLog(id, u.Name) })
		}
	}
	if len(us.Units) > 4 {
		r.add(item{in: abnormal, rank: 1, source: "systemd of " + r.machine.Name, text: fmt.Sprintf("and %d more failed units", len(us.Units)-4)})
	}
	together(logs...)
}

func (r *run) unitLog(machine int64, unit string) {
	r.readLogs(machine, unit, fmt.Sprintf("/machines/%d/logs?unit=%s", machine, url.QueryEscape(unit)), 3)
}

// unitOrJob reads the task or the systemd service behind a monitor.
func (r *run) unitOrJob() {
	m := r.monitor
	if m.Type == "job" {
		r.job(m.Target)
		return
	}
	if m.ServiceID == nil {
		return
	}
	var ss []struct {
		ID                int64
		Source, SourceRef string
	}
	if !r.get(0, "services", "/services?archived=1", &ss) {
		return
	}
	for _, s := range ss {
		if s.ID != *m.ServiceID || s.Source != "systemd" || s.SourceRef == "" {
			continue
		}
		var ms []fleet.Machine
		if !r.get(0, "machines", "/machines", &ms) {
			return
		}
		for _, h := range ms {
			if h.Local {
				r.unit(h.ID, s.SourceRef)
			}
		}
	}
}

func (r *run) unit(machine int64, name string) {
	together(
		func() {
			var u agentproto.LookUnit
			if !r.get(machine, name, fmt.Sprintf("/machines/%d/systemd/%s", machine, escape(name)), &u) {
				return
			}
			now := u.Active + " (" + u.Sub + ")"
			if u.Active == "active" {
				r.add(item{in: working, drop: healthy, text: name + ": " + now})
			} else {
				r.add(item{in: abnormal, source: name, text: fmt.Sprintf("%s, result %s, exit status %s, restarts %s", now, u.Properties["Result"], u.Properties["ExecMainStatus"], u.Properties["NRestarts"])})
			}
			for _, l := range u.Links {
				if l.Active == "failed" && l.Relation != "RequiredBy" && l.Relation != "WantedBy" {
					r.dependency(l.Name, l.Relation, "failed", time.Time{}, wrong)
				}
			}
			for _, f := range u.Files {
				r.modified([]agentproto.LookFile{f})
			}
		},
		func() { r.unitLog(machine, name) })
}

func (r *run) job(id string) {
	var j struct {
		Title, MachineName string
		Last, LastOK       *agentproto.JobRun
	}
	if !r.get(0, "task", "/jobs/"+escape(id), &j) || j.Last == nil {
		return
	}
	source := "task “" + j.Title + "” of " + j.MachineName
	at := time.UnixMilli(cmp.Or(j.Last.End, j.Last.Start))
	if j.Last.Result == "failed" || j.Last.Result == "warning" {
		r.add(item{in: abnormal, at: at, source: source, text: "its last run ended as " + j.Last.Result + ": " + j.Last.Message})
	} else {
		r.add(item{in: about, drop: signal, at: at, source: source, text: "its last run: " + j.Last.Result})
	}
	if j.LastOK != nil {
		r.add(item{in: about, drop: useful, at: time.UnixMilli(j.LastOK.Start), source: source, text: "the last run that went well"})
	}
	if !r.failing || r.offline() {
		return
	}
	var out struct{ Lines []agentproto.LookLine }
	machine := int64(0)
	if r.machine != nil {
		machine = r.machine.ID
	}
	if !r.get(machine, "log of "+source, "/jobs/"+escape(id)+"/logs?lines=100", &out) {
		return
	}
	key, weak, rest := pick(out.Lines, at, false)
	for _, l := range append(top(key, 4), append(top(weak, 3), top(rest, 3)...)...) {
		r.add(item{in: logs, drop: useful, at: l.at, source: source, text: l.String()})
	}
}
