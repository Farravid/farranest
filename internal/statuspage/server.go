// Package statuspage serves the public status page: one read-only HTML page
// about the monitors a person chose, on its own port. It shares nothing with
// the panel's handler: no session, no cookies, no API and no route that writes.
package statuspage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/netutil"

	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/uptime"
)

//go:embed page.html
var pageHTML string

//go:embed page.css
var pageCSS string

var pageTmpl = template.Must(template.New("page").Parse(pageHTML))

const (
	// cacheTTL bounds what anonymous traffic costs the hub: one reading of the
	// database per language in this time, however many visitors there are.
	cacheTTL = 20 * time.Second
	errorTTL = 5 * time.Second
	// maxConns is for the whole page. More wait in the kernel's queue and
	// never take file descriptors from the panel. There is no limit per
	// address: behind a proxy every visitor comes from the proxy's.
	maxConns = 100
)

type Server struct {
	Addr     string
	DB       *sql.DB
	Views    func() []uptime.View
	Settings func() settings.All
	Log      *slog.Logger

	files      map[string]file
	cssVersion string

	lnMu  sync.Mutex
	hs    *http.Server
	lnErr error

	cacheMu sync.Mutex
	cache   map[string]rendered
}

type file struct {
	body []byte
	ct   string
	csp  string
}

type rendered struct {
	body []byte // nil: it could not be made
	till time.Time
}

const pageCSP = "default-src 'none'; style-src 'self'; font-src 'self'; img-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// New prepares s with the web UI's files it reuses (farranest.StatusAssets).
func New(s *Server, assets fs.FS) (*Server, error) {
	files := map[string][]byte{}
	for path, name := range map[string]string{
		"/tokens.css":     "src/styles/tokens.css",
		"/icon.svg":       "public/icon.svg",
		"/font.woff2":     "src/assets/fonts/atkinson-hyperlegible-next-latin-wght-normal.woff2",
		"/font-ext.woff2": "src/assets/fonts/atkinson-hyperlegible-next-latin-ext-wght-normal.woff2",
	} {
		b, err := fs.ReadFile(assets, name)
		if err != nil {
			return nil, err
		}
		files[path] = b
	}
	tokens, err := systemTheme(string(files["/tokens.css"]))
	if err != nil {
		return nil, err
	}
	css := []byte(tokens + pageCSS)
	sum := sha256.Sum256(css)
	s.cssVersion = hex.EncodeToString(sum[:6])
	s.files = map[string]file{
		"/style.css":      {css, "text/css; charset=utf-8", pageCSP},
		"/font.woff2":     {files["/font.woff2"], "font/woff2", pageCSP},
		"/font-ext.woff2": {files["/font-ext.woff2"], "font/woff2", pageCSP},
		// The icon picks its colors for the browser's theme in its own <style>.
		"/icon.svg": {files["/icon.svg"], "image/svg+xml", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'"},
	}
	s.cache = map[string]rendered{}
	return s, nil
}

// systemTheme makes the panel's dark palette follow the browser: the page has
// no script to set data-theme.
func systemTheme(tokens string) (string, error) {
	const sel = ":root[data-theme='dark'] {"
	before, rest, ok := strings.Cut(tokens, sel)
	block, after, ok2 := strings.Cut(rest, "\n}")
	if !ok || !ok2 {
		return "", errors.New("tokens.css has no dark palette")
	}
	return before + "@media (prefers-color-scheme: dark) {\n:root {" + block + "\n}\n}" + after, nil
}

// Apply opens or closes the port as the settings say, and forgets the cached
// page so a service just hidden is gone from the next request.
func (s *Server) Apply() {
	s.lnMu.Lock()
	defer s.lnMu.Unlock()
	s.cacheMu.Lock()
	clear(s.cache)
	s.cacheMu.Unlock()
	on := s.Settings().StatusPage.Enabled
	switch {
	case on && s.hs == nil:
		ln, err := net.Listen("tcp", s.Addr)
		if s.lnErr = err; err != nil {
			s.Log.Error("public status page", "addr", s.Addr, "err", err)
			return
		}
		s.hs = s.httpServer()
		s.Log.Info("public status page listening", "addr", ln.Addr().String())
		go s.hs.Serve(netutil.LimitListener(ln, maxConns))
	case !on:
		s.lnErr = nil
		if s.hs != nil {
			s.hs.Close()
			s.hs = nil
			s.Log.Info("public status page closed")
		}
	}
}

func (s *Server) httpServer() *http.Server {
	return &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      15 * time.Second,
		// Short, so idle connections do not hold the places of maxConns.
		IdleTimeout:    5 * time.Second,
		MaxHeaderBytes: 8 << 10,
		// net/http would answer "OPTIONS *" itself, without the handler's headers.
		DisableGeneralOptionsHandler: true,
		// What a stranger sends must not fill the log.
		ErrorLog: slog.NewLogLogger(s.Log.Handler(), slog.LevelDebug),
	}
}

