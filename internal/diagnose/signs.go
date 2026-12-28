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

// act is what Docker did with a container around the failure, and the time that
// is nearest to it.
type act struct {
	name  string
	at    time.Time
	count int
}

func (a act) String() string {
	if a.count > 1 {
		return fmt.Sprintf("%s ×%d, the nearest at this time", a.name, a.count)
	}
	return a.name
}

const onPurpose = "restarted on purpose"

type why int

const (
	alone  why = iota
	asked      // someone asked Docker for it
	memory     // the kernel killed it for lack of memory
)

// deed is one of Docker's events. Of a death, why it was, and of an oom, memory
// if it explains a death.
type deed struct {
	at         time.Time
	name, code string
	why        why
}

// story reads the events in order and gives each death its reason. The times
// are in whole seconds, so it goes by the order: a request or an oom explains at
// most the first death after it. What explains none is only a fact.
func story(d *agentproto.LookContainer) []deed {
	var ds []deed
	// Where the request and the oom that explain nothing yet are, the death that
	// it has not come back from, and the last start that was asked for.
	ask, oom, down, back := -1, -1, -1, -1
	for _, e := range d.Events {
		name, _, _ := strings.Cut(e.Action, ":")
		if strings.HasPrefix(name, "exec") || strings.HasPrefix(name, "health_status") {
			continue
		}
		at, i := time.UnixMilli(e.At), len(ds)
		within := func(j int, d time.Duration) bool { return j >= 0 && at.Sub(ds[j].at) <= d }
		n := deed{at: at, name: name, code: e.ExitCode}
		switch name {
		case "kill":
			ask = i
		case "stop":
			if down < 0 {
				ask = i
			} else if ds[down].why == alone && within(down, time.Second) {
				ds[down].why = asked // Podman says it after the death, and has no kill
			}
		case "oom":
			if down >= 0 && ds[down].why == alone && ds[down].code == "137" && within(down, time.Second) {
				ds[down].why, n.why = memory, memory
			} else {
				oom = i
			}
		case "die", "died": // the second is Podman's word
			n.name = "die"
			if within(ask, 30*time.Second) {
				n.why = asked
			} else if within(oom, 30*time.Second) && n.code == "137" {
				n.why, ds[oom].why = memory, memory
				oom = -1
			}
			ask, down = -1, i
		case "start":
			if down >= 0 && ds[down].why == asked && within(down, 2*time.Minute) {
				// The rest of the restart is told by its name.
				for j := i - 1; j >= 0 && (j >= down || ds[j].name != "die" && ds[j].name != "start") && within(j, 3*time.Minute); j-- {
					if ds[j].name == "kill" || ds[j].name == "stop" {
						ds[j].name = ""
					}
				}
				ds[down].name, n.name, back = onPurpose, "", i
			}
			ask, oom, down = -1, -1, -1
		case "restart":
			if within(back, 30*time.Second) {
				n.name = ""
			}
		}
		ds = append(ds, n)
	}
	return ds
}

// ending is why a container that is stopped did. Its last death may be older
// than the events.
func ending(d *agentproto.LookContainer, ds []deed) why {
	finished := parse(d.FinishedAt)
	for i := len(ds) - 1; i >= 0; i-- {
		switch ds[i].name {
		case "die", onPurpose:
			if finished.IsZero() || !ds[i].at.Before(finished.Add(-2*time.Second)) {
				return ds[i].why
			}
			return alone
		case "kill":
			if gap := finished.Sub(ds[i].at); gap > -2*time.Second && gap <= 30*time.Second {
				return asked
			}
		}
	}
	return alone
}

// halted is since when a container does not run, or zero if it does or nobody
// can say. Of one in pause Docker only keeps when it stopped the last time.
func halted(d *agentproto.LookContainer) time.Time {
	switch d.State {
	case "running":
		return time.Time{}
	case "paused":
		for _, e := range slices.Backward(d.Events) {
			if e.Action == "pause" {
				return time.UnixMilli(e.At)
			}
		}
		return time.Time{}
	}
	return parse(d.FinishedAt)
}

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
	case s.weight == inner && how == itself:
		return then || r.failing && (s.at.IsZero() || r.during(s.at))
	case s.weight == inner:
		return then || r.failing && r.close(s.at)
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
	if c.d == nil {
		now += ", as its machine last reported"
	}
	in := depends
	if how == sameProject {
		in = project
	}
	suspect, stopped := false, time.Time{}
	if c.d != nil && c.State != "running" {
		stopped = halted(c.d)
	}
	var all []string
	for _, s := range bad {
		is := r.suspect(how, s)
		suspect = suspect || is
		switch {
		case c.d == nil: // all it says is the state
		case is && how == onMachine:
			all = append(all, s.text)
		case is:
			r.bad(rank, s.at, "container "+c.ID, s.text)
		case s.weight != over:
			r.add(item{in: in, drop: useful, at: s.at, source: "container " + c.ID, text: s.text})
		}
	}
	if all != nil { // one line for each, so that they all fit
		r.bad(rank, stopped, "container "+c.ID, strings.Join(all, "; "))
	}
	var did []string
	last := time.Time{}
	for _, a := range acts {
		if r.close(a.at) {
			did, last = append(did, a.String()), a.at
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
	case all != nil:
	case suspect && !running:
		r.bad(rank, stopped, source, now+r.away(stopped))
	case running && c.d != nil && len(bad) == 0 && did == nil:
		r.add(item{in: working, drop: healthy, text: how + ": container " + c.ID + ": " + state(c.ContainerView)})
	default:
		r.add(item{in: in, drop: useful, at: stopped, source: source, text: now})
	}
	return suspect || !running && how != sameProject && !r.past
}

