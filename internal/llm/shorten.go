package llm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// jsonPart is a JSON value whose lists and texts can be cut.
type jsonPart struct {
	raw   string
	keys  []string // of an object, encoded, in their order
	items []*jsonPart
}

// parsePart keeps a copy of the JSON under each level, so below maxDepth a value
// is not opened.
func parsePart(raw json.RawMessage, depth int) *jsonPart {
	const maxDepth = 32
	p := &jsonPart{raw: string(raw)}
	d := json.NewDecoder(bytes.NewReader(raw))
	open, _ := d.Token()
	if open != json.Delim('{') && open != json.Delim('[') || depth == maxDepth {
		return p
	}
	for d.More() {
		if open == json.Delim('{') {
			k, err := d.Token()
			if err != nil {
				return p
			}
			p.keys = append(p.keys, k.(string))
		}
		var v json.RawMessage
		if d.Decode(&v) != nil {
			return p
		}
		p.items = append(p.items, parsePart(v, depth+1))
	}
	return p
}

// newestLast are the lists of plain texts whose end tells most.
var newestLast = map[string]bool{"lines": true, "logTail": true}

// keepEnd says whether a list called key grows towards the newest, which is
// what tells most. The same name comes in both orders (a disk's history and the
// one of its packages), so the times of its elements decide, if they have any.
func (p *jsonPart) keepEnd(key string) bool {
	if n := len(p.items); n > 1 {
		if a, b := p.items[0].time(), p.items[n-1].time(); a != "" && b != "" && a != b {
			// Of numbers, the one with more digits is larger.
			return len(a) < len(b) || len(a) == len(b) && a < b
		}
	}
	return newestLast[key]
}

func (p *jsonPart) time() string {
	for i, k := range p.keys {
		switch k {
		case "t", "at", "time", "start", "startedAt":
			raw := p.items[i].raw
			if t := ""; json.Unmarshal([]byte(raw), &t) == nil {
				if at, err := time.Parse(time.RFC3339, t); err == nil {
					return strconv.FormatInt(at.UnixNano(), 10)
				}
				return ""
			}
			if strings.Trim(raw, "0123456789") == "" {
				return raw
			}
		}
	}
	return ""
}

// limits are the most bytes of a list or a text, and the most fields of an object.
type limits struct{ size, fields int }

// shorten makes a JSON value fit in maxToolText. Every field stays: only the
// lists and texts longer than some length are cut to it, the longest length
// with which the whole fits. Only an object with too many fields loses some. A
// note after it says what was cut. It gives false when that is not enough.
func shorten(text string) (string, bool) {
	if text == "" || text[0] != '{' && text[0] != '[' || !json.Valid([]byte(text)) {
		return "", false
	}
	root := parsePart(json.RawMessage(text), 0)
	const least, most, room = 64, maxToolText - 100, maxToolText - 100
	fits := func(l limits) bool { s, _ := root.cut(l, "", ""); return len(s) <= room }
	l := limits{least, math.MaxInt}
	if fits(l) {
		l.size += sort.Search(most-least, func(i int) bool { return !fits(limits{least + i + 1, l.fields}) })
	} else {
		l.fields = sort.Search(room, func(i int) bool { return !fits(limits{least, i + 1}) })
		if l.fields == 0 {
			return "", false
		}
	}
	s, notes := root.cut(l, "", "")
	var said []string
	for _, x := range notes {
		if !slices.Contains(said, x) {
			said = append(said, x)
		}
	}
	if len(said) > 4 {
		said = append(said[:4], "and others")
	}
	note := stripMarkers(strings.Join(said, "; ")) // it names fields, whose names may come from outside
	if len(note) > 280 {
		note = strings.ToValidUTF8(note[:280], "") + "…"
	}
	return s + "\n(Cut to fit: " + note + ". Ask for less if you need the rest.)", true
}

// cut writes p within the limits, and tells what it cut. path names p in the
// notes, and key is its last part.
func (p *jsonPart) cut(l limits, path, key string) (string, []string) {
	if len(p.raw) <= l.size {
		return p.raw, nil
	}
	name := path
	if name == "" {
		name = "all"
	}
	switch p.raw[0] {
	case '{':
		var b strings.Builder
		var notes []string
		b.WriteByte('{')
		for i, k := range p.keys {
			if i == l.fields {
				notes = append([]string{fmt.Sprintf("%s: the first %d of %d fields", name, i, len(p.keys))}, notes...)
				break
			}
			if i > 0 {
				b.WriteByte(',')
			}
			s, more := p.items[i].cut(l, strings.TrimPrefix(path+"."+k, "."), k)
			b.WriteString(quoted(k) + ":" + s)
			notes = append(notes, more...)
		}
		return b.String() + "}", notes
	case '[':
		var kept, notes []string
		size, end := 2, p.keepEnd(key)
		for i := range p.items {
			if end {
				i = len(p.items) - 1 - i
			}
			// Half, so that one long text in an element does not leave it out.
			// The first one stays whatever it takes: an empty list tells nothing.
			in := limits{l.size / 2, l.fields}
			s, more := p.items[i].cut(in, path, key)
			for len(kept) == 0 && size+len(s)+1 > l.size && in.size > 8 {
				in.size /= 2
				s, more = p.items[i].cut(in, path, key)
			}
			if size += len(s) + 1; size > l.size {
				break
			}
			kept, notes = append(kept, s), append(notes, more...)
		}
		which := "first"
		if end {
			which = "last"
			slices.Reverse(kept)
		}
		if len(kept) < len(p.items) {
			notes = append([]string{fmt.Sprintf("%s: the %s %d of %d", name, which, len(kept), len(p.items))}, notes...)
		}
		return "[" + strings.Join(kept, ",") + "]", notes
	case '"':
		var s string
		if json.Unmarshal([]byte(p.raw), &s) != nil {
			return p.raw, nil
		}
		// Both ends: the error is often in the last lines.
		all := utf8.RuneCountInString(s)
		for n := min(len(s), l.size); ; n = n * 9 / 10 {
			head, tail := strings.ToValidUTF8(s[:n/2], ""), strings.ToValidUTF8(s[len(s)-n/2:], "")
			if q := quoted(head + " … " + tail); len(q) <= l.size || n == 0 {
				return q, []string{fmt.Sprintf("%s: the first %d and last %d of %d characters", name, utf8.RuneCountInString(head), utf8.RuneCountInString(tail), all)}
			}
		}
	}
	return p.raw, nil // a number
}

// quoted leaves < and > escaped, as the hub sends them: a text could close the
// mark of untrusted data with them, and stripMarkers has already passed.
func quoted(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
