package diagnose

import (
	"cmp"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

const maxGroups = 5 // of the errors and warnings of a day

// What a line calls itself. A line that says it is only information, or that
// counts no errors, is not one.
var (
	errorLine = regexp.MustCompile(`(?i)\w*errors?\b|\berr\b`)
	warnLine  = regexp.MustCompile(`(?i)\bwarn(ing)?s?\b`)
	calmLine  = regexp.MustCompile(`(?i)\[(info|debug|trace)\]|\blevel["']?\s*[=:]\s*["']?(info|debug|trace)\b`)
	noneOf    = regexp.MustCompile(`(?i)\b(no|0|zero|without( any)?) (errors?|warnings?)\b|\b(errors?|err|warnings?)["']?\s*[:=]\s*(0\b|null\b|none\b|nil\b|false\b|""|''|\[\])`)
)

type group struct {
	text        string // of the last one
	bad         bool   // errors, and not warnings
	times       int
	first, last time.Time
}

// groups counts the errors and warnings by what they say, without their dates
// and numbers: errors first, and of each the most frequent.
func groups(lines []agentproto.LookLine) []*group {
	by := map[string]*group{}
	for _, l := range lines {
		text := clean(l.Line, 4000)
		says := noneOf.ReplaceAllString(text, "")
		bad := errorLine.MatchString(says)
		if calmLine.MatchString(says) || !bad && !warnLine.MatchString(says) {
			continue
		}
		shape, when := digits.ReplaceAllString(changing.ReplaceAllString(text, "#"), "#"), time.UnixMilli(l.T)
		g := by[shape]
		if g == nil {
			g = &group{bad: bad, first: when, last: when}
			by[shape] = g
		}
		g.times++
		if when.Before(g.first) {
			g.first = when
		}
		if !when.Before(g.last) {
			g.last, g.text = when, text
		}
	}
	rank := func(g *group) int {
		if g.bad {
			return 0
		}
		return 1
	}
	return slices.SortedFunc(maps.Values(by), func(a, b *group) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(b.times, a.times), b.last.Compare(a.last), strings.Compare(a.text, b.text))
	})
}

// day tells the errors and warnings of the last 24 hours of a subject that
// works. They are not a cause of anything, but whoever asks how it is wants to
// know them, and the latest lines don't show those of hours ago.
func (r *run) day() {
	if r.log.path == "" || r.failing || r.past || r.offline() {
		return
	}
	// The machine looks for each word, so that an app that writes a lot does
	// not have to send its whole day.
	words := []string{"err", "warn"}
	found, short := make([][]agentproto.LookLine, len(words)), make([]string, len(words))
	var reads []func()
	for i, word := range words {
		reads = append(reads, func() {
			sep := "?"
			if strings.Contains(r.log.path, "?") {
				sep = "&"
			}
			q := url.Values{"since": {r.now.Add(-24 * time.Hour).UTC().Format(time.RFC3339)}, "q": {word}, "lines": {fmt.Sprint(agentproto.MaxLookLines)}}
			var out agentproto.LookLogs
			if !r.get(r.log.machine, "errors and warnings of the last 24 h in the log of "+r.log.source, r.log.path+sep+q.Encode(), &out) {
				return
			}
			found[i] = out.Lines
			if !out.Truncated {
				return
			}
			short[i] = "not the whole 24 h were read, so there may be more"
			if len(out.Lines) >= agentproto.MaxLookLines {
				short[i] += fmt.Sprintf(": only the last %d lines with “%s”, from %s", len(out.Lines), word, time.UnixMilli(out.Lines[0].T).Local().Format(stamp))
			}
			if out.Note != "" {
				short[i] += ". " + out.Note
			}
		})
	}
	together(reads...)
	found[1] = slices.DeleteFunc(found[1], func(l agentproto.LookLine) bool { return strings.Contains(strings.ToLower(l.Line), words[0]) })
	all := groups(slices.Concat(found...))
	for i, g := range top(all, maxGroups) {
		text := "once: "
		if g.times > 1 {
			text = fmt.Sprintf("%d times, the first at %s: ", g.times, g.first.Local().Format(stamp))
		}
		r.add(item{in: lastDay, drop: useful, rank: i, at: g.last, source: r.log.source, text: text + around(g.text, errorOrWarn(g.text))})
	}
	if n := len(all) - maxGroups; n > 0 {
		r.add(item{in: lastDay, drop: useful, rank: maxGroups, source: r.log.source, text: fmt.Sprintf("and %d other messages", n)})
	}
	for _, s := range slices.Compact(short) {
		if s != "" {
			r.add(item{in: lastDay, drop: useful, rank: maxGroups + 1, source: r.log.source, text: s})
		}
	}
}

func errorOrWarn(s string) int {
	for _, re := range []*regexp.Regexp{errorLine, warnLine} {
		if at := re.FindStringIndex(s); at != nil {
			return at[0]
		}
	}
	return 0
}
