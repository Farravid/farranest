// Package search compares what someone types with the names of things.
package search

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Matches: every word of q is in one of the fields, whatever the accents, the case
// and the separators: "homeassistant" is in "Home Assistant" and "cafe" in
// "caf\u00e9". Nothing asked matches all; only signs, nothing.
func Matches(q string, fields ...string) bool {
	if len(words(q)) == 0 {
		return strings.TrimSpace(q) == ""
	}
	var names [][]string
	for _, f := range fields {
		names = append(names, words(f))
	}
	for _, w := range strings.Fields(q) {
		w = join(words(w))
		if !slices.ContainsFunc(names, func(name []string) bool { return in(name, w) }) {
			return false
		}
	}
	return true
}

// in: w is inside a word, or starts one and goes on into the next ones. From the
// middle of a word it does not go on: "nas" is not in "Dona Sara".
func in(name []string, w string) bool {
	for i, n := range name {
		if strings.Contains(n, w) || strings.HasPrefix(join(name[i:]), w) {
			return true
		}
	}
	return w == ""
}

// join writes them as one word, except between two digits: "192.0.2.1" is not
// "192.0.21".
func join(name []string) string {
	var b strings.Builder
	digit := false
	for _, n := range name {
		first, _ := utf8.DecodeRuneInString(n)
		last, _ := utf8.DecodeLastRuneInString(n)
		if digit && unicode.IsDigit(first) {
			b.WriteByte('.')
		}
		b.WriteString(n)
		digit = unicode.IsDigit(last)
	}
	return b.String()
}

// words are the letters and digits of s, in lower case and without accents.
func words(s string) []string {
	plain := strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFD.String(s))
	return strings.FieldsFunc(plain, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}
