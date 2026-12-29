// Package versions decides what an image may be updated to: semver parsing
// and constraints (no dependency), strategy inference, candidate selection
// and the auto-apply rules (docs/architecture/updates.md).
package versions

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Version is a tag read as a version: up to four numbers, an optional
// prerelease (-rc.1, -beta2) and an optional suffix family (-alpine,
// -ls300). Tags in the same family compare by number; the numbers inside
// the suffix (ls300 → 300; v2.1.2-ls487 → 2, 1, 2, 487) break ties in order.
type Version struct {
	Raw    string
	V      bool   // leading "v"
	Nums   [4]int // missing parts are 0
	Parts  int    // how many numbers the tag had (1..4)
	Pre    string // prerelease identifiers
	Family string // suffix without digits ("alpine", "ls", "bookworm-slim")
	Suffix string // suffix as written
}

var verRe = regexp.MustCompile(`^(v|V)?(\d+)(?:\.(\d+))?(?:\.(\d+))?(?:\.(\d+))?(?:[-+_.](.+))?$`)

var preWords = []string{"alpha", "beta", "rc", "pre", "preview", "dev", "next", "nightly", "canary", "snapshot", "test", "unstable"}

// Parse reads a tag as a version; ok is false for tags like "latest".
func Parse(tag string) (Version, bool) {
	m := verRe.FindStringSubmatch(tag)
	if m == nil {
		return Version{}, false
	}
	v := Version{Raw: tag, V: m[1] != ""}
	for i := 0; i < 4; i++ {
		if m[2+i] == "" {
			break
		}
		n, err := strconv.Atoi(m[2+i])
		if err != nil || n > 1<<30 {
			return Version{}, false
		}
		v.Nums[i] = n
		v.Parts = i + 1
	}
	rest := m[6]
	if rest == "" {
		return v, true
	}
	// "1.2.3-rc.1-alpine": prerelease first, suffix after.
	low := strings.ToLower(rest)
	for _, w := range preWords {
		if strings.HasPrefix(low, w) {
			pre, suf := rest, ""
			// A family after the prerelease (rc1-alpine).
			if i := strings.IndexAny(rest, "-_"); i > 0 {
				pre, suf = rest[:i], rest[i+1:]
			}
			v.Pre = pre
			v.setSuffix(suf)
			return v, true
		}
	}
	v.setSuffix(rest)
	return v, true
}

var digitsRe = regexp.MustCompile(`\d+`)

func (v *Version) setSuffix(s string) {
	if s == "" {
		return
	}
	v.Suffix = s
	v.Family = strings.ToLower(digitsRe.ReplaceAllString(s, ""))
}

// cmpSuffix compares the numbers of two suffixes of the same family one by
// one: the build counter of linuxserver tags often isn't the first number
// (5.3.0_v2.1.2-ls487, 12.4ubu2604-ls59).
func cmpSuffix(a, b string) int {
	na, nb := digitsRe.FindAllString(a, -1), digitsRe.FindAllString(b, -1)
	for i := 0; i < len(na) && i < len(nb); i++ {
		x, _ := strconv.Atoi(na[i])
		y, _ := strconv.Atoi(nb[i])
		if c := cmpInt(x, y); c != 0 {
			return c
		}
	}
	return cmpInt(len(na), len(nb))
}

