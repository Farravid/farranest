package housereview

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
)

const (
	manyLines = 3 // times an error must show in a day
	readLines = 500
	maxErrors = 3 // looked for in the week before
	maxProof  = 400
)

// LogReader searches a log: a container's ("machine:name") when container is
// not empty, else the machine's journal.
type LogReader func(ctx context.Context, machine int64, container string, q agentproto.LookLogsArgs) (agentproto.LookLogs, error)

var (
	// varying is what changes from one line to the next of the same error.
	varying = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f-]{27}\b|\b(0x)?[0-9a-f]*[0-9][0-9a-f]{7,}\b|[0-9]+`)
	// notError are lines that say the word and are fine.
	notError = regexp.MustCompile(`(?i)\b(0|no|without) errors?\b|errors?["']?\s*[:=]\s*(\[\]|["']?(0\b|null|nil|<nil>|none|false|["',}]|$))|level["']?\s*[:=]\s*["']?(info|debug|trace)|[\[| ](info|debug|trace)[\]| :]`)
)

// pattern is an error without what varies, and probe its longest fixed part,
// which finds it again in the log.
func pattern(line string) (pat, probe string) {
	pat = varying.ReplaceAllString(strings.ToLower(line), "#")
	for _, s := range varying.Split(line, -1) {
		if s = strings.TrimSpace(s); len(s) > len(probe) {
			probe = s
		}
	}
	if r := []rune(probe); len(r) > agentproto.MaxLookText {
		probe = string(r[:agentproto.MaxLookText])
	}
	return pat, probe
}

type repeated struct {
	line, probe string
	n           int
}

// repeats are the errors that show many times, the most frequent first.
func repeats(lines []agentproto.LookLine) []repeated {
	seen := map[string]*repeated{}
	for _, l := range lines {
		pat, probe := pattern(l.Line)
		if len(probe) < 10 {
			continue // too little to look for
		}
		if seen[pat] == nil {
			seen[pat] = &repeated{probe: probe}
		}
		seen[pat].line = l.Line
		seen[pat].n++
	}
	var out []repeated
	for _, r := range seen {
		if r.n >= manyLines {
			out = append(out, *r)
		}
	}
	slices.SortFunc(out, func(a, b repeated) int {
		if a.n != b.n {
			return b.n - a.n
		}
		return strings.Compare(a.line, b.line)
	})
	return out[:min(len(out), maxErrors)]
}

