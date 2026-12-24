package mcp

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/farravid/farranest/internal/discovery"
)

// said: the person wrote this name, whatever separates its words ("immich
// server" is immich-server), or without its accents. Neither a name under three
// letters nor a generic one counts, because anyone writes those without meaning it;
// nor one inside a longer name, of a container or service ("photos server" is not
// Photos) or unknown ("photos-old"); nor one that is only in what they quote.
func (w *world) said(name string) bool {
	if len(w.cs.Said) == 0 || utf8.RuneCountInString(strings.TrimSpace(name)) < 3 || generic(name) {
		return false
	}
	if w.names == nil {
		for _, c := range w.ctrs() {
			w.names = append(w.names, split(c.Name))
		}
		for _, s := range append(w.svcs(), w.archivedSvcs()...) {
			w.names = append(w.names, split(s.Name))
		}
	}
	n := split(name)
	var longer [][]string
	for _, o := range w.names {
		if len(o.words) > len(n.words) && len(places(o.plain, n.plain)) > 0 {
			longer = append(longer, o.plain)
		}
	}
	return slices.ContainsFunc(w.wrote(), func(m message) bool {
		// In the whole message too: what is taken out of it must not leave a
		// shorter name behind.
		return m.whole.has(n, longer) && (m.own.has(n, longer) ||
			slices.ContainsFunc(m.quoted, func(q text) bool { return len(q.words) == len(n.words) && len(n.in(q)) > 0 }))
	})
}

// has: the name is here and is not part of a longer one, not even of one that
// goes across the end of a line.
func (t text) has(n text, longer [][]string) bool {
	return slices.ContainsFunc(n.in(t), func(i int) bool {
		end := i + len(n.words)
		return !t.joined[i] && !t.joined[end] && !slices.ContainsFunc(longer, func(o []string) bool {
			return slices.ContainsFunc(places(t.plain, o), func(j int) bool { return j <= i && end <= j+len(o) })
		})
	})
}

// in is where t has this name, with its accents or without them. The other way
// round it is another word: the Spanish for "how" does not name Como.
func (n text) in(t text) (at []int) {
	for _, i := range places(t.plain, n.plain) {
		if n.fits(t, i) {
			at = append(at, i)
		}
	}
	return at
}

func (n text) fits(t text, i int) bool {
	for k, word := range n.words {
		if got := t.words[i+k]; got != word && got != n.plain[k] || k > 0 && t.apart[i+k] && !n.apart[k] {
			return false
		}
	}
	return true
}

func sameName(a, b string) bool { return slices.Equal(split(a).plain, split(b).plain) }

// saidAddress: the person wrote this whole address. Unlike a name, it is compared to the
// letter: a page read during the turn must not get data out inside a longer one.
func (w *world) saidAddress(address string) bool {
	bare := func(s string) string {
		s = strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
		return strings.TrimRight(s, "/")
	}
	around := func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '/' } // quotes, brackets, a full stop
	want := bare(address)
	in := func(said string) bool {
		return slices.ContainsFunc(strings.Fields(said), func(word string) bool {
			return bare(strings.TrimFunc(word, around)) == want
		})
	}
	return want != "" && slices.ContainsFunc(w.wrote(), func(m message) bool { return in(m.text) && in(m.ownText) })
}

// incidentNumber is "incident 12", up to what follows. What may follow is short on
// purpose: "the incident 12 minutes ago", "12:30" or "12 de marzo" are not incident 12.
var incidentNumber = regexp.MustCompile(`(?:^|[^\p{L}\p{N}_-])(incident|incidencia)[ \t]+(?:(?:number|numero)[ \t]+|nº[ \t]*|#)?(\d+)` +
	`(?:[.,;:!?)]*(?:[ \t]*(?:\n|$)|[.,;:!?)][ \t])|[ \t]+(?:for|until|because|please|is|durante|hasta|porque|por[ \t]+favor|esta)(?:[^\p{L}\p{N}]|$))`) // spanish:ok what a person writes

