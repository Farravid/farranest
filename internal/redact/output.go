package redact

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	pemEndLine = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?(?:-----)?`)
	envName    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
)

// Output is what a program printed, without secrets. The control characters go
// first: one in the middle of a name would keep its secret from being seen.
func Output(s string) string { return Text(Plain(s)) }

// Plain is s with its line breaks and tabs, and no other character that does not
// show. It joins what those characters split, except the null ones that end each
// variable of /proc/PID/environ and each argument of /proc/PID/cmdline.
func Plain(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == utf8.RuneError:
			return -1
		case r == '\n' || r == '\t' || r == 0 || r == '\x1b' || r == '\a' || unicode.IsPrint(r):
			return r
		case unicode.Is(unicode.Zs, r):
			return ' '
		}
		return -1
	}, s)
	// Twice: a null character can also be inside a colour.
	s = colours.ReplaceAllString(plainNulls(colours.ReplaceAllString(s, "")), "")
	return strings.Map(func(r rune) rune {
		if r == '\x1b' || r == '\a' {
			return -1
		}
		return r
	}, s)
}

func plainNulls(s string) string {
	if !strings.ContainsRune(s, 0) {
		return s
	}
	parts := strings.Split(s, "\x00")
	var b strings.Builder
	b.WriteString(parts[0])
	for i, next := range parts[1:] {
		prev := parts[i]
		prev = prev[strings.LastIndexByte(prev, '\n')+1:]
		switch {
		case strings.Contains(prev, "=") && envName.MatchString(next):
			b.WriteByte('\n')
		case strings.HasPrefix(prev, "-") || strings.HasPrefix(next, "-"):
			b.WriteByte(' ')
		}
		b.WriteString(next)
	}
	return b.String()
}

// cutLine is how much of an unfinished line is left out next to a cut. A longer
// one is not made of lines, and it loses only its unfinished word.
const cutLine = 4096

// Head is Output for the start of something that was cut: what comes last may be
// half a secret, too short to be told by its shape.
func Head(s string) string {
	s = Plain(s)
	from := max(0, len(s)-cutLine)
	if i := strings.LastIndexByte(s[from:], '\n'); i >= 0 {
		s = s[:from+i+1]
	} else if i := strings.LastIndexAny(s[from:], " \t,;&\"'"); i >= 0 {
		s = s[:from+i+1]
	}
	return Text(s)
}

// Tail is Output for the end of something that was cut: the header of a private
// key, or the name of a secret, may be in what was left out.
func Tail(s string) string {
	s = Plain(s)
	if end := pemEndLine.FindStringIndex(s); end != nil && !pemBegin.MatchString(s[:end[0]]) {
		return Masked + Text(s[end[1]:])
	}
	to := min(len(s), cutLine)
	if i := strings.IndexByte(s[:to], '\n'); i >= 0 {
		s = s[i+1:]
	} else if i := strings.IndexAny(s[:to], " \t,;&\"'"); i >= 0 {
		s = s[i+1:]
	}
	return Text(s)
}