// Compare orders two versions of the same family: numbers, then a release
// above its prereleases, then the suffix number.
func Compare(a, b Version) int {
	for i := 0; i < 4; i++ {
		if a.Nums[i] != b.Nums[i] {
			return cmpInt(a.Nums[i], b.Nums[i])
		}
	}
	switch {
	case a.Pre == "" && b.Pre != "":
		return 1
	case a.Pre != "" && b.Pre == "":
		return -1
	case a.Pre != b.Pre:
		return comparePre(a.Pre, b.Pre)
	}
	return cmpSuffix(a.Suffix, b.Suffix)
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// comparePre compares dot/word separated identifiers, numbers numerically.
func comparePre(a, b string) int {
	split := func(s string) []string {
		return regexp.MustCompile(`\d+|[^\d.]+`).FindAllString(strings.ToLower(s), -1)
	}
	pa, pb := split(a), split(b)
	for i := 0; i < len(pa) && i < len(pb); i++ {
		na, ea := strconv.Atoi(pa[i])
		nb, eb := strconv.Atoi(pb[i])
		switch {
		case ea == nil && eb == nil:
			if c := cmpInt(na, nb); c != 0 {
				return c
			}
		case ea == nil:
			return -1
		case eb == nil:
			return 1
		default:
			if c := strings.Compare(pa[i], pb[i]); c != 0 {
				return c
			}
		}
	}
	return cmpInt(len(pa), len(pb))
}

// --- tags that Parse can't read ---

var (
	wordRe  = regexp.MustCompile(`[0-9A-Za-z]+`)
	hashRe  = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	plainRe = regexp.MustCompile(`^[a-z]?\d+$|^[a-z]+$`) // b1234567, 20240922: not a hash
	groupRe = regexp.MustCompile(`\d+(?:\.\d+)*`)
)

// shape splits a tag such as cpu-1.10.1 or 8u392-b08-jre into its text, with
// the numbers taken out, and those numbers: [[1 10 1]], [[8] [392] [08]].
// A commit hash counts as text that is always the same: it has no order.
func shape(tag string) (string, [][]string) {
	tag = wordRe.ReplaceAllStringFunc(tag, func(w string) string {
		if hashRe.MatchString(w) && !plainRe.MatchString(w) {
			return "@"
		}
		return w
	})
	var groups [][]string
	for _, g := range groupRe.FindAllString(tag, -1) {
		groups = append(groups, strings.Split(g, "."))
	}
	return groupRe.ReplaceAllString(tag, "#"), groups
}

// cmpGroup compares two dotted numbers of any length (20240922153000 is one);
// a missing part is 0.
func cmpGroup(a, b []string) int {
	at := func(g []string, i int) string {
		if i >= len(g) {
			return ""
		}
		return strings.TrimLeft(g[i], "0")
	}
	for i := 0; i < max(len(a), len(b)); i++ {
		x, y := at(a, i), at(b, i)
		if c := cmpInt(len(x), len(y)); c != 0 {
			return c
		}
		if c := strings.Compare(x, y); c != 0 {
			return c
		}
	}
	return 0
}

func cmpGroups(a, b [][]string) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if c := cmpGroup(a[i], b[i]); c != 0 {
			return c
		}
	}
	return 0
}

// newerGroups: whether b, of the same shape, is a newer version of a. A dotted
// number is a version: none may go down (py3.10-2.0 → py3.11-1.9), and a lone
// number before the first one names the build (cu121-1.10.1), so it can't change.
func newerGroups(a, b [][]string) bool {
	first := slices.IndexFunc(a, func(g []string) bool { return len(g) > 1 })
	for i := range a {
		c := cmpGroup(b[i], a[i])
		if len(b[i]) < len(a[i]) || i < first && c != 0 || len(a[i]) > 1 && c < 0 {
			return false
		}
	}
	return cmpGroups(b, a) > 0
}

// --- constraints ---

type bound struct {
	v   [4]int
	inc bool
	set bool
}

type rng struct{ lo, hi bound }

// Constraint is a parsed semver constraint: ranges joined by ||, each a
// set of comparators that must all hold.
type Constraint struct {
	ranges []rng
	raw    string
}

func (c Constraint) String() string { return c.raw }

// ParseConstraint understands ^, ~, =, >, >=, <, <=, x-ranges (1.2.x, 1.x,
// *), partial versions (1.2), hyphen ranges (1.2 - 1.4) and ||.
func ParseConstraint(s string) (Constraint, bool) {
	c := Constraint{raw: s}
	for _, part := range strings.Split(s, "||") {
		part = strings.TrimSpace(strings.ReplaceAll(part, ",", " "))
		r := rng{}
		if part == "" || part == "*" || part == "x" || part == "X" {
			c.ranges = append(c.ranges, r)
			continue
		}
		toks := strings.Fields(part)
		// Join operators separated from their version: ">= 1.2".
		var joined []string
		for i := 0; i < len(toks); i++ {
			t := toks[i]
			if (t == ">" || t == ">=" || t == "<" || t == "<=" || t == "=" || t == "^" || t == "~") && i+1 < len(toks) {
				t += toks[i+1]
				i++
			}
			joined = append(joined, t)
		}
		toks = joined
		if len(toks) == 3 && toks[1] == "-" {
			lo, ok1 := partial(toks[0])
			hi, ok2 := partial(toks[2])
			if !ok1 || !ok2 {
				return Constraint{}, false
			}
			r.lo = bound{lo.v, true, true}
			if hi.n < 3 {
				r.hi = bound{bump(hi.v, hi.n), false, true}
			} else {
				r.hi = bound{hi.v, true, true}
			}
			c.ranges = append(c.ranges, r)
			continue
		}
		for _, t := range toks {
			lo, hi, ok := comparator(t)
			if !ok {
				return Constraint{}, false
			}
			if lo.set && (!r.lo.set || cmpNums(lo.v, r.lo.v) > 0) {
				r.lo = lo
			}
			if hi.set && (!r.hi.set || cmpNums(hi.v, r.hi.v) < 0) {
				r.hi = hi
			}
		}
		c.ranges = append(c.ranges, r)
	}
	return c, len(c.ranges) > 0
}