// incidentSaid: the person named the incident by its number, and nothing else is
// called that.
func (w *world) incidentSaid(id string) bool {
	in := func(s string) bool {
		return slices.ContainsFunc(incidentNumber.FindAllStringSubmatch(fold(strings.ToLower(s)), -1), func(m []string) bool { return m[2] == id })
	}
	if !slices.ContainsFunc(w.wrote(), func(m message) bool { return in(m.text) && in(m.ownText) }) {
		return false
	}
	w.said("incident " + id) // reads the names
	w.theCase()
	called := func(n text) bool {
		return len(places(n.plain, []string{"incident", id})) > 0 || len(places(n.plain, []string{"incidencia", id})) > 0
	}
	return !slices.ContainsFunc(w.names, called) && !slices.ContainsFunc(w.monNames, func(n string) bool { return called(split(n)) })
}

// message is something the person wrote.
type message struct {
	text, ownText string
	whole, own    text   // own: without what they quote
	quoted        []text // what is between quotes, which may be just a name
}

func (w *world) wrote() []message {
	if w.messages == nil {
		for _, s := range w.cs.Said {
			own, quoted := ownWords(s)
			m := message{text: s, ownText: own, whole: split(s), own: split(own)}
			for _, q := range quoted {
				m.quoted = append(m.quoted, split(q))
			}
			w.messages = append(w.messages, m)
		}
	}
	return w.messages
}

const (
	months = `jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec|ene|abr|ago|dic`
	levels = `trace|debug|info|notice|warn|warning|error|err|fatal|critical|panic`
)

var (
	fenced = regexp.MustCompile("(?s)```.*?(?:```|$)|(?m:^[ \\t]*)~~~.*?(?:~~~|$)")
	// Between quotes or as code, with a space inside: a single word is a name, or
	// not, as without them.
	quotes = regexp.MustCompile("`[^`]+`|\"[^\"]+\"|“[^”]+”|«[^»]+»|(?:^|[\\s(¿¡])'[^'\\n]+'") // spanish:ok the opening marks before a quote
	// pasted are the lines that nobody writes in a chat: a quote of a message, a
	// date and an hour or a level first, fields, JSON, compose's logs, a web server's, the list
	// of containers, a terminal. "Error: grafana is down" may be either: a log.
	pasted = regexp.MustCompile(`(?i)^[ \t]*(?:>|\$ |[{\[]*"[^"]*"[ \t]*:|[\w.@-]+[ \t]+\| ` +
		`|[(\[<]*\d{1,4}[-/.]\d{1,2}[-/.]\d{1,4},?[T \t]+\d{1,2}:\d\d|[(\[<]*\d\d:\d\d:\d\d` +
		`|[(\[<]*(?:` + months + `)[a-z]*\.?[ \t]+\d{1,2},?[ \t]+(?:\d{4}[ \t]+)?\d\d:\d\d` +
		`|[(\[<]*(?:` + levels + `)[ \t]*[\[\])>:|=]|(?-i:TRACE|DEBUG|INFO|NOTICE|WARN|WARNING|ERROR|ERR|FATAL|CRITICAL|PANIC)[ \t]` +
		`|traceback |[a-z_.]+=\S+[ \t]+[a-z_.]+=|\[?[\w.-]+@[\w.-]+(?::|[ \t][^\n#$%]*[#$%])|\d{1,3}(?:\.\d{1,3}){3}[ \t]+-[ \t]|container id[ \t]|[0-9a-f]{12}[ \t])`)
	// The apostrophe of "isn't" does not close a quote.
	apostrophe = regexp.MustCompile(`(?i)(\pL)'((?:t|s|re|ve|ll|d|m)\b)`)
)

// ownWords takes out of a message what the person pastes with a sign that it is
// somebody else's, and gives apart what is between quotes. In doubt it goes out: what
// is left decides what may be done without asking.
func ownWords(s string) (own string, quoted []string) {
	const gap = " . " // where a phrase ends
	s = fenced.ReplaceAllString(strings.ReplaceAll(s, "\r\n", "\n"), gap)
	lines := strings.Split(s, "\n")
	below := false
	for i, l := range lines {
		// An indented line goes on with the one above: the rest of an error.
		if pasted.MatchString(l) || below && strings.TrimLeft(l, " \t") != l {
			lines[i], below = gap, true
		} else {
			below = false
		}
	}
	own = quotes.ReplaceAllStringFunc(apostrophe.ReplaceAllString(strings.Join(lines, "\n"), "$1’$2"), func(q string) string {
		in := strings.TrimSpace(strings.Trim(strings.TrimLeft(q, " \t\n(¿¡"), "`\"“”«»'")) // spanish:ok the same marks
		if !strings.ContainsFunc(in, unicode.IsSpace) {
			return q
		}
		quoted = append(quoted, in)
		return gap
	})
	return own, quoted
}

