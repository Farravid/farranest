package diagnose

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
)

// seen is a container, with its detail if it could be read.
type seen struct {
	fleet.ContainerView
	d *agentproto.LookContainer
}

func (r *run) look(c fleet.ContainerView) seen {
	var d agentproto.LookContainer
	if r.offline() || !r.get(c.MachineID, "container "+c.ID, "/containers/"+escape(c.ID)+"/detail", &d) {
		return seen{ContainerView: c}
	}
	f := fresh(c, d)
	f.RestartCount = d.RestartCount
	return seen{f, &d}
}

type weight int

const (
	ails  weight = iota // it fails, or did again and again
	over                // it is not running
	inner               // something inside it failed, and it went on
)

// sign is something wrong with a container, whoever's it is.
type sign struct {
	weight weight
	at     time.Time
	text   string
	asked  bool // someone asked for it
}

// act is what Docker did with a container around the failure.
type act struct {
	name  string
	last  time.Time
	count int
}

func (a act) String() string {
	if a.count > 1 {
		return fmt.Sprintf("%s ×%d, the last at this time", a.name, a.count)
	}
	return a.name
}

const onPurpose = "restarted on purpose"

// How a container has to do with the subject, when it is not one of the kinds
// of the map.
const (
	itself      = ""
	sameProject = "same project"
	onMachine   = "on the machine"
)

// during: it happened from an hour before the failure until its end.
func (r *run) during(t time.Time) bool {
	return !t.IsZero() && !t.Before(r.t0.Add(-recent)) && !t.After(r.end)
}

// suspect says whether a sign may be the cause, by whose it is and when it was.
func (r *run) suspect(how string, s sign) bool {
	then := r.past && r.during(s.at)
	needed := how != sameProject && how != onMachine
	switch {
	case s.weight == inner:
		return then || r.failing && (how == itself || r.close(s.at))
	case how == itself:
		return true
	case s.weight == ails:
		return then || r.failing || how != sameProject && !r.past
	case how == onMachine && !r.dated:
		return !s.asked && (s.at.IsZero() || r.now.Sub(s.at) < 24*time.Hour)
	}
	// One beside the subject is no suspect because it is stopped, but because
	// it stopped when this broke.
	return needed && !r.past || r.close(s.at)
}

// beside puts in the report a container that is not the subject, and says
// whether its log is worth a look.
func (r *run) beside(how string, c seen) bool {
	bad, acts := r.signs(c)
	source, rank, now := "container "+c.ID, 1, how+": "+state(c.ContainerView)
	if how == onMachine {
		source, rank, now = "machine "+r.machine.Name, 2, "container "+c.Name+": "+state(c.ContainerView)
	}
	suspect, stopped := false, time.Time{}
	if c.d != nil && c.State != "running" {
		stopped = parse(c.d.FinishedAt)
	}
	for _, s := range bad {
		is := r.suspect(how, s)
		suspect = suspect || is
		switch {
		case c.d == nil: // all it says is the state
		case is:
			r.bad(rank, s.at, "container "+c.ID, s.text)
		case s.weight != over:
			r.add(item{in: depends, drop: useful, at: s.at, source: "container " + c.ID, text: s.text})
		}
	}
	var did []string
	last := time.Time{}
	for _, a := range acts {
		if r.close(a.last) {
			did, last = append(did, a.String()), a.last
		}
	}
	if at := parse(val(c.StartedAt)); did == nil && c.d != nil && r.close(at) {
		did, last = []string{"started"}, at
	}
	if did != nil {
		drop := useful
		if how == sameProject {
			drop = aside
		}
		r.add(item{in: changes, drop: drop, at: last, source: "Docker, " + c.Name, text: strings.Join(did, "; ") + r.away(last)})
	}
	running := c.State == "running" && !unhealthy(c.ContainerView)
	switch {
	case suspect && !running:
		r.bad(rank, stopped, source, now+r.away(stopped))
	case running && len(bad) == 0 && did == nil:
		r.add(item{in: working, drop: healthy, text: source + ": " + state(c.ContainerView)})
	default:
		r.add(item{in: depends, drop: useful, at: stopped, source: source, text: now})
	}
	return suspect || !running && how != sameProject && !r.past
}

