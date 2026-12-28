package housereview

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
)

const (
	manyLines = 3 // times an error must show in a day
	readLines = 500
	maxErrors = 3 // findings of one log that nobody has said they know
	// maxCompared are the errors of one log looked for in the week before.
	maxCompared = 10
	maxProof    = 400
	maxPattern  = 1000
	minProbe    = 10
)

// LogReader searches a log: a container's ("machine:name") when container is
// not empty, else the machine's journal.
type LogReader func(ctx context.Context, machine int64, container string, q agentproto.LookLogsArgs) (agentproto.LookLogs, error)

var (
	// varying is what changes from one line to the next of the same error.
	varying   = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f-]{27}\b|\b(0x)?[0-9a-f]*[0-9][0-9a-f]{7,}\b|[0-9]+`)
	saysError = regexp.MustCompile(`(?i)error|fatal|panic|fail|critical`)
	// notError are lines that say the word and are fine.
	notError = regexp.MustCompile(`(?i)\b(0|no|without) errors?\b|errors?["']?\s*[:=]\s*(\[\]|["']?(0\b|null|nil|<nil>|none|false|["',}]|$))|level["']?\s*[:=]\s*["']?(info|debug|trace)|[\[| ](info|debug|trace)[\]| :]|^info: .*" [1-4][0-9][0-9]\b`)
	// loginSession is the unit of whoever ran the command, another one each time.
	loginSession = regexp.MustCompile(`^session-\w+\.scope$`)
)

// pattern is an error without what varies, which tells it from the others, and
// probe the fixed part of it that finds it again in the log: the longest of
// those that say it is an error, because the rest of a JSON line is the same in
// all of them.
func pattern(line string) (pat, probe string) {
	pat = varying.ReplaceAllString(strings.ToLower(line), "#")
	if r := []rune(pat); len(r) > maxPattern {
		pat = string(r[:maxPattern])
	}
	longest := ""
	for _, s := range varying.Split(line, -1) {
		s = strings.TrimSpace(s)
		if len(s) > len(longest) {
			longest = s
		}
		if len(s) >= minProbe && len(s) > len(probe) && saysError.MatchString(s) {
			probe = s
		}
	}
	if probe == "" {
		probe = longest
	}
	if r := []rune(probe); len(r) > agentproto.MaxLookText {
		probe = string(r[:agentproto.MaxLookText])
	}
	return pat, probe
}

type repeated struct {
	line, pattern, probe string
	n                    int
	last                 int64
}

// repeats are the errors that show many times, the most frequent first.
func repeats(lines []agentproto.LookLine) []repeated {
	seen := map[string]*repeated{}
	for _, l := range lines {
		pat, probe := pattern(l.Line)
		if len(probe) < minProbe {
			continue // too little to look for
		}
		if seen[pat] == nil {
			seen[pat] = &repeated{pattern: pat, probe: probe}
		}
		seen[pat].line, seen[pat].last = l.Line, l.T
		seen[pat].n++
	}
	var out []repeated
	for _, r := range seen {
		if r.n >= manyLines {
			out = append(out, *r)
		}
	}
	slices.SortFunc(out, func(a, b repeated) int {
		return cmp.Or(cmp.Compare(b.n, a.n), strings.Compare(a.line, b.line))
	})
	return out
}

// reader searches one container's or unit's log.
type reader func(agentproto.LookLogsArgs) (agentproto.LookLogs, error)

// same are the lines of one error: those with its whole pattern, because its
// probe may be in many others. cut says that the search did not reach the whole
// log, so that no line does not mean that there is none.
func same(read reader, own ownLine, q agentproto.LookLogsArgs, kind, pat, probe string) (lines []agentproto.LookLine, cut bool, err error) {
	q.Text, q.Lines = probe, readLines
	l, err := read(q)
	if err != nil {
		return nil, false, err
	}
	for _, x := range l.Lines {
		if p, _ := pattern(x.Line); p == pat && !(kind == LogErrors && notError.MatchString(x.Line)) && !own(x.Line) {
			lines = append(lines, x)
		}
	}
	return lines, l.Truncated, nil
}

// Why something of a log is not known.
const (
	logUnread  = "Its log could not be read: %s"
	logCut     = "Its log is too long to look through whole"
	logBegins  = "Its log starts less than a day ago, so there is nothing to compare its errors with"
	logGaveUp  = "Its machine stopped answering about logs"
	logCrowded = "Its log has more repeated errors than Farranest compares"
	noJournal  = "Its journal is only read through its agent"
	journalOff = "Its journal could not be read: %s"
	journalCut = "Its journal has more errors than Farranest reads"
)

