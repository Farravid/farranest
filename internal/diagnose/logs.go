package diagnose

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/redact"
)

// telling are the messages that name a cause; vague, the ones that only say
// that something went wrong.
var (
	telling = regexp.MustCompile(`(?i)no space left|disk (quota|full)|quota exceeded|read-only file ?system|input/output error|i/o error|` +
		`out of memory|\boom\b|oom-kill|cannot allocate memory|killed process|heap (space|out)|` +
		`no such host|name or service not known|temporary failure in name|could ?n[o']t resolve|nxdomain|getaddrinfo|` +
		`x509|certificate|tls handshake|` +
		`unauthori[sz]ed|forbidden|permission denied|access denied|authentication failed|invalid (api )?(key|token|credentials)|` +
		`payment required|subscription|rate limit|too many requests|` +
		`connection (refused|reset|timed out)|can(no|')?t connect|could not connect|unreachable|no route to host|broken pipe|` +
		`unmarshal|syntax error|parse error|parsing|invalid (config|value|option|yaml|json)|unknown (field|key|option|directive)|missing (required|config)|` +
		`address already in use|corrupt|database is locked|deadlock|too many (open files|connections)|\bbusy\b|\bstuck\b|\bhung\b|segmentation fault|segfault|` +
		`no such file`)
	vague = regexp.MustCompile(`(?i)\b(fatal|panic|errors?|exception|traceback|fail(ed|ure|s)?|critical|refused|denied|unable|abort(ed)?|killed|timed? ?out|unhealthy|crash(ed)?)\b|\b(40[1-3]|429|50[0-4])\b|\bexit(ed|s)?\b[^0-9]{0,20}\b[1-9][0-9]{0,2}\b`)
	// Of the kernel's log only its own troubles: the rest is noise.
	hardware = regexp.MustCompile(`(?i)out of memory|oom-kill|killed process|i/o error|ext4-fs error|btrfs.*error|xfs.*(error|corrupt)|remounting filesystem read-only|blocked for more than|\bata\d.*(error|fail)|nvme.*(timeout|reset|error)|machine check|hardware error|link is down|segfault`)
	digits   = regexp.MustCompile(`[0-9]+`)
	// What changes in a line that says the same again: its date, its time and
	// long identifiers. A shorter number may be the error itself.
	changing = regexp.MustCompile(`\d{4}[-/]\d{2}[-/]\d{2}|\d{1,2}/[A-Z][a-z]{2}/\d{4}|\d{1,2}:\d{2}:\d{2}([.,]\d+)?|(?i)\b[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}\b|(?i)\b[0-9a-f]{8,}\b`)
)

type logLine struct {
	at    time.Time
	text  string
	count int
	alike int // others left out that only differ in their numbers
}

func (l logLine) String() string {
	s := l.text
	if l.count > 1 {
		s = fmt.Sprintf("(×%d) %s", l.count, s)
	}
	if l.alike > 0 {
		s = fmt.Sprintf("(and %d more with other numbers) %s", l.alike, s)
	}
	return s
}

// pick sorts the lines by how much they tell, and each group with the nearest
// to the failure first. What repeats goes once, as its nearest time.
func pick(lines []agentproto.LookLine, t0 time.Time, kernel bool) (key, weak, rest []logLine) {
	var keys redact.KeyLines
	seen := map[string]*logLine{}
	var all []*logLine
	for _, l := range lines {
		text := clean(keys.Line(l.Line), 4000)
		if text == "" {
			continue
		}
		at, shape := time.UnixMilli(l.T), changing.ReplaceAllString(text, "#")
		if old := seen[shape]; old != nil {
			old.count++
			if at.Sub(t0).Abs() <= old.at.Sub(t0).Abs() {
				old.at, old.text = at, text
			}
			continue
		}
		seen[shape] = &logLine{at: at, text: text, count: 1}
		all = append(all, seen[shape])
	}
	for _, l := range all {
		hard, tells, says := hardware.FindStringIndex(l.text), telling.FindStringIndex(l.text), vague.FindStringIndex(l.text)
		switch {
		case kernel:
			if hard != nil {
				l.text = around(l.text, hard[0])
				key = append(key, *l)
			}
		case tells != nil:
			l.text = around(l.text, tells[0])
			key = append(key, *l)
		case says != nil:
			l.text = around(l.text, says[0])
			weak = append(weak, *l)
		default:
			rest = append(rest, *l)
		}
	}
	return nearest(key, t0), nearest(weak, t0), nearest(rest, t0)
}

// nearest sorts by closeness to the failure. Of many lines that only differ in
// their numbers, like those of a progress, it keeps the nearest, the first and
// the last, and the last two after everything else.
func nearest(ls []logLine, t0 time.Time) []logLine {
	near := func(a, b logLine) int { return cmp.Compare(a.at.Sub(t0).Abs(), b.at.Sub(t0).Abs()) }
	slices.SortStableFunc(ls, func(a, b logLine) int { return a.at.Compare(b.at) })
	alike := map[string][]logLine{}
	for _, l := range ls {
		shape := digits.ReplaceAllString(l.text, "#")
		alike[shape] = append(alike[shape], l)
	}
	var first, then []logLine
	for _, same := range alike {
		n, best := len(same), 0
		for i := range same {
			if near(same[i], same[best]) <= 0 {
				best = i
			}
		}
		kept := 1
		for _, i := range slices.Compact([]int{0, n - 1}) {
			if i != best {
				then, kept = append(then, same[i]), kept+1
			}
		}
		same[best].alike = n - kept
		first = append(first, same[best])
	}
	for _, s := range [][]logLine{first, then} {
		slices.SortFunc(s, func(a, b logLine) int { return cmp.Or(near(a, b), cmp.Compare(a.text, b.text)) })
	}
	return append(first, then...)
}