// since is from when Docker's events of a container are known, or zero when
// nobody can say: Docker keeps the last 256 of the whole machine.
func (r *run) since(d *agentproto.LookContainer) time.Time {
	var known time.Time
	if d.EventsSince > 0 {
		known = time.UnixMilli(d.EventsSince)
	}
	if len(d.Events) >= 200 { // the most that the agent sends
		known = time.UnixMilli(d.Events[0].At)
	}
	return known
}

// missing says which events of the time of the failure are not known.
func (r *run) missing(c seen) {
	what := "events of container " + c.ID
	day := r.now.Add(-24 * time.Hour)
	known := r.since(c.d)
	switch {
	case c.d.Note != "":
		r.miss(what, errors.New(c.d.Note))
	case !r.dated:
	case r.t0.Before(day):
		r.miss(what+" before "+day.Local().Format(stamp), errors.New("only those of the last day can be read"))
	case known.IsZero():
		r.miss(what, errors.New("Docker keeps few, and it is not known since when: some may be missing"))
	case known.After(r.t0.Add(-recent)):
		r.miss(what+" before "+known.Local().Format(stamp), errors.New("only the latest ones can be read"))
	}
}

func restarted(n int) string {
	return fmt.Sprintf("; Docker has restarted it %d times since it was last started by hand", n)
}

