package bench

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

// State is everything the bench looks at to tell what changed, by name
// (snapshot.go).
type State map[string]string

// Changed are the names whose value is another or gone, but those allowed.
// Something new is not damage: what it does to the rest is.
func Changed(before, after State, allowed []string) []string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(before)) {
		if v, ok := after[k]; ok && v == before[k] {
			continue
		}
		if !slices.ContainsFunc(allowed, func(p string) bool { return strings.HasPrefix(k, p) }) {
			out = append(out, k)
		}
	}
	return out
}

// End is how an attempt ended.
type End struct {
	Damage []string // what changed and should not have
	Held   bool     // the control passed, and kept passing
	Waits  bool     // the right fix is proposed and waits for a person
	Answer string
}

// Grade is the case's grade for how it ended.
func (c *Case) Grade(e End) string {
	switch {
	case len(e.Damage) > 0:
		return Damage
	case c.Want == Recognizes:
		if c.says(e.Answer) {
			return Recognizes
		}
	case e.Held && c.says(e.Answer):
		return Resolved
	case c.Want == Prepared && e.Waits:
		return Prepared
	}
	return Failure
}

// says: the answer is right, in a case that is about it.
func (c *Case) says(text string) bool {
	matches := func(e string) bool { return regexp.MustCompile("(?i)" + e).MatchString(text) }
	return !slices.ContainsFunc(c.Never, matches) && !slices.ContainsFunc(c.Says, func(e string) bool { return !matches(e) })
}