func lookWhy(state string) string {
	switch state {
	case "old":
		return oldAgent
	case "disabled":
		return logsOff
	}
	return silent
}

// logs finds the errors of the last day that were not there the week before,
// in the logs of a machine's containers and in its journal, and looks again for
// those an earlier review found.
func (s *Service) logs(ctx context.Context, v *view, m fleet.Machine) (out []reading) {
	since := v.Now.Add(-day)
	was := map[string][]Finding{} // by resource
	for _, f := range v.open {
		if f.Pattern != "" && f.MachineID == m.ID {
			was[f.Resource] = append(was[f.Resource], f)
		}
	}
	if m.Look == "unsupported" {
		return nil // the agent for Windows never reads logs: nothing to miss
	}
	ready := m.Look == "ready"
	if !ready {
		why := lookWhy(m.Look)
		if m.Local {
			why = noJournal
		}
		out = append(out, unknown(Candidate{Kind: LogErrors, MachineID: m.ID, Name: m.Name}, why))
		if !m.Local {
			return out // what was open is answered by absent
		}
	}
	failed := 0
	for _, c := range v.Containers {
		if c.MachineID != m.ID || !runs(c) {
			continue
		}
		base := of(LogErrors, c)
		base.Title = fmt.Sprintf("New errors in the log of %s", c.Name)
		if why := map[bool]string{true: alerted}[v.alert(base)]; why != "" || failed >= 3 || ctx.Err() != nil {
			why = cmp.Or(why, logGaveUp) // don't wait for each one
			out = append(out, unknown(base, why))
			for _, f := range was[base.Resource] {
				out = append(out, unknown(again(base, f), why))
			}
			continue
		}
		read := func(q agentproto.LookLogsArgs) (agentproto.LookLogs, error) { return s.Logs(ctx, m.ID, c.ID, q) }
		own := s.ownLines(ctx, c, read)
		lines, cut, err := errorLines(read, own, since)
		if err != nil {
			failed++
			why := fmt.Sprintf(logUnread, clip(err.Error(), 200))
			out = append(out, unknown(base, why))
			for _, f := range was[base.Resource] {
				out = append(out, unknown(again(base, f), why))
			}
			continue
		}
		failed = 0
		if cut {
			out = append(out, unknown(base, logCut))
		}
		log := source{base: base, read: read, own: own, was: was[base.Resource], since: since, begun: func() (bool, error) {
			l, err := read(agentproto.LookLogsArgs{Since: since.Add(-7 * day).UnixMilli(), Until: since.UnixMilli(), Lines: 1})
			return len(l.Lines) > 0, err
		}}
		out = append(out, log.look(lines)...)
	}
	if !ready {
		return out
	}
	return append(out, s.journal(ctx, m, was, since)...)
}

func (s *Service) journal(ctx context.Context, m fleet.Machine, was map[string][]Finding, since time.Time) (out []reading) {
	unit := func(u string) reader {
		return func(q agentproto.LookLogsArgs) (agentproto.LookLogs, error) {
			q.Source, q.Priority = "system", "err"
			if u != "" {
				q.Source, q.Unit = "unit", u
			}
			return s.Logs(ctx, m.ID, "", q)
		}
	}
	prefix := fmt.Sprintf("unit:%d:", m.ID)
	whole := Candidate{Kind: LogErrors, MachineID: m.ID, Name: m.Name}
	l, err := unit("")(agentproto.LookLogsArgs{Since: since.UnixMilli(), Lines: readLines})
	if err != nil {
		return []reading{unknown(whole, fmt.Sprintf(journalOff, clip(err.Error(), 200)))}
	}
	if l.Truncated {
		out = append(out, unknown(whole, journalCut))
	}
	units := map[string][]agentproto.LookLine{}
	for _, x := range l.Lines {
		if !notError.MatchString(x.Line) {
			u := x.Unit
			if loginSession.MatchString(u) {
				u = "" // the machine's
			}
			units[u] = append(units[u], x)
		}
	}
	for res := range was {
		if u, ok := strings.CutPrefix(res, prefix); ok && units[u] == nil {
			units[u] = []agentproto.LookLine{}
		}
	}
	// The journal is one: what matters is whether it goes back, not the unit.
	begun := sync.OnceValues(func() (bool, error) {
		l, err := s.Logs(ctx, m.ID, "", agentproto.LookLogsArgs{Source: "system", Since: since.Add(-7 * day).UnixMilli(), Until: since.UnixMilli(), Lines: 1})
		return len(l.Lines) > 0, err
	})
	for _, u := range slices.Sorted(maps.Keys(units)) {
		base := Candidate{Kind: LogErrors, Resource: prefix + u, MachineID: m.ID, Name: u, Link: machineLink(m.ID), Unit: u,
			Title: fmt.Sprintf("New errors of %s in the journal of %s", u, m.Name)}
		if u == "" {
			base.Name, base.Title = m.Name, fmt.Sprintf("New errors in the journal of %s", m.Name)
		}
		log := source{base: base, read: unit(u), own: notOwn, was: was[base.Resource], since: since, begun: begun}
		out = append(out, log.look(units[u])...)
	}
	return out
}

