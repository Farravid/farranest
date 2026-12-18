package l10n

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"net/http"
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
	first, _, _ := strings.Cut(r.Header.Get("Accept-Language"), ",")
	first, _, _ = strings.Cut(strings.TrimSpace(first), ";")
	first, _, _ = strings.Cut(first, "-")
	if strings.EqualFold(first, ES) {
		return ES
	}
	return EN
}

// Middleware translates the strings of JSON responses and of the JSON in
// server-sent events to the request's language. Other content passes as is.
func (c *Catalog) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tw := &writer{ResponseWriter: w, c: c, lang: Lang(r), status: http.StatusOK}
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
				line = append([]byte("data: "), append(bytes.TrimRight(w.c.translateJSON(w.lang, data), "\n"), '\n')...)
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
	body := w.c.translateJSON(w.lang, w.buf.Bytes())
	w.ResponseWriter.WriteHeader(w.status)
	w.ResponseWriter.Write(body)
}

// translateJSON returns the JSON document b with its strings translated;
// b itself when nothing changed or it is not JSON.
func (c *Catalog) translateJSON(lang string, b []byte) []byte {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 || !strings.ContainsRune(`{["`, rune(trimmed[0])) {
		return b
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil || dec.More() {
		return b
	}
	changed := false
	v = c.walk(lang, v, &changed)
	if !changed {
		return b
	}
	var out bytes.Buffer
	if json.NewEncoder(&out).Encode(v) != nil {
		return b
	}
	return out.Bytes()
}

func (c *Catalog) walk(lang string, v any, changed *bool) any {
	switch x := v.(type) {
	case string:
		if t := c.Translate(lang, x); t != x {
			*changed = true
			return t
		}
	case []any:
		for i := range x {
			x[i] = c.walk(lang, x[i], changed)
		}
	case map[string]any:
		for k := range x {
			x[k] = c.walk(lang, x[k], changed)
		}
	}
	return v
}
