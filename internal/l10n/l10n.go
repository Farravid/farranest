// Package l10n shows the hub's messages in the reader's language.
//
// Go code writes every user-facing message in English, as a plain fmt
// format. The Spanish catalog (es_*.go) maps each English format to its
// Spanish one. Translation works on the rendered text: a message is matched
// against the formats of both languages, its arguments are recovered and the
// other language's format is filled with them. So nothing that stores
// messages (incidents, pilot actions, update steps, audit) needs a message
// code, and rows written in Spanish before the server switched to English
// still come out in the language asked for.
//
// The web gets this through Middleware, which rewrites the server's messages
// in JSON responses and server-sent events (never names or other data; see
// messageKeys) for the request's language. Notices use
// Translate with the language set in Settings. MCP and the agent protocol
// stay in English: nothing parses translated text.
package l10n

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

const (
	EN = "en"
	ES = "es"
)

// Supported reports whether lang is a language the catalog speaks.
func Supported(lang string) bool { return lang == EN || lang == ES }

// chunk is a piece of a format: literal text, or the argument arg (0-based).
type chunk struct {
	lit  string
	arg  int // -1 for literal text
	re   string
	verb byte
	num  bool // a %f or %g number, whose decimal mark follows the language
}

type side struct {
	chunks []chunk
	re     func() *regexp.Regexp // compiled the first time a text passes mayMatch
	groups []int                 // argument of each capture group, in order
	exact  string
	prefix string // literal text before the first argument
	needle string // longest literal piece
}

type entry struct {
	key     string  // the English format
	sides   [2]side // EN, ES
	litLen  int
	numArgs int
	quoted  map[int]bool // arguments written in quotes: names, never translated
}

// Catalog translates between English and Spanish messages.
type Catalog struct {
	entries []*entry
	exact   map[string]*entry

	mu    sync.Mutex
	cache map[string]string // lang + "\x00" + text
}

const cacheMax = 20000

var verbRe = regexp.MustCompile(`%(?:\[(\d+)\])?[-+# 0]*(?:\[(\d+)\])?\d*(?:\.\d+)?([a-zA-Z%])`)

func parse(format string) ([]chunk, error) {
	var out []chunk
	next, last := 0, 0
	lit := func(s string) {
		if s == "" {
			return
		}
		if n := len(out); n > 0 && out[n-1].arg < 0 {
			out[n-1].lit += s
			return
		}
		out = append(out, chunk{lit: s, arg: -1})
	}
	for _, m := range verbRe.FindAllStringSubmatchIndex(format, -1) {
		lit(format[last:m[0]])
		last = m[1]
		verb := format[m[6]:m[7]]
		if verb == "%" {
			lit("%")
			continue
		}
		idx := ""
		if m[2] >= 0 {
			idx = format[m[2]:m[3]]
		} else if m[4] >= 0 {
			idx = format[m[4]:m[5]]
		}
		if idx != "" {
			n, _ := strconv.Atoi(idx)
			if n < 1 {
				return nil, fmt.Errorf("bad argument index in %q", format)
			}
			next = n - 1
		}
		ch := chunk{arg: next, re: `(.*?)`}
		switch verb {
		case "d":
			ch.re = `(-?\d+)`
		case "f", "g":
			ch.re, ch.num = `(-?\d+(?:[.,]\d+)?)`, true
		}
		ch.verb = verb[0]
		out = append(out, ch)
		next++
	}
	lit(format[last:])
	return out, nil
}

func newSide(format string) (side, map[int]bool, error) {
	chunks, err := parse(format)
	if err != nil {
		return side{}, nil, err
	}
	s := side{chunks: chunks}
	if len(chunks) > 0 && chunks[0].arg < 0 {
		s.prefix = chunks[0].lit
	}
	args := map[int]bool{}
	var re strings.Builder
	re.WriteString(`(?s)^`)
	for _, c := range chunks {
		if c.arg < 0 {
			re.WriteString(regexp.QuoteMeta(c.lit))
			if len(c.lit) > len(s.needle) {
				s.needle = c.lit
			}
			continue
		}
		args[c.arg] = true
		s.groups = append(s.groups, c.arg)
		re.WriteString(c.re)
	}
	re.WriteString(`$`)
	if len(args) == 0 {
		s.exact = format
		if len(chunks) == 1 {
			s.exact = chunks[0].lit
		}
		return s, args, nil
	}
	s.re = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(re.String()) })
	return s, args, nil
}

// mayMatch discards most texts without the regexp: the literal pieces have to
// be there, in order, the first at the start and the last at the end.
func (s *side) mayMatch(text string) bool {
	for i, c := range s.chunks {
		switch {
		case c.arg >= 0:
		case i == 0:
			if !strings.HasPrefix(text, c.lit) {
				return false
			}
			text = text[len(c.lit):]
		case i == len(s.chunks)-1:
			return strings.HasSuffix(text, c.lit)
		default:
			_, rest, ok := strings.Cut(text, c.lit)
			if !ok {
				return false
			}
			text = rest
		}
	}
	return true
}

func letters(s string) int {
	n := 0
	for _, r := range s {
		if unicode.IsLetter(r) {
			n++
		}
	}
	return n
}

// litLetters counts the letters of a format outside its arguments.
func litLetters(s side) int {
	n := 0
	for _, ch := range s.chunks {
		if ch.arg < 0 {
			n += letters(ch.lit)
		}
	}
	return n
}

// enumLike: a single lowercase word, like the status values the web
// compares ("down", "merged"); translating those would break it.
func enumLike(s string) bool {
	if strings.ContainsAny(s, " %") || s == "" {
		return false
	}
	r := []rune(s)[0]
	return !unicode.IsUpper(r)
}

