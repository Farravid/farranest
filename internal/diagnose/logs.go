package diagnose

import (
	"cmp"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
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
	vague = regexp.MustCompile(`(?i)\b(fatal|panic|errors?|exception|traceback|fail(ed|ure|s)?|critical|refused|denied|unable|abort(ed)?|killed|timed? ?out|unhealthy|crash(ed)?)\b|\b(40[1-3]|429|50[0-4])\b`)
	// Of the kernel's log only its own troubles: the rest is noise.
	hardware = regexp.MustCompile(`(?i)out of memory|oom-kill|killed process|i/o error|ext4-fs error|btrfs.*error|xfs.*(error|corrupt)|remounting filesystem read-only|blocked for more than|\bata\d.*(error|fail)|nvme.*(timeout|reset|error)|machine check|hardware error|link is down|segfault`)
	digits   = regexp.MustCompile(`[0-9]+`)
)

type logLine struct {
	at    time.Time
	text  string
	count int
}

// pick chooses the lines that tell the most, the nearest to the failure first,
// each once, and the last ones before it as context.
func pick(lines []agentproto.LookLine, t0 time.Time, kernel bool) (key, weak, rest []logLine) {
	var keys redact.KeyLines
	seen := map[string]*logLine{}
	var all []*logLine
	for _, l := range lines {
		text := clean(keys.Line(l.Line), 4000)
		if text == "" {
			continue
		}
		shape := digits.ReplaceAllString(text, "#")
		if old := seen[shape]; old != nil {
			old.count++
			continue
		}
		seen[shape] = &logLine{at: time.UnixMilli(l.T), text: text, count: 1}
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
	near := func(a, b logLine) int { return cmp.Compare(a.at.Sub(t0).Abs(), b.at.Sub(t0).Abs()) }
	slices.SortStableFunc(key, near)
	slices.SortStableFunc(weak, near)
	return key, weak, rest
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

func last[T any](s []T, n int) []T { return s[max(0, len(s)-n):] }

// readLogs adds the log of the moment of the failure, and not the latest: an
// app that has been down for hours has written many lines since. path has its
// own parameters; most is how many telling lines to keep.
func (r *run) readLogs(machine int64, source, path string, most int) {
	kernel := strings.Contains(path, "kernel=1")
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
		ok := r.get(machine, "log of "+source, path+sep+q.Encode(), &out)
		return out.Lines, ok
	}
	start, end := r.t0.Add(-15*time.Minute), r.t0.Add(time.Minute)
	var before, after []agentproto.LookLine
	var ok bool
	together(
		func() { before, ok = search(start, earliest(end, r.now.Add(time.Second)), 300) },
		func() {
			if end.Before(r.now) {
				after, _ = search(end, earliest(r.t0.Add(5*time.Minute), r.now.Add(time.Second)), 150)
			}
		})
	if !ok {
		return
	}
	lines, note := append(before, after...), ""
	if len(lines) == 0 && !kernel {
		if lines, ok = search(time.Time{}, r.t0.Add(time.Minute), 20); !ok {
			return
		}
		if len(lines) == 0 {
			r.add(item{in: logs, drop: aside, source: source, text: "it wrote nothing in its log"})
			return
		}
		note = "last lines before the failure: "
		if !r.failing && !r.past {
			note = "last lines: "
		}
	}
	key, weak, rest := pick(lines, r.t0, kernel)
	put := func(ls []logLine, drop int) {
		for _, l := range ls {
			text := note + l.text
			if l.count > 1 {
				text = fmt.Sprintf("(×%d) %s", l.count, text)
			}
			if !r.failing && drop < aside {
				drop = aside
			}
			r.add(item{in: logs, drop: drop, at: l.at, source: source, text: text})
		}
	}
	put(top(key, most), signal)
	put(top(weak, 3), useful)
	put(last(rest, 4), aside)
}

func earliest(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