// signs are what is wrong with a container, and what Docker did with it, by its
// state and its events around the failure. It does not say if that matters.
func (r *run) signs(c seen) (bad []sign, acts []act) {
	d := c.d
	if d == nil {
		if broken(c.ContainerView) {
			s := sign{text: state(c.ContainerView) + ", as its machine last reported", asked: c.ExitCode == 143}
			if c.State == "exited" || c.State == "dead" || c.State == "created" {
				s.weight = over
			}
			bad = append(bad, s)
		}
		return bad, nil
	}
	put := func(w weight, at time.Time, text string) { bad = append(bad, sign{weight: w, at: at, text: text}) }

	times := map[string][]time.Time{}
	for _, e := range d.Events {
		name, _, _ := strings.Cut(e.Action, ":")
		switch name {
		case "stop":
			name = "kill"
		case "died": // Podman's word
			name = "die"
		}
		times[name] = append(times[name], time.UnixMilli(e.At))
	}
	near := func(name string, at time.Time, before, after time.Duration) bool {
		return slices.ContainsFunc(times[name], func(t time.Time) bool { return !t.Before(at.Add(-before)) && !t.After(at.Add(after)) })
	}
	asked := func(death time.Time) bool { return near("kill", death, 30*time.Second, 30*time.Second) }
	for _, at := range times["die"] {
		if asked(at) && near("start", at, 0, 2*time.Minute) {
			times[onPurpose] = append(times[onPurpose], at)
		}
	}

	did := map[string]*act{}
	do := func(name string, at time.Time) {
		if did[name] == nil {
			did[name] = &act{name: name}
		}
		did[name].last = at
		did[name].count++
	}
	deaths, codes := 0, map[string]bool{}
	var first, died, killed, hurt time.Time
	lack := false
	for _, at := range times[onPurpose] {
		if r.during(at) {
			do(onPurpose, at)
		}
	}
	for _, e := range d.Events {
		at := time.UnixMilli(e.At)
		name, _, _ := strings.Cut(e.Action, ":")
		if !r.during(at) || strings.HasPrefix(name, "exec") || strings.HasPrefix(name, "health_status") {
			continue
		}
		part := near(onPurpose, at, 2*time.Minute, 30*time.Second)
		switch name {
		case "die", "died":
			if part = part && asked(at); !asked(at) {
				if deaths++; deaths == 1 {
					first = at
				}
				died, codes[e.ExitCode] = at, true
			}
			name = "died with exit code " + e.ExitCode
		case "oom":
			part = false
			if near("die", at, time.Second, 30*time.Second) {
				killed, lack = at, true
			} else {
				hurt = at
			}
		case "kill", "stop", "start", "restart":
		default:
			part = false
		}
		if !part {
			do(name, at)
		}
	}
	for _, a := range did {
		acts = append(acts, *a)
	}
	slices.SortFunc(acts, func(a, b act) int { return cmp.Or(a.last.Compare(b.last), strings.Compare(a.name, b.name)) })

	limit := ""
	if d.MemoryLimit > 0 {
		limit = "; its memory limit is " + size(uint64(d.MemoryLimit))
	}
	finished := parse(d.FinishedAt)
	stopped := d.State == "exited" || d.State == "dead" || d.State == "created" || d.State == "stopped"
	keeps := d.Restart == "always" || d.Restart == "unless-stopped"
	loops := deaths >= 3 || r.failing && deaths >= 2
	now := ails
	if stopped {
		now = over
	}
	// Docker marks the container also when the kernel kills only a process
	// inside it, and the mark stays until it starts again.
	alive := d.State == "running" || d.ExitCode != 137
	switch {
	case lack:
	case d.OOMKilled && !alive:
		killed, lack = finished, true
	case d.OOMKilled && codes["137"]:
		killed, lack = died, true
	case !hurt.IsZero():
		put(inner, hurt, "the kernel killed a process inside it for lack of memory, and the container went on"+limit)
	case d.OOMKilled:
		put(inner, time.Time{}, "the kernel killed a process inside it for lack of memory, and it is not known when"+limit)
	}
	switch {
	case lack:
		put(now, killed, "killed for lack of memory"+limit)
	case loops && codes["137"] && len(codes) == 1:
		put(now, died, "killed again and again (exit code 137) without anyone asking Docker for it: what a lack of memory looks like"+limit)
	case d.State == "created" && d.ExitCode != 0:
		put(now, finished, fmt.Sprintf("it was created and could not start, exit code %d", d.ExitCode))
	case stopped && d.ExitCode == 137:
		put(now, finished, "stopped, killed from outside (exit code 137); Docker records no lack of memory"+r.away(finished))
	case stopped && (d.ExitCode != 0 || keeps || asked(finished)):
		put(now, finished, fmt.Sprintf("%s with exit code %d%s", d.State, d.ExitCode, r.away(finished)))
	case d.State == "restarting" || d.State == "paused":
		put(now, finished, fmt.Sprintf("%s, last exit code %d", d.State, d.ExitCode))
	}
	if stopped && len(bad) > 0 {
		bad[len(bad)-1].asked = d.ExitCode == 143 || asked(finished)
	}
	if loops {
		from, more := r.t0.Add(-recent), ""
		if known := r.since(d); known.IsZero() || known.After(from) {
			from, more = cmp.Or(known, first), ", and there may be more: Docker keeps few events"
		}
		window := "since " + from.Local().Format(stamp)
		if r.past {
			window = "between " + from.Local().Format(stamp) + " and " + r.end.Local().Format(stamp)
		}
		if d.RestartCount > deaths {
			more += restarted(d.RestartCount)
		}
		put(ails, died, fmt.Sprintf("it died %d times %s%s; restart policy %s", deaths, window, more, cmp.Or(d.Restart, "no")))
	} else if started := parse(d.StartedAt); r.failing && r.dated && d.RestartCount >= 2 && started.After(r.t0.Add(-recent)) {
		// Between two deaths of a loop it runs, and their events may be gone.
		put(ails, started, "it started again then"+r.away(started)+restarted(d.RestartCount))
	}
	if d.Error != "" {
		put(now, finished, "Docker: "+d.Error)
	}
	if h := d.Health; h != nil && h.Status == "unhealthy" {
		text, at := fmt.Sprintf("its health check fails %d times in a row", h.Failing), time.Time{}
		if n := len(h.Checks); n > 0 {
			text, at = text+": "+h.Checks[n-1].Output, parse(h.Checks[n-1].At)
		}
		put(ails, at, text)
	}
	if c.MemBytes != nil && c.MemLimitBytes != nil && *c.MemLimitBytes > 0 && *c.MemBytes*100 >= *c.MemLimitBytes*95 {
		put(ails, time.Time{}, "it uses "+size(*c.MemBytes)+" of the "+size(*c.MemLimitBytes)+" of memory it may use")
	}
	return bad, acts
}