// fold takes the accents off, but not the tilde of an n, which makes another letter.
func fold(s string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(s) {
		if !unicode.Is(unicode.Mn, r) || r == '\u0303' {
			b.WriteRune(r)
		}
	}
	return norm.NFC.String(b.String())
}

// text is something written, as its words in lower case. An empty word is where
// a phrase ends: no name goes across it.
type text struct {
	words []string
	plain []string // without accents
	// joined[i]: a hyphen, underscore or dot makes words i-1 and i one name.
	joined []bool
	// apart[i]: a hyphen between spaces or the end of a line is before word i. A
	// name goes across it only if it is written so.
	apart []bool
}

func split(s string) (t text) {
	defer func() {
		for _, p := range t.words {
			f := fold(p)
			if f == "" {
				f = p // the mark alone that goes behind some emoji: not the end of a phrase
			}
			t.plain = append(t.plain, f)
		}
	}()
	inWord := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) }
	for s = norm.NFC.String(strings.ToLower(s)); ; {
		i := strings.IndexFunc(s, inWord)
		if i < 0 {
			i = len(s)
		}
		sep := s[:i]
		t.joined = append(t.joined, sep == "." || strings.ContainsAny(sep, "-_\u2010\u2011\u2012\u2013\u2212\ufe63\uff0d") && !strings.ContainsFunc(sep, unicode.IsSpace))
		t.apart = append(t.apart, separates(sep))
		if s = s[i:]; s == "" {
			t.joined[0], t.joined[len(t.joined)-1] = false, false
			return t
		}
		i = strings.IndexFunc(s, func(r rune) bool { return !inWord(r) })
		if i < 0 {
			i = len(s)
		}
		if len(t.words) > 0 && endsPhrase(sep) {
			t.words, t.joined = append(t.words, ""), append(t.joined, false)
			t.apart = append(t.apart, false)
		}
		t.words, s = append(t.words, s[:i]), s[i:]
	}
}

// separates: a hyphen or a dash between spaces, or the end of a line.
func separates(sep string) bool {
	between := strings.TrimLeftFunc(sep, unicode.IsSpace)
	return strings.Contains(sep, "\n") || between != sep && strings.TrimRightFunc(between, unicode.IsSpace) != between &&
		strings.ContainsAny(between, "-\u2010\u2011\u2012\u2013\u2014\u2015\u2212\ufe63\uff0d")
}

// endsPhrase: a dot or a colon only does before a space, because names and ids have
// them inside ("app.v2", "1:jellyfin").
func endsPhrase(sep string) bool {
	return strings.ContainsAny(sep, ",;!?…") || strings.ContainsAny(sep, ".:") && strings.ContainsFunc(sep, unicode.IsSpace)
}

// places is every place where these words are together, in order.
func places(words, some []string) (at []int) {
	for i := 0; i+len(some) <= len(words); i++ {
		if slices.Equal(words[i:i+len(some)], some) {
			at = append(at, i)
		}
	}
	return at
}

// genericWords are names of things that are also everyday words, besides those
// that discovery knows as compose services.
var genericWords = []string{"docker", "containerd", "podman", "proxy", "cache", "database", "worker", "monitor", "service", "container",
	"machine", "host", "network", "backup", "backups", "local", "remote", "data", "test", "prod", "dev", "home", "site",
	"servidor", "servicio", "contenedor", "red", "copia", "copias", "datos", "prueba"}

// generic: every part of the name is an everyday word or a number.
func generic(name string) bool {
	return !slices.ContainsFunc(split(name).plain, func(p string) bool {
		_, err := strconv.Atoi(p)
		return p != "" && err != nil && !discovery.GenericName(p) && !slices.Contains(genericWords, p)
	})
}
