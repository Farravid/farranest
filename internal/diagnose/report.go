package diagnose

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/farravid/farranest/internal/redact"
)

// MaxChars is the size of a whole report, as MCP writes it.
const MaxChars = 6000

const (
	maxLine     = 300
	maxNote     = 700 // a whole note (internal/memory) as JSON writes it
	maxAbnormal = 12
	stamp       = "2006-01-02 15:04:05"
)

// Report is what a diagnosis says. Every line is "time · source · fact". The
// fields are named so that their alphabetical order, the one MCP gives them, is
// also the order to read them in.
type Report struct {
	// Abnormal is what points at the cause. Empty when nothing wrong was seen,
	// which is not the same as healthy if Unread says that something was not.
	Abnormal []string `json:"abnormal"`
	About    []string `json:"about"`
	At       string   `json:"at"`
	Changes  []string `json:"changes,omitempty"`
	// Depends is what the subject needs to work. Project are the containers that
	// only share its compose project.
	Depends []string `json:"dependsOn,omitempty"`
	// LastDay are the errors and warnings of the log of a subject that works:
	// something to tell, and not a cause.
	LastDay []string `json:"errorsLast24h,omitempty"`
	Logs    []string `json:"logs,omitempty"`
	// Notes are what fixed this before, here or where the symptom was the same.
	Notes    []string `json:"notes,omitempty"`
	Omitted  int      `json:"omitted,omitempty"`
	Project  []string `json:"sameProject,omitempty"`
	SameTime []string `json:"sameTime,omitempty"`
	Tried    []string `json:"tried,omitempty"`
	Unread   []string `json:"unread,omitempty"`
	Working  string   `json:"working,omitempty"`

	NoteIDs []int64 `json:"-"`
}

type section int

const (
	abnormal section = iota
	about
	changes
	depends
	lastDay
	logs
	notes
	project
	sameTime
	tried
	unread
	working
)

// How soon an item is left out when the report is too long.
const (
	signal  = 0 // points at the failure: the last to go
	useful  = 1
	aside   = 3
	extra   = 5
	healthy = 9
)

type item struct {
	in   section
	drop int
	// rank orders the abnormal: the subject, what it depends on, the machine;
	// and the errors of the last day.
	rank   int
	at     time.Time
	source string
	text   string
	note   int64 // its id, in notes
}

// clean makes one short line out of text from anywhere, without its secrets. A
// text can't pass for another field of the line.
func clean(s string, limit int) string {
	var keys redact.KeyLines
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = keys.Line(l)
	}
	s = redact.Text(strings.Join(lines, "\n"))
	s = strings.Join(strings.FieldsFunc(s, func(c rune) bool { return unicode.IsSpace(c) || !unicode.IsPrint(c) }), " ")
	s = strings.ReplaceAll(s, " · ", " - ")
	return clip(s, limit)
}

// clip measures the text as JSON writes it, where a "<" takes six characters.
func clip(s string, limit int) string {
	size := 0
	for i, c := range s {
		switch {
		case c == '<' || c == '>' || c == '&' || c == '\u2028' || c == '\u2029':
			size += 6
		case c == '"' || c == '\\':
			size += 2
		default:
			size++
		}
		if size > limit {
			return s[:i] + "…"
		}
	}
	return s
}

func (it item) max() int {
	if it.in == notes {
		return maxNote
	}
	return maxLine
}

func (it item) line() string {
	s := clean(it.source, 80) + " · " + clean(it.text, it.max())
	if !it.at.IsZero() {
		s = it.at.Local().Format(stamp) + " · " + s
	}
	return s
}

// goes says whether it is left out before other, one earlier in the list: the
// least useful first and, of the ones as useful, the oldest. What is abnormal
// is the last to go, and of that, the least important.
func (it item) goes(other item) bool {
	return cmp.Or(cmp.Compare(it.drop, other.drop), cmp.Compare(min(it.in, changes), min(other.in, changes))) > 0 ||
		it.drop == other.drop && it.in == abnormal && other.in == abnormal
}

func (r *run) report() *Report {
	r.mu.Lock()
	defer r.mu.Unlock()
	items := slices.Clone(r.items)
	for _, why := range slices.Sorted(maps.Keys(r.unread)) {
		what := r.unread[why]
		slices.Sort(what)
		items = append(items, item{in: unread, drop: signal, source: strings.Join(what, ", "), text: why})
	}
	slices.SortStableFunc(items, func(a, b item) int {
		return cmp.Or(cmp.Compare(a.in, b.in), cmp.Compare(a.rank, b.rank), a.at.Compare(b.at), strings.Compare(a.source+a.text, b.source+b.text))
	})
	items = slices.CompactFunc(items, func(a, b item) bool { return a.in == b.in && a.line() == b.line() })
	left := 0
	n := 0
	items = slices.DeleteFunc(items, func(it item) bool {
		if it.in == abnormal {
			n++
		}
		return it.in == abnormal && n > maxAbnormal
	})
	if n > maxAbnormal {
		left = n - maxAbnormal
	}
	for {
		rep := r.render(items, left)
		if b, _ := json.MarshalIndent(rep, "", "  "); len([]rune(string(b))) <= MaxChars {
			return rep
		}
		worst := 0
		for i, it := range items {
			if it.goes(items[worst]) {
				worst = i
			}
		}
		items = slices.Delete(items, worst, worst+1)
		left++
	}
}

func (r *run) render(items []item, left int) *Report {
	rep := &Report{Abnormal: []string{}, About: []string{}, At: r.now.Local().Format(stamp + " -07:00"), Omitted: left}
	var fine []string
	for _, it := range items {
		switch it.in {
		case abnormal:
			rep.Abnormal = append(rep.Abnormal, it.line())
		case about:
			rep.About = append(rep.About, it.line())
		case changes:
			rep.Changes = append(rep.Changes, it.line())
		case depends:
			rep.Depends = append(rep.Depends, it.line())
		case lastDay:
			rep.LastDay = append(rep.LastDay, it.line())
		case logs:
			rep.Logs = append(rep.Logs, it.line())
		case notes:
			rep.Notes = append(rep.Notes, it.line())
			rep.NoteIDs = append(rep.NoteIDs, it.note)
		case project:
			rep.Project = append(rep.Project, it.line())
		case sameTime:
			rep.SameTime = append(rep.SameTime, it.line())
		case tried:
			rep.Tried = append(rep.Tried, it.line())
		case unread:
			rep.Unread = append(rep.Unread, clean(it.source, maxLine)+" · "+clean(it.text, maxLine))
		case working:
			fine = append(fine, clean(it.text, 100))
		}
	}
	rep.Working = strings.Join(fine, "; ")
	return rep
}

// away says how far t is from the failure.
func (r *run) away(t time.Time) string {
	if !r.dated || t.IsZero() {
		return ""
	}
	d := r.t0.Sub(t)
	if d >= 0 {
		return " (" + span(d) + " before the failure)"
	}
	return " (" + span(-d) + " after the failure)"
}

func span(d time.Duration) string {
	switch {
	case d < 90*time.Second:
		return fmt.Sprintf("%d s", int(d.Seconds()))
	case d < 2*time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

func size(b uint64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%d MiB", b>>20)
	}
	return fmt.Sprintf("%d KiB", b>>10)
}
