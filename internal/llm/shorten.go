package llm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

// jsonPart is a JSON value whose lists and texts can be cut.
type jsonPart struct {
	raw   string
	keys  []string // of an object, encoded, in their order
	items []*jsonPart
}

func parsePart(raw json.RawMessage) *jsonPart {
	p := &jsonPart{raw: string(raw)}
	d := json.NewDecoder(bytes.NewReader(raw))
	open, _ := d.Token()
	if open != json.Delim('{') && open != json.Delim('[') {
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
		p.items = append(p.items, parsePart(v))
	}
	return p
}

// newestLast are the lists whose end tells most.
var newestLast = map[string]bool{"lines": true, "events": true, "logTail": true}

// shorten makes a JSON object fit in maxToolText. Every field stays: only the
// lists and texts longer than some length are cut to it, the longest length
// with which the whole fits. A note after the object says what was cut. It
// gives false when that is not enough.
func shorten(text string) (string, bool) {
	if !strings.HasPrefix(text, "{") || !json.Valid([]byte(text)) {
		return "", false
	}
	root := parsePart(json.RawMessage(text))
	const least, room = 64, maxToolText - 100
	fits := func(most int) bool { s, _ := root.cut(most, "", ""); return len(s) <= room }
	if !fits(least) {
		return "", false
	}
	n := sort.Search(room-least, func(i int) bool { return !fits(least + i + 1) })
	s, notes := root.cut(least+n, "", "")
	var said []string
	for _, x := range notes {
		if !slices.Contains(said, x) {
			said = append(said, x)
		}
	}
	if len(said) > 4 {
		said = append(said[:4], "and others")
	}
	note := strings.Join(said, "; ")
	if len(note) > 280 {
		note = strings.ToValidUTF8(note[:280], "") + "…"
	}
	return s + "\n(Cut to fit: " + note + ". Ask for less if you need the rest.)", true
}

// cut writes p with no list or text longer than most bytes, and tells what it
// cut. path names p in the notes, and key is its last part.
func (p *jsonPart) cut(most int, path, key string) (string, []string) {
	if len(p.raw) <= most {
		return p.raw, nil
	}
	switch p.raw[0] {
	case '{':
		var b strings.Builder
		var notes []string
		b.WriteByte('{')
		for i, k := range p.keys {
			if i > 0 {
				b.WriteByte(',')
			}
			s, more := p.items[i].cut(most, strings.TrimPrefix(path+"."+k, "."), k)
			b.WriteString(quoted(k) + ":" + s)
			notes = append(notes, more...)
		}
		return b.String() + "}", notes
	case '[':
		var kept, notes []string
		size, end := 2, newestLast[key]
		for i := range p.items {
			if end {
				i = len(p.items) - 1 - i
			}
			// Half, so that one long text in an element does not leave it out.
			s, more := p.items[i].cut(most/2, path, key)
			if size += len(s) + 1; size > most {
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
			notes = append([]string{fmt.Sprintf("%s: the %s %d of %d", path, which, len(kept), len(p.items))}, notes...)
		}
		return "[" + strings.Join(kept, ",") + "]", notes
	case '"':
		var s string
		if json.Unmarshal([]byte(p.raw), &s) != nil {
			return p.raw, nil
		}
		all := utf8.RuneCountInString(s)
		for n := min(len(s), most); ; n = n * 9 / 10 {
			head := strings.ToValidUTF8(s[:n], "")
			if q := quoted(head + "…"); len(q) <= most || n == 0 {
				return q, []string{fmt.Sprintf("%s: the first %d of %d characters", path, utf8.RuneCountInString(head), all)}
			}
		}
	}
	return p.raw, nil // a number
}

func quoted(s string) string {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}
