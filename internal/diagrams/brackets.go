package diagrams

import (
	"encoding/json"
	"errors"
	"strings"
)

// maxBracketFixes: past this many the answer is not a slip, and it is asked
// again.
const maxBracketFixes = 3

// fixBrackets mends the slip small models make in a long nested answer: one
// closing bracket too many or too few, with everything else in place. It adds
// or drops only ']' and '}', with the fewest changes that make s valid JSON,
// and returns s as it was if a few are not enough. An answer that was cut
// short is never completed: what is missing there is content.
func fixBrackets(s string) string {
	round := []string{s}
	for fixes := 0; ; fixes++ {
		var next []string
		for _, c := range round {
			var raw json.RawMessage
			// The line end is what an answer cut short stops at, instead of
			// its last bracket.
			err := json.Unmarshal([]byte(c+"\n"), &raw)
			if err == nil {
				return c
			}
			var syn *json.SyntaxError
			if errors.As(err, &syn) && syn.Offset > 0 && int(syn.Offset) <= len(c) {
				next = append(next, bracketFixes(c, int(syn.Offset)-1)...)
			}
		}
		if len(next) == 0 || fixes == maxBracketFixes {
			return s
		}
		round = next
	}
}

// bracketFixes lists the ways to get past the character at i, the first one
// that JSON does not allow there.
func bracketFixes(s string, i int) []string {
	switch s[i] {
	case '}', ']':
		// It is one too many, or the other kind is missing before it.
		other := "]"
		if s[i] == ']' {
			other = "}"
		}
		return []string{s[:i] + s[i+1:], s[:i] + other + s[i:]}
	case ':':
		// A key inside an array: the array was left open before the key.
		end := strings.LastIndexByte(s[:i], '"')
		if end < 0 {
			return nil
		}
		start := strings.LastIndexByte(s[:end], '"')
		if start < 0 {
			return nil
		}
		before := strings.TrimRight(s[:start], " \t\r\n")
		if !strings.HasSuffix(before, ",") {
			return nil
		}
		comma := len(before) - 1
		return []string{s[:comma] + "]" + s[comma:]}
	}
	return nil
}