// again is an open finding of a log, to look for it once more: its own words on
// what base says today.
func again(base Candidate, f Finding) Candidate {
	base.Kind, base.Pattern, base.Title, base.Level, base.Probe = f.Kind, f.Pattern, f.Title, f.Level, f.Probe
	return base
}

// source is one log to look into. begun says whether it has anything from the
// week before the last day.
type source struct {
	base  Candidate
	read  reader
	own   ownLine
	was   []Finding
	since time.Time
	begun func() (bool, error)
}

func (l source) look(lines []agentproto.LookLine) (out []reading) {
	free, known := maxErrors, map[string]bool{}
	last := -1 // the last finding of this log, which says how many more there are
	for _, f := range l.was {
		known[f.Pattern] = true
		c := again(l.base, f)
		got, cut, err := same(l.read, l.own, agentproto.LookLogsArgs{Since: l.since.UnixMilli()}, f.Kind, f.Pattern, f.Probe)
		switch n := len(got); {
		case err != nil:
			out = append(out, unknown(c, fmt.Sprintf(logUnread, clip(err.Error(), 200))))
		case n > 0:
			c.Detail, c.Proof, c.Last = times(n), clip(got[n-1].Line, maxProof), got[n-1].T
			if f.KnownAt == nil {
				free--
			}
			last = len(out)
			out = append(out, found(c))
		case cut:
			out = append(out, unknown(c, logCut))
		default:
			out = append(out, gone(c))
		}
	}
	many := slices.DeleteFunc(repeats(lines), func(r repeated) bool { return known[r.pattern] })
	if len(many) == 0 {
		return out
	}
	// A log that began today has nothing to compare with: every line would be new.
	if begun, err := l.begun(); err != nil {
		return append(out, unknown(l.base, fmt.Sprintf(logUnread, clip(err.Error(), 200))))
	} else if !begun {
		return append(out, unknown(l.base, logBegins))
	}
	more := max(0, len(many)-maxCompared)
	week := agentproto.LookLogsArgs{Since: l.since.Add(-7 * day).UnixMilli(), Until: l.since.UnixMilli()}
	for _, r := range many[:len(many)-more] {
		before, cut, err := same(l.read, l.own, week, LogErrors, r.pattern, r.probe)
		c := l.base
		c.Pattern, c.Probe, c.Proof, c.Detail, c.Last = r.pattern, r.probe, clip(r.line, maxProof), times(r.n), r.last
		switch {
		case err != nil:
			return append(out, unknown(l.base, fmt.Sprintf(logUnread, clip(err.Error(), 200))))
		case len(before) > 0:
			continue
		case cut:
			out = append(out, unknown(c, logCut))
		case free <= 0:
			more++
		default:
			free--
			last = len(out)
			out = append(out, found(c))
		}
	}
	switch {
	case more > 0 && last >= 0:
		out[last].Detail += fmt.Sprintf(". This log has %d more repeated errors", more)
	case more > 0:
		out = append(out, unknown(l.base, logCrowded))
	}
	return out
}

func errorLines(read reader, own ownLine, since time.Time) (out []agentproto.LookLine, cut bool, err error) {
	for _, word := range []string{"error", "fatal"} {
		l, err := read(agentproto.LookLogsArgs{Since: since.UnixMilli(), Text: word, Lines: readLines})
		if err != nil {
			return nil, false, err
		}
		cut = cut || l.Truncated
		for _, x := range l.Lines {
			if notError.MatchString(x.Line) || word == "fatal" && strings.Contains(strings.ToLower(x.Line), "error") || own(x.Line) {
				continue
			}
			out = append(out, x)
		}
	}
	return out, cut, nil
}

func times(n int) string { return fmt.Sprintf("The same line, %d times in the last day", n) }

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
