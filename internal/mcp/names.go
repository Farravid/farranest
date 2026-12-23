package mcp

import (
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/farravid/farranest/internal/discovery"
)

// said: the person wrote this name, whatever separates its words ("immich
// server" is immich-server). Neither a name under three letters nor a generic one
// counts, because anyone writes those without meaning it; nor one inside a longer
// name, of a container or service ("photos server" is not Photos) or unknown
// ("photos-old").
func (w *world) said(name string) bool {
	if len(w.cs.Said) == 0 || utf8.RuneCountInString(strings.TrimSpace(name)) < 3 || generic(name) {
		return false
	}
	if w.texts == nil {
		for _, t := range w.cs.Said {
			w.texts = append(w.texts, split(t))
		}
		for _, c := range w.ctrs() {
			w.names = append(w.names, split(c.Name).words)
		}
		for _, s := range append(w.svcs(), w.archivedSvcs()...) {
			w.names = append(w.names, split(s.Name).words)
		}
	}
	n := split(name).words
	var longer [][]string
	for _, o := range w.names {
		if len(o) > len(n) && len(places(o, n)) > 0 {
			longer = append(longer, o)
		}
	}
	return slices.ContainsFunc(w.texts, func(t text) bool {
		return slices.ContainsFunc(places(t.words, n), func(i int) bool {
			end := i + len(n)
			return !t.joined[i] && !t.joined[end] && !slices.ContainsFunc(longer, func(o []string) bool {
				return slices.ContainsFunc(places(t.words, o), func(j int) bool { return j <= i && end <= j+len(o) })
			})
		})
	})
}

func sameName(a, b string) bool { return slices.Equal(split(a).words, split(b).words) }

// wrote: the person wrote this whole address. Unlike a name, it is compared to the
// letter: a page read during the turn must not get data out inside a longer one.
func (w *world) wrote(address string) bool {
	bare := func(s string) string {
		s = strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
		return strings.TrimRight(s, "/")
	}
	around := func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '/' } // quotes, brackets, a full stop
	want := bare(address)
	return want != "" && slices.ContainsFunc(w.cs.Said, func(said string) bool {
		return slices.ContainsFunc(strings.Fields(said), func(word string) bool {
			return bare(strings.TrimFunc(word, around)) == want
		})
	})
}

// text is something written, as its words in lower case. An empty word is where
// a phrase ends: no name goes across it.
type text struct {
	words []string
	// joined[i]: a hyphen, underscore or dot makes words i-1 and i one name.
	joined []bool
}

func split(s string) text {
	inWord := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) }
	var t text
	for s = strings.ToLower(s); ; {
		i := strings.IndexFunc(s, inWord)
		if i < 0 {
			i = len(s)
		}
		sep := s[:i]
		t.joined = append(t.joined, sep == "." || strings.ContainsAny(sep, "-_\u2010\u2011\u2012\u2013\u2212\ufe63\uff0d") && !strings.ContainsFunc(sep, unicode.IsSpace))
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
		}
		t.words, s = append(t.words, s[:i]), s[i:]
	}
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
	return !slices.ContainsFunc(split(name).words, func(p string) bool {
		_, err := strconv.Atoi(p)
		return p != "" && err != nil && !discovery.GenericName(p) && !slices.Contains(genericWords, p)
	})
}