type pv struct {
	v [4]int
	n int // numbers given (0 = *)
}

var partRe = regexp.MustCompile(`^[vV]?(\d+|[xX*])(?:\.(\d+|[xX*]))?(?:\.(\d+|[xX*]))?(?:\.(\d+))?$`)

func partial(s string) (pv, bool) {
	m := partRe.FindStringSubmatch(s)
	if m == nil {
		return pv{}, false
	}
	p := pv{}
	for i := 0; i < 4; i++ {
		x := m[1+i]
		if x == "" || x == "x" || x == "X" || x == "*" {
			break
		}
		p.v[i], _ = strconv.Atoi(x)
		p.n = i + 1
	}
	return p, true
}

// bump returns the first version past the given prefix length (1.2 → 1.3.0).
func bump(v [4]int, n int) [4]int {
	var out [4]int
	if n == 0 {
		return [4]int{1 << 30}
	}
	copy(out[:n], v[:n])
	out[n-1]++
	return out
}

func comparator(t string) (lo, hi bound, ok bool) {
	op := ""
	for _, o := range []string{">=", "<=", ">", "<", "=", "^", "~"} {
		if strings.HasPrefix(t, o) {
			op, t = o, t[len(o):]
			break
		}
	}
	p, okp := partial(t)
	if !okp {
		return lo, hi, false
	}
	switch op {
	case "", "=":
		if p.n == 0 {
			return lo, hi, true
		}
		lo = bound{p.v, true, true}
		if p.n >= 3 {
			hi = bound{p.v, true, true}
		} else {
			hi = bound{bump(p.v, p.n), false, true}
		}
	case ">=":
		lo = bound{p.v, true, true}
	case ">":
		if p.n >= 3 {
			lo = bound{p.v, false, true}
		} else {
			lo = bound{bump(p.v, p.n), true, true}
		}
	case "<":
		hi = bound{p.v, false, true}
	case "<=":
		if p.n >= 3 {
			hi = bound{p.v, true, true}
		} else {
			hi = bound{bump(p.v, p.n), false, true}
		}
	case "^":
		lo = bound{p.v, true, true}
		switch {
		case p.n == 0:
			lo = bound{}
		case p.v[0] > 0 || p.n == 1:
			hi = bound{bump(p.v, 1), false, true}
		case p.v[1] > 0 || p.n == 2:
			hi = bound{bump(p.v, 2), false, true}
		default:
			hi = bound{bump(p.v, 3), false, true}
		}
	case "~":
		lo = bound{p.v, true, true}
		if p.n <= 1 {
			hi = bound{bump(p.v, 1), false, true}
		} else {
			hi = bound{bump(p.v, 2), false, true}
		}
	}
	return lo, hi, true
}

func cmpNums(a, b [4]int) int {
	for i := 0; i < 4; i++ {
		if a[i] != b[i] {
			return cmpInt(a[i], b[i])
		}
	}
	return 0
}

// Allows reports whether v satisfies the constraint (prereleases are
// judged by their numbers; Select decides whether they are wanted at all).
func (c Constraint) Allows(v Version) bool {
	for _, r := range c.ranges {
		if r.lo.set {
			d := cmpNums(v.Nums, r.lo.v)
			if d < 0 || (d == 0 && !r.lo.inc) {
				continue
			}
		}
		if r.hi.set {
			d := cmpNums(v.Nums, r.hi.v)
			if d > 0 || (d == 0 && !r.hi.inc) {
				continue
			}
		}
		return true
	}
	return false
}
