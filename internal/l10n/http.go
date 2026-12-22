package l10n

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"slices"
	"strings"
)

// CookieName is the cookie the web sets with the language it shows.
const CookieName = "farranest_lang"

// Lang is the language a request asks for: the web's cookie, else the
// browser's first language, else English.
func Lang(r *http.Request) string {
	if c, err := r.Cookie(CookieName); err == nil {
		if Supported(c.Value) {
			return c.Value
		}
		return EN
	}
	return AcceptLang(r)
}

// AcceptLang is the browser's first language, else English.
func AcceptLang(r *http.Request) string {
	first, _, _ := strings.Cut(r.Header.Get("Accept-Language"), ",")
	first, _, _ = strings.Cut(strings.TrimSpace(first), ";")
	first, _, _ = strings.Cut(first, "-")
	if strings.EqualFold(first, ES) {
		return ES
	}
	return EN
}

// messageKeys are the JSON keys whose strings are messages the server writes:
// check and incident messages, update steps, audit and review summaries,
// errors. The middleware translates the strings under these keys and leaves
// every other string alone, so names, hosts, paths, notes, labels, logs and
// whatever a person typed or a machine reported reach the web as they are,
// even when one happens to equal a catalog message.
//
// A key goes here only when every endpoint uses it for server messages.
// Keys that are a message in one place and data in another ("title",
// "reason", "description", "label") are asked for by the handler that
// writes them, with Keys.
var messageKeys = map[string]bool{
	"message":     true,
	"lastMessage": true,
	"error":       true,
	"statusText":  true,
	"diagnosis":   true,
	"summary":     true,
	"breaking":    true,
	"migrations":  true,
	"autoFrom":    true,
	"purpose":     true,
	"when":        true,
	"toolsNote":   true,
}

// aiKeys are the messageKeys that an AI model fills in an object it wrote.
var aiKeys = map[string]bool{"summary": true, "breaking": true, "migrations": true}

// byAI: an AI model wrote the texts of this object: a map run or an assessment
// ("by": "ai"), or a diagnosis, which says its model. They stay as the model
// wrote them: matched against the catalog's formats, a sentence in the other
// language came out with words of both.
func byAI(o map[string]any) bool {
	model, _ := o["model"].(string)
	return o["by"] == "ai" || (model != "" && o["by"] == nil)
}

// aiText leaves v, a text or a list of them, as an AI model wrote it. Only a
// text that is a whole catalog message changes: the demo's pretend AI.
func (t *jsonWalk) aiText(v any) any {
	switch x := v.(type) {
	case string:
		if out := t.c.whole(t.lang, x); out != x {
			t.changed = true
			return out
		}
	case []any:
		for i := range x {
			x[i] = t.aiText(x[i])
		}
	}
	return v
}

// reusedText is a diagnosis given again: "Same as at 15:04: " in the hub's
// words, then what the model wrote.
func (t *jsonWalk) reusedText(v any) any {
	s, _ := v.(string)
	head, text, ok := strings.Cut(s, ": ")
	if !ok {
		return v
	}
	if out := t.c.Translate(t.lang, head) + ": " + text; out != s {
		t.changed = true
		return out
	}
	return v
}

// nameKeys hold names. The server builds some of them as "<machine> · <what>"
// ("atlas · disk /srv > 90 %"); in those only the parts after the first are
// translated. A name without that shape is never translated.
var nameKeys = map[string]bool{"name": true, "monitorName": true}

type keysCtx struct{}

type extraKeys struct{ paths [][]string }

// Keys asks the middleware to translate, in this response, the strings under
// these JSON keys as well as messageKeys. A key may be a dotted path
// ("edges.label") that matches the last object keys on the way to the string;
// arrays don't count. Outside the middleware (MCP, Do) it does nothing.
func Keys(r *http.Request, keys ...string) {
	x, ok := r.Context().Value(keysCtx{}).(*extraKeys)
	if !ok {
		return
	}
	for _, k := range keys {
		x.paths = append(x.paths, strings.Split(k, "."))
	}
}

// Middleware translates the server's messages in JSON responses and in the
// JSON of server-sent events to the request's language (see messageKeys).
// Other content passes as is.
func (c *Catalog) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		x := &extraKeys{}
		r = r.WithContext(context.WithValue(r.Context(), keysCtx{}, x))
		tw := &writer{ResponseWriter: w, c: c, lang: Lang(r), status: http.StatusOK, extra: x}
		next.ServeHTTP(tw, r)
		tw.finish()
	})
}

