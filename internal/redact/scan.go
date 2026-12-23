package redact

import (
	"regexp"
	"strings"
)

// quote is an open quote: its character and the backslashes before it, which
// tell the depth of JSON written inside JSON.
type quote struct {
	c       byte
	slashes int
}

func (q quote) closedBy(c byte, slashes int) bool {
	return c == q.c && slashes%(2*(q.slashes+1)) == q.slashes
}

func slashesBefore(s string, i int) int {
	n := 0
	for i-n > 0 && s[i-n-1] == '\\' {
		n++
	}
	return n
}

func isWord(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= 0x80
}

// quotes follows, moving forward along a text, which quotes are open.
type quotes struct {
	open []quote
	at   int
}

func (q *quotes) move(s string, to int) {
	for ; q.at < to; q.at++ {
		switch c := s[q.at]; c {
		case '\n':
			q.open = nil
		case '"', '\'':
			n := slashesBefore(s, q.at)
			if i := q.closing(c, n); i >= 0 {
				q.open = q.open[:i]
			} else if c == '"' || q.at == 0 || !isWord(s[q.at-1]) { // not the apostrophe of «can't»
				q.open = append(q.open, quote{c, n})
			}
		}
	}
}

// closing says which open quote this one closes, or -1.
func (q *quotes) closing(c byte, slashes int) int {
	for i := len(q.open) - 1; i >= 0; i-- {
		if q.open[i].closedBy(c, slashes) {
			return i
		}
	}
	return -1
}

// unclosed is a value that goes on in the next line.
type unclosed struct {
	quote  *quote
	triple string
	depth  int // brackets
}

// scan looks for the end of the value from i, in one line. It returns where
// the content ends and where the text goes on.
func (u *unclosed) scan(s string, i int, q *quotes) (end, next int, closed bool) {
	for ; i < len(s) && s[i] != '\n'; i++ {
		if u.triple != "" {
			if strings.HasPrefix(s[i:], u.triple) {
				return i, i + 3, true
			}
			continue
		}
		switch c := s[i]; c {
		case '"', '\'':
			n := slashesBefore(s, i)
			switch {
			case u.quote != nil && u.quote.closedBy(c, n):
				u.quote = nil
				if u.depth == 0 {
					return i - n, i + 1, true
				}
			case q.closing(c, n) >= 0:
				return i - n, i - n, true
			case u.quote == nil && (c == '"' || i == 0 || !isWord(s[i-1])):
				u.quote = &quote{c, n}
			}
		case '[', '{':
			if u.quote == nil {
				u.depth++
			}
		case ']', '}':
			if u.quote == nil {
				if u.depth--; u.depth <= 0 {
					return i + 1, i + 1, true
				}
			}
		}
	}
	return i, i, false
}

// How a value without quotes ends.
type ending int

const (
	atSpace ending = iota
	atComma        // or at a bracket: a number in JSON
	atQuery        // or at the next parameter of an address
	atLine         // at the end of the line, or of the text in quotes it is in
)

var nextParam = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*=`)

const glueStops = " \t\r\n,;)]}>|&/?\\"

// value finds the value at i: with quotes, a list or a map in brackets, or
// bare. What is stuck to its end is part of it. rest is not nil when it does
// not end in this line.
func (q *quotes) value(s string, i int, end ending) (from, to int, rest *unclosed) {
	j := i
	for first := true; ; first = false {
		k := j
		for k < len(s) && s[k] == '\\' {
			k++
		}
		var u *unclosed
		start := k + 1
		switch {
		case k == len(s):
		case s[k] == '"' || s[k] == '\'':
			if q.closing(s[k], k-j) >= 0 {
				return i, j, nil
			}
			if t := s[k:min(k+3, len(s))]; k == j && (t == `"""` || t == `'''`) {
				u, start = &unclosed{triple: t}, k+3
			} else {
				u = &unclosed{quote: &quote{s[k], k - j}}
			}
		case k == j && (s[k] == '[' || s[k] == '{'):
			u, start = &unclosed{}, k
		case k == j && strings.HasPrefix(s[k:], "map["):
			u, start = &unclosed{}, k+3
		}
		if u == nil {
			to = q.bare(s, j, end)
			for to > i && strings.IndexByte(",;)]}", s[to-1]) >= 0 {
				to--
			}
			return i, to, nil
		}
		brackets := u.quote == nil && u.triple == ""
		stop, next, closed := u.scan(s, start, q)
		if !closed {
			return i, stop, u
		}
		if next == len(s) || strings.IndexByte(glueStops, s[next]) >= 0 || q.ends(s, next) {
			if brackets && stop-start == 2 {
				return i, i, nil // empty
			}
			if first && !brackets {
				return start, stop, nil
			}
			return i, next, nil
		}
		j = next
	}
}

// ends says whether the quote at i closes one that was open before the value,
// or looks like it.
func (q *quotes) ends(s string, i int) bool {
	if s[i] != '"' && s[i] != '\'' {
		return false
	}
	return q.closing(s[i], 0) >= 0 || i+1 == len(s) || strings.IndexByte(glueStops, s[i+1]) >= 0
}

func (q *quotes) bare(s string, i int, end ending) int {
	for ; i < len(s); i++ {
		switch c := s[i]; c {
		case '\n':
			return i
		case ' ', '\t', '\r':
			if end != atLine {
				return i
			}
		case '&':
			if end == atQuery && nextParam.MatchString(s[i+1:min(i+41, len(s))]) {
				return i
			}
		case ',', ']', '}':
			if end == atComma {
				return i
			}
		case '"', '\'':
			n := slashesBefore(s, i)
			if q.closing(c, n) >= 0 {
				return i - n
			}
			if end == atSpace && n == 0 && len(q.open) == 0 {
				u := unclosed{quote: &quote{c, 0}}
				if _, next, closed := u.scan(s, i+1, q); closed {
					i = next - 1
				}
			}
		}
	}
	return i
}

// rule hides the value after a name. Its expression ends where the value
// starts; group 1 is the name and group 2 what separates them. A group 3 is
// the start of the value.
type rule struct {
	re   *regexp.Regexp
	name func(s string, m []int) (end ending, ok bool)
	keep func(name, sep, value string) bool
}

func (r rule) hide(s string) string {
	s, _ = r.hideFrom(s, 0)
	return s
}

func (r rule) hideFrom(s string, pos int) (string, *unclosed) {
	var b strings.Builder
	var q quotes
	var rest *unclosed
	done := 0
	for pos < len(s) {
		m := r.re.FindStringSubmatchIndex(s[pos:])
		if m == nil {
			break
		}
		for i := range m {
			if m[i] >= 0 {
				m[i] += pos
			}
		}
		start := m[1]
		if len(m) > 6 && m[6] >= 0 {
			start = m[6]
		}
		end, ok := atSpace, true
		if r.name != nil {
			end, ok = r.name(s, m)
		}
		if !ok {
			pos = max(start, pos+1)
			continue
		}
		q.move(s, start)
		from, to, open := q.value(s, start, end)
		name, sep := s[m[2]:m[3]], s[m[4]:m[5]]
		if from >= to || r.keep != nil && r.keep(name, sep, s[from:to]) {
			pos = max(m[4], pos+1)
			if open != nil {
				rest = open
			}
			continue
		}
		b.WriteString(s[done:from])
		b.WriteString(Masked)
		done, pos, rest = to, to, open
		q.at = max(q.at, to)
	}
	if done == 0 {
		return s, rest
	}
	b.WriteString(s[done:])
	return b.String(), rest
}