// around keeps the part of a long line that matters.
func around(s string, i int) string {
	from := i - maxLine/2
	if from <= 0 || len(s) <= maxLine {
		return s
	}
	return "…" + strings.ToValidUTF8(s[from:], "")
}

func top[T any](s []T, n int) []T { return s[:min(n, len(s))] }

const stretchLines = 300

// readLogs adds the log of the moment of the failure, and not the latest: an
// app that has been down for hours has written many lines since. path has its
// own parameters; most is how many telling lines to keep.
func (r *run) readLogs(machine int64, source, path string, most int) {
	kernel := strings.Contains(path, "kernel=1")
	var mu sync.Mutex
	gaps := map[string][]string{} // why → the stretches not read
	search := func(since, until time.Time, n int) ([]agentproto.LookLine, bool) {
		q := url.Values{"until": {until.UTC().Format(time.RFC3339)}, "lines": {fmt.Sprint(n)}}
		if !since.IsZero() {
			q.Set("since", since.UTC().Format(time.RFC3339))
		}
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		var out agentproto.LookLogs
		if !r.get(machine, "log of "+source, path+sep+q.Encode(), &out) {
			return nil, false
		}
		full := len(out.Lines) >= n
		// Asking for the newest ones, that there are older ones is no news.
		if full && (since.IsZero() || !r.dated) {
			return out.Lines, true
		}
		// Docker's search always says how far back it looks, also when that was enough.
		if !out.Truncated && (out.Note == "" || strings.HasPrefix(out.Note, "Looked through the last")) {
			return out.Lines, true
		}
		why := "part of it was not read"
		if full {
			why, until = fmt.Sprintf("too many lines: only the last %d of the stretch were read", n), time.UnixMilli(out.Lines[0].T)
		}
		if out.Note != "" {
			why += ". " + out.Note
		}
		gap := "up to " + until.Local().Format(stamp)
		if !since.IsZero() {
			gap = between(since, until)
		}
		mu.Lock()
		defer mu.Unlock()
		gaps[why] = append(gaps[why], gap)
		return out.Lines, true
	}
	defer func() {
		for why, g := range gaps {
			slices.Sort(g)
			r.miss("log of "+source+", "+strings.Join(g, ", "), errors.New(why))
		}
	}()

	// A search gives the newest lines of its stretch, so one ends at the
	// failure: what an app writes afterwards must not hide what it wrote then.
	broke, soon := r.t0.Truncate(time.Second).Add(time.Second), r.now.Add(time.Second)
	edges := []time.Time{r.t0.Add(-15 * time.Minute), broke, broke.Add(time.Minute), broke.Add(5 * time.Minute)}
	if !r.dated {
		edges = edges[:2]
	}
	found := make([][]agentproto.LookLine, len(edges)-1)
	all := true
	var reads []func()
	for i := range found {
		if i > 0 && !edges[i].Before(r.now) {
			break
		}
		reads = append(reads, func() {
			most := stretchLines
			if i == 0 && r.dated {
				// An incident opens a minute or two after the failure.
				most = agentproto.MaxLookLines
			}
			ls, ok := search(edges[i], earliest(edges[i+1], soon), most)
			if i > 0 { // both ends of a stretch are in it
				ls = slices.DeleteFunc(ls, func(l agentproto.LookLine) bool { return l.T <= edges[i].UnixMilli() })
			}
			mu.Lock()
			defer mu.Unlock()
			found[i], all = ls, all && ok
		})
	}
	together(reads...)
	lines, note, near := slices.Concat(found...), "", r.t0
	if len(lines) == 0 && !kernel {
		if !all {
			return
		}
		until := soon
		note = "latest lines: "
		if r.dated {
			r.add(item{in: logs, drop: useful, source: source, text: "no lines found of the moment of the failure, " + between(edges[0], earliest(edges[len(reads)], soon))})
		}
		if r.past {
			until, note = broke, "last lines before the failure: "
		} else {
			near = r.now
		}
		if lines, _ = search(time.Time{}, until, 20); len(lines) == 0 {
			return
		}
	}
	key, weak, rest := pick(lines, near, kernel)
	put := func(ls []logLine, drop int) {
		if !r.failing && !r.past {
			drop = max(drop, aside)
		}
		for _, l := range ls {
			r.add(item{in: logs, drop: drop, at: l.at, source: source, text: note + l.String()})
		}
	}
	put(top(key, most), signal)
	put(top(weak, 3), useful)
	put(top(rest, 4), aside)
}

func between(a, b time.Time) string {
	return a.Local().Format(stamp) + " to " + b.Local().Format("15:04:05")
}

func earliest(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