const (
	modeUnset = iota
	modePass
	modeJSON
	modeSSE
)

type writer struct {
	http.ResponseWriter
	c      *Catalog
	lang   string
	mode   int
	status int
	buf    bytes.Buffer
	extra  *extraKeys
}

func (w *writer) WriteHeader(code int) {
	if w.mode != modeUnset {
		return
	}
	ct := w.Header().Get("Content-Type")
	switch {
	case strings.HasPrefix(ct, "application/json"):
		w.mode, w.status = modeJSON, code
		w.Header().Del("Content-Length")
		return
	case strings.HasPrefix(ct, "text/event-stream"):
		w.mode = modeSSE
	default:
		w.mode = modePass
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *writer) Write(p []byte) (int, error) {
	if w.mode == modeUnset {
		w.WriteHeader(http.StatusOK)
	}
	switch w.mode {
	case modeJSON:
		return w.buf.Write(p)
	case modeSSE:
		w.buf.Write(p)
		var out bytes.Buffer
		for {
			line, err := w.buf.ReadBytes('\n')
			if err != nil {
				// An incomplete line waits for the rest.
				rest := append([]byte(nil), line...)
				w.buf.Reset()
				w.buf.Write(rest)
				break
			}
			if data, ok := bytes.CutPrefix(line, []byte("data: ")); ok {
				line = append([]byte("data: "), append(bytes.TrimRight(w.c.translateJSON(w.lang, data, w.extra), "\n"), '\n')...)
			}
			out.Write(line)
		}
		if _, err := w.ResponseWriter.Write(out.Bytes()); err != nil {
			return 0, err
		}
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

func (w *writer) Flush() {
	if w.mode == modeJSON {
		return
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *writer) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

func (w *writer) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *writer) finish() {
	if w.mode != modeJSON {
		return
	}
	body := w.c.translateJSON(w.lang, w.buf.Bytes(), w.extra)
	w.ResponseWriter.WriteHeader(w.status)
	w.ResponseWriter.Write(body)
}

// translateJSON returns the JSON document b with its messages translated;
// b itself when nothing changed or it is not JSON.
func (c *Catalog) translateJSON(lang string, b []byte, x *extraKeys) []byte {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 || !strings.ContainsRune(`{[`, rune(trimmed[0])) {
		return b
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil || dec.More() {
		return b
	}
	t := &jsonWalk{c: c, lang: lang, x: x}
	v = t.walk(v, nil)
	if !t.changed {
		return b
	}
	var out bytes.Buffer
	if json.NewEncoder(&out).Encode(v) != nil {
		return b
	}
	return out.Bytes()
}

type jsonWalk struct {
	c       *Catalog
	lang    string
	x       *extraKeys
	changed bool
}

// walk translates the strings of v; path holds the object keys that lead to v.
func (t *jsonWalk) walk(v any, path []string) any {
	switch x := v.(type) {
	case string:
		if out := t.translate(x, path); out != x {
			t.changed = true
			return out
		}
	case []any:
		for i := range x {
			x[i] = t.walk(x[i], path)
		}
	case map[string]any:
		ai := byAI(x)
		for k := range x {
			switch {
			case ai && k == "summary" && x["model"] == "reused":
				x[k] = t.reusedText(x[k])
				continue
			case ai && aiKeys[k]:
				x[k] = t.aiText(x[k])
				continue
			}
			x[k] = t.walk(x[k], append(path[:len(path):len(path)], k))
		}
	}
	return v
}

func (t *jsonWalk) translate(s string, path []string) string {
	if len(path) == 0 {
		return s
	}
	key := path[len(path)-1]
	if messageKeys[key] || t.extra(path) {
		return t.c.Translate(t.lang, s)
	}
	if nameKeys[key] {
		parts := strings.Split(s, " · ")
		for i := 1; i < len(parts); i++ {
			parts[i] = t.c.Translate(t.lang, parts[i])
		}
		return strings.Join(parts, " · ")
	}
	return s
}

func (t *jsonWalk) extra(path []string) bool {
	if t.x == nil {
		return false
	}
	for _, p := range t.x.paths {
		if len(p) <= len(path) && slices.Equal(p, path[len(path)-len(p):]) {
			return true
		}
	}
	return false
}