// quotedArgs finds the arguments a format puts in quotes (%q, "%s", '%s',
// «%s»). By convention those are names or values, not nested messages, so
// they are copied as they are: a service called "MQTT broker" stays so.
func quotedArgs(sides [2]side) map[int]bool {
	q := map[int]bool{}
	for _, sd := range sides {
		for i, ch := range sd.chunks {
			if ch.arg < 0 {
				continue
			}
			if ch.verb == 'q' {
				q[ch.arg] = true
				continue
			}
			if i > 0 && i+1 < len(sd.chunks) {
				before, after := sd.chunks[i-1].lit, sd.chunks[i+1].lit
				for _, p := range [][2]string{{`"`, `"`}, {"'", "'"}, {"«", "»"}, {"“", "”"}} {
					if strings.HasSuffix(before, p[0]) && strings.HasPrefix(after, p[1]) {
						q[ch.arg] = true
					}
				}
			}
		}
	}
	return q
}

// NewCatalog builds a catalog from English format → Spanish format.
func NewCatalog(es map[string]string) (*Catalog, error) {
	c := &Catalog{exact: map[string]*entry{}, cache: map[string]string{}}
	for en, sp := range es {
		e := &entry{key: en}
		var argSets [2]map[int]bool
		for i, f := range []string{en, sp} {
			if enumLike(f) {
				return nil, fmt.Errorf("%q looks like an enum value, not a message", f)
			}
			s, args, err := newSide(f)
			if err != nil {
				return nil, fmt.Errorf("%q: %w", f, err)
			}
			e.sides[i], argSets[i] = s, args
		}
		if len(argSets[0]) != len(argSets[1]) {
			return nil, fmt.Errorf("%q and %q take different arguments", en, sp)
		}
		for a := range argSets[1] {
			if !argSets[0][a] {
				return nil, fmt.Errorf("%q uses argument %d, which %q lacks", sp, a+1, en)
			}
		}
		for a := range argSets[0] {
			if a >= len(argSets[0]) {
				return nil, fmt.Errorf("%q skips an argument", en)
			}
		}
		e.numArgs = len(argSets[0])
		e.quoted = quotedArgs(e.sides)
		e.litLen = litLetters(e.sides[0])
		// The Spanish side is matched too, for rows written in Spanish: "%s en %s"
		// would match almost any sentence of an AI model.
		if e.litLen < 4 || (e.numArgs > 0 && litLetters(e.sides[1]) < 3) {
			return nil, fmt.Errorf("%q has too little literal text: it would match anything", en)
		}
		if e.numArgs == 0 {
			c.exact[e.sides[0].exact] = e
			c.exact[e.sides[1].exact] = e
			continue
		}
		c.entries = append(c.entries, e)
	}
	// The entry with more literal text is the more specific one.
	sort.SliceStable(c.entries, func(i, j int) bool {
		if c.entries[i].litLen != c.entries[j].litLen {
			return c.entries[i].litLen > c.entries[j].litLen
		}
		return c.entries[i].key < c.entries[j].key
	})
	return c, nil
}

// Translate returns s in lang when it is a catalog message, else s itself.
func (c *Catalog) Translate(lang, s string) string {
	if !Supported(lang) || letters(s) < 2 || len(s) > 8<<10 {
		return s
	}
	key := lang + "\x00" + s
	c.mu.Lock()
	out, ok := c.cache[key]
	c.mu.Unlock()
	if ok {
		return out
	}
	out = c.translate(lang, s, 0)
	c.mu.Lock()
	if len(c.cache) >= cacheMax {
		c.cache = map[string]string{}
	}
	c.cache[key] = out
	c.mu.Unlock()
	return out
}

// whole translates s only when it is a message without arguments.
func (c *Catalog) whole(lang, s string) string {
	e, ok := c.exact[s]
	if !ok || !Supported(lang) {
		return s
	}
	if lang == ES {
		return e.sides[1].exact
	}
	return e.sides[0].exact
}

func (c *Catalog) translate(lang, s string, depth int) string {
	to := 0
	if lang == ES {
		to = 1
	}
	if e, ok := c.exact[s]; ok {
		return e.sides[to].exact
	}
	if depth > 3 {
		return s
	}
	for _, e := range c.entries {
		for from := range e.sides {
			sd := &e.sides[from]
			if !strings.HasPrefix(s, sd.prefix) || !strings.Contains(s, sd.needle) || !sd.mayMatch(s) {
				continue
			}
			m := sd.re().FindStringSubmatch(s)
			if m == nil {
				continue
			}
			args := make([]string, e.numArgs)
			for i, a := range sd.groups {
				if args[a] == "" {
					args[a] = m[i+1]
				}
			}
			var b strings.Builder
			for _, ch := range e.sides[to].chunks {
				switch {
				case ch.arg < 0:
					b.WriteString(ch.lit)
				case e.quoted[ch.arg]:
					b.WriteString(args[ch.arg])
				case ch.num && to == 1:
					b.WriteString(strings.Replace(args[ch.arg], ".", ",", 1))
				case ch.num:
					b.WriteString(strings.Replace(args[ch.arg], ",", ".", 1))
				default:
					b.WriteString(c.translate(lang, args[ch.arg], depth+1))
				}
			}
			return b.String()
		}
	}
	// Lists of messages joined with a newline, "; " or " · " translate piece by piece.
	for _, sep := range []string{"\n", "; ", " · "} {
		if parts := strings.Split(s, sep); len(parts) > 1 {
			for i, p := range parts {
				parts[i] = c.translate(lang, p, depth+1)
			}
			return strings.Join(parts, sep)
		}
	}
	return s
}