// since is from when Docker's events of a container are known, or zero when
// nobody can say: Docker keeps the last 256 of the whole machine, and the agent
// sends those of the last day.
func (r *run) since(d *agentproto.LookContainer) time.Time {
	var known time.Time
	if d.EventsSince > 0 {
		known = time.UnixMilli(d.EventsSince)
		if day := r.now.Add(-24 * time.Hour); known.Before(day) {
			known = day
		}
	}
	if len(d.Events) >= 200 { // the most that the agent sends
		known = time.UnixMilli(d.Events[0].At)
	}
	return known
}

// missing says which events of the time of the failure are not known.
func (r *run) missing(c seen) {
	what := "events of container " + c.ID
	known, day := r.since(c.d), r.now.Add(-24*time.Hour)
	switch {
	case c.d.Note != "":
		r.miss(what, errors.New(c.d.Note))
	case known.IsZero() && r.dated && r.t0.Before(day):
		r.miss(what+" before "+day.Local().Format(stamp), errors.New("the agent reads only those of the last day, and some of them may be missing"))
	case known.IsZero() && r.dated:
		r.miss(what, errors.New("Docker keeps few, and it is not known since when: some may be missing"))
	case known.After(r.t0.Add(-recent)):
		r.miss(what+" before "+known.Local().Format(stamp), errors.New("only the latest ones can be read"))
	}
}

func restarted(n int) string {
	return fmt.Sprintf("; Docker has restarted it %d times since it was last started by hand or Docker started", n)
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

	ds := story(d)
	did := map[string]*act{}
	deaths, codes := 0, map[string]bool{}
	var first, died, killed, hurt time.Time
	for _, e := range ds {
		if e.name == "oom" && e.why != memory {
			hurt = e.at
		}
		if e.name == "" || !r.during(e.at) {
			continue
		}
		name := e.name
		if name == "die" {
			name += "d with exit code " + e.code
			if e.why != asked {
				if deaths++; deaths == 1 {
					first = e.at
				}
				died, codes[e.code] = e.at, true
			}
			if e.why == memory {
				killed = e.at
			}
		}
		if did[name] == nil {
			did[name] = &act{name: name, at: e.at}
		}
		a := did[name]
		if a.count++; e.at.Sub(r.t0).Abs() <= a.at.Sub(r.t0).Abs() {
			a.at = e.at
		}
	}
	for _, a := range did {
		acts = append(acts, *a)
	}
	slices.SortFunc(acts, func(a, b act) int { return cmp.Or(a.at.Compare(b.at), strings.Compare(a.name, b.name)) })

	limit := ""
	if d.MemoryLimit > 0 {
		limit = "; its memory limit is " + size(uint64(d.MemoryLimit))
	}
	finished := halted(d)
	stopped := d.State == "exited" || d.State == "dead" || d.State == "created" || d.State == "stopped"
	keeps := d.Restart == "always" || d.Restart == "unless-stopped"
	loops := deaths >= 3 || r.failing && deaths >= 2
	now, end := ails, alone
	if stopped {
		now, end = over, ending(d, ds)
	}
	// Docker marks the container also when the kernel kills only a process
	// inside it, and the mark stays until it starts again.
	marked := d.OOMKilled
	if marked && hurt.IsZero() && end == alone && d.ExitCode == 137 && (stopped || d.State == "restarting") {
		end = memory
	}
	if end == memory {
		killed = finished
	}
	switch {
	case hurt.After(killed):
		put(inner, hurt, "the kernel killed a process inside it for lack of memory"+limit)
	case marked && killed.IsZero():
		put(inner, time.Time{}, "the kernel killed a process inside it for lack of memory, and it is not known when"+limit)
	}
	if !killed.IsZero() {
		w := ails
		if end == memory {
			w = now
		}
		put(w, killed, "killed for lack of memory"+limit)
	}
	switch {
	case end == memory || !killed.IsZero() && !stopped:
	case loops && codes["137"] && len(codes) == 1:
		put(now, died, "killed again and again (exit code 137) without anyone asking Docker for it: what a lack of memory looks like"+limit)
	case d.State == "created" && d.ExitCode != 0:
		put(now, finished, fmt.Sprintf("it was created and could not start, exit code %d", d.ExitCode))
	case stopped && d.ExitCode == 137:
		text := "stopped, killed from outside (exit code 137)"
		if !marked && hurt.IsZero() {
			text += "; Docker records no lack of memory"
		}
		put(now, finished, text+r.away(finished))
	case stopped && (d.ExitCode != 0 || keeps || end == asked):
		put(now, finished, fmt.Sprintf("%s with exit code %d%s", d.State, d.ExitCode, r.away(finished)))
	case d.State == "restarting":
		put(now, finished, fmt.Sprintf("%s, last exit code %d", d.State, d.ExitCode))
	case d.State == "paused":
		put(now, finished, "paused"+r.away(finished))
	}
	if stopped && len(bad) > 0 {
		bad[len(bad)-1].asked = d.ExitCode == 143 || end == asked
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
