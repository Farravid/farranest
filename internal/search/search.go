// Package search compares what someone types with the names of things.
package search

import (
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Matches: every word of q is in one of the fields, whatever the accents, the case
// and the separators: "homeassistant" is in "Home Assistant" and "cafe" in
// "caf\u00e9". Nothing asked matches all.
func Matches(q string, fields ...string) bool {
	var names [][]string
	for _, f := range fields {
		names = append(names, words(f))
	}
	for _, w := range strings.Fields(q) {
		w = strings.Join(words(w), "")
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
		if strings.Contains(n, w) || strings.HasPrefix(strings.Join(name[i:], ""), w) {
			return true
		}
	}
	return w == ""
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