// Close frees the port when Farranest stops.
func (s *Server) Close() {
	s.lnMu.Lock()
	defer s.lnMu.Unlock()
	if s.hs != nil {
		s.hs.Close()
		s.hs = nil
	}
}

// Listening reports whether the port is open and, if it could not be, why.
func (s *Server) Listening() (bool, error) {
	s.lnMu.Lock()
	defer s.lnMu.Unlock()
	return s.hs != nil, s.lnErr
}

func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", pageCSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("X-Robots-Tag", "noindex, nofollow")
		h.Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			h.Set("Connection", "close")
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.ContentLength != 0 {
			h.Set("Connection", "close")
			http.Error(w, "No body expected", http.StatusRequestEntityTooLarge)
			return
		}
		if f, ok := s.files[r.URL.Path]; ok {
			h.Set("Content-Type", f.ct)
			h.Set("Content-Security-Policy", f.csp)
			h.Set("Cache-Control", "public, max-age=86400")
			w.Write(f.body)
			return
		}
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		h.Set("Vary", "Accept-Language")
		lang := r.URL.Query().Get("lang")
		if !l10n.Supported(lang) {
			lang = l10n.AcceptLang(r)
		}
		body := s.render(lang)
		if body == nil {
			h.Set("Retry-After", "30")
			http.Error(w, text(lang, "The status is not available right now. Try again in a moment."), http.StatusServiceUnavailable)
			return
		}
		h.Set("Content-Type", "text/html; charset=utf-8")
		w.Write(body)
	})
}

// render returns the page from the cache or makes it. The lock is held while
// making it, so a burst of visitors costs one reading and not one each.
func (s *Server) render(lang string) []byte {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	now := time.Now()
	if c, ok := s.cache[lang]; ok && now.Before(c.till) {
		return c.body
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var b bytes.Buffer
	conf := s.Settings()
	err := errors.New("the page is off")
	if conf.StatusPage.Enabled {
		var p page
		if p, err = s.build(ctx, conf, lang, now); err == nil {
			err = pageTmpl.Execute(&b, p)
		}
	}
	if err != nil {
		s.Log.Warn("public status page", "err", err)
		s.cache[lang] = rendered{nil, now.Add(errorTTL)}
		return nil
	}
	s.cache[lang] = rendered{b.Bytes(), now.Add(cacheTTL)}
	return b.Bytes()
}

// CreatedAt is when each monitor was created, by id.
func CreatedAt(ctx context.Context, db *sql.DB) (map[int64]time.Time, error) {
	rows, err := db.QueryContext(ctx, `SELECT id,created_at FROM monitors WHERE deleted_at IS NULL`)
	if err != nil {
		return nil, fmt.Errorf("monitors: %w", err)
	}
	defer rows.Close()
	out := map[int64]time.Time{}
	for rows.Next() {
		var id, at int64
		if err := rows.Scan(&id, &at); err != nil {
			return nil, err
		}
		out[id] = time.UnixMilli(at)
	}
	return out, rows.Err()
}

// Current reports whether it still means the monitor a person chose: the
// monitor exists and was already there when it was chosen.
func Current(it settings.StatusItem, created map[int64]time.Time) bool {
	at, ok := created[it.MonitorID]
	return ok && !at.After(it.Since)
}