// logs finds the errors of the last day that were not there the week before,
// in the logs of a machine's containers and in its journal. What an earlier
// review read there (was) stays while its line keeps showing.
func (s *Service) logs(ctx context.Context, m fleet.Machine, cts []fleet.ContainerView, was []Finding, now time.Time, cs *candidates) {
	since := now.Add(-day)
	container := func(id string) reader {
		return func(q agentproto.LookLogsArgs) ([]agentproto.LookLine, error) {
			l, err := s.Logs(ctx, m.ID, id, q)
			return l.Lines, err
		}
	}
	unit := func(u string) reader {
		return func(q agentproto.LookLogsArgs) ([]agentproto.LookLine, error) {
			q.Source, q.Priority = "system", "err"
			if u != "" {
				q.Source, q.Unit = "unit", u
			}
			l, err := s.Logs(ctx, m.ID, "", q)
			return l.Lines, err
		}
	}
	if m.Look != "ready" && !m.Local {
		for _, f := range was {
			if f.Probe != "" {
				cs.hold(f.Kind + " " + f.Resource)
			}
		}
		return
	}
	// done: what the week's errors are not looked for in.
	done := map[string]bool{}
	running := map[string]bool{}
	for _, c := range cts {
		running[containerKey(c.ID)] = c.State == "running"
	}
	for _, f := range was {
		if f.Probe == "" || cs.held[f.Resource] {
			continue
		}
		read := unit(f.unit())
		if id := f.container(); id != "" {
			if !running[f.Resource] {
				continue
			}
			read = container(id)
		}
		lines, err := read(agentproto.LookLogsArgs{Since: since.UnixMilli(), Text: f.Probe, Lines: readLines})
		if err != nil {
			cs.hold(f.Kind + " " + f.Resource)
			done[f.Resource] = true
			continue
		}
		if n := len(lines); n > 0 {
			done[f.Resource] = done[f.Resource] || f.Kind == LogErrors
			c := Candidate{Kind: f.Kind, Resource: f.Resource, MachineID: m.ID, Name: f.Name, Link: f.Link, Level: f.Level, Title: f.Title,
				Detail: times(n), Proof: clip(lines[n-1].Line, maxProof), Probe: f.Probe, Container: f.container(), Unit: f.unit()}
			for _, x := range cts {
				if x.ID == c.Container && x.MonitorID != nil {
					c.MonitorID = *x.MonitorID
				}
			}
			cs.add(c)
		}
	}
	failed := 0
	for _, c := range cts {
		res := containerKey(c.ID)
		if c.State != "running" || c.Self || cs.held[res] || done[res] {
			continue
		}
		if failed >= 3 || ctx.Err() != nil {
			cs.hold(LogErrors + " " + res) // the machine doesn't answer: don't wait for each one
			continue
		}
		read := container(c.ID)
		lines, err := errorLines(read, since)
		if err != nil {
			failed++
			cs.hold(LogErrors + " " + res)
			continue
		}
		failed = 0
		base := Candidate{Kind: LogErrors, Resource: res, MachineID: m.ID, Name: c.Name, Link: containerLink(c.ID), Container: c.ID,
			Title: fmt.Sprintf("New errors in the log of %s", c.Name)}
		if c.MonitorID != nil {
			base.MonitorID = *c.MonitorID
		}
		newErrors(base, lines, read, since, cs)
	}
	if m.Look != "ready" {
		return
	}
	journal, err := unit("")(agentproto.LookLogsArgs{Since: since.UnixMilli(), Lines: readLines})
	if err != nil {
		return // no finding of the journal is without its probe, looked for above
	}
	units := map[string][]agentproto.LookLine{}
	var order []string
	for _, x := range journal {
		if units[x.Unit] == nil {
			order = append(order, x.Unit)
		}
		units[x.Unit] = append(units[x.Unit], x)
	}
	for _, u := range order {
		base := Candidate{Kind: LogErrors, Resource: fmt.Sprintf("unit:%d:%s", m.ID, u), MachineID: m.ID, Name: u, Link: machineLink(m.ID), Unit: u,
			Title: fmt.Sprintf("New errors of %s in the journal of %s", u, m.Name)}
		if u == "" {
			base.Name, base.Title = m.Name, fmt.Sprintf("New errors in the journal of %s", m.Name)
		}
		if !done[base.Resource] {
			newErrors(base, units[u], unit(u), since, cs)
		}
	}
}

// reader searches one container's or unit's log.
type reader func(agentproto.LookLogsArgs) ([]agentproto.LookLine, error)

func errorLines(read reader, since time.Time) ([]agentproto.LookLine, error) {
	var out []agentproto.LookLine
	for _, word := range []string{"error", "fatal"} {
		l, err := read(agentproto.LookLogsArgs{Since: since.UnixMilli(), Text: word, Lines: readLines})
		if err != nil {
			return nil, err
		}
		for _, x := range l {
			if notError.MatchString(x.Line) || word == "fatal" && strings.Contains(strings.ToLower(x.Line), "error") {
				continue
			}
			out = append(out, x)
		}
	}
	return out, nil
}

func newErrors(c Candidate, lines []agentproto.LookLine, read reader, since time.Time, cs *candidates) {
	many := repeats(lines)
	if len(many) == 0 {
		return
	}
	week := agentproto.LookLogsArgs{Since: since.Add(-7 * day).UnixMilli(), Until: since.UnixMilli(), Lines: 1}
	if c.Container != "" {
		// A log that began today has nothing to compare with: every line would be new.
		if earlier, err := read(week); err != nil || len(earlier) == 0 {
			return
		}
	}
	for _, r := range many {
		week.Text = r.probe
		before, err := read(week)
		if err != nil {
			return
		}
		if len(before) == 0 {
			c.Proof, c.Probe, c.Detail = clip(r.line, maxProof), r.probe, times(r.n)
			cs.add(c)
			return
		}
	}
}

func times(n int) string { return fmt.Sprintf("The same line, %d times in the last day", n) }

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
