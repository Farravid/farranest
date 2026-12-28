// Package httpapi exposes Farranest's JSON API, the SSE stream and the embedded UI.
package httpapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"github.com/farravid/farranest/internal/appedit"
	"github.com/farravid/farranest/internal/diagrams"
	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/housereview"
	"github.com/farravid/farranest/internal/pilotgate"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/auth"
	"github.com/farravid/farranest/internal/backup"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/config"
	"github.com/farravid/farranest/internal/configfile"
	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/dockerapi"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/knowledge"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/memory"
	"github.com/farravid/farranest/internal/network"
	"github.com/farravid/farranest/internal/newversion"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/outside"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/proxmox"
	"github.com/farravid/farranest/internal/report"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/statuspage"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/updates"
	"github.com/farravid/farranest/internal/uptime"
	"github.com/farravid/farranest/internal/widgets"
)

type Server struct {
	// Stopping is done when the hub is shutting down. It ends the live streams,
	// which never end on their own: without it every open tab would make the
	// shutdown wait for its whole limit. Set before Handler.
	Stopping  context.Context
	remMu     sync.Mutex                      // serializes the count and record of fix attempts
	linkable  atomic.Pointer[map[string]bool] // local containers the last LinkProxyRoutes could give a card; nil before the first one
	Cfg       *config.Config
	Store     *store.Store
	Settings  *settings.Service
	Auth      *auth.Manager
	Audit     *audit.Log
	Hub       *events.Hub
	Engine    *uptime.Engine
	Discovery *discovery.Runner
	// HandsOff is what a person marked for nothing to change without asking.
	HandsOff  *handsoff.Marks
	Notify    *notify.Dispatcher
	Out       *outbound.Registry
	Weather   *widgets.Weather
	Machines  *widgets.Machines
	diagnoser diagnoser
	Docker    *dockerapi.Client
	// Prune is the prune-only socket proxy (nil: prune unavailable).
	Prune *dockerapi.Client
	Fleet *fleet.Fleet
	// Network is phase 4 (devices and farranest-scanner); nil hides its routes.
	Network *network.Service
	// Updates is phase 5; nil hides its routes.
	Updates *updates.Manager
	// Edits changes the files of apps; nil hides its routes.
	Edits *appedit.Manager
	// Agents are the AI agents' profiles; nil hides their routes.
	// AgentTools lists the MCP tools a caller can use (the chat agent's).
	Agents     *perfiles.Store
	AgentTools func(caller.Caller) []string
	// TestAI makes the short call of "Test" to a connection of Settings ›
	// AI, through the AI gate (nil: the route answers that it can't).
	TestAI func(ctx context.Context, c settings.AIConn) settings.AITest
	Review *review.Store
	// Backup makes copies of Farranest's own database; nil hides its routes.
	Backup *backup.Auto
	// Report writes and sends the monthly report.
	Report *report.Monthly
	// Map is the homelab map's diagrams; nil hides its routes.
	Map *diagrams.Service
	// Outside nil hides its routes.
	Outside *outside.Service
	// HouseReview nil hides its routes.
	HouseReview *housereview.Service
	// Pilot is the autopilot's gate (phase 8): flows that act on their own
	// ask it first. Nil: they act as before.
	Pilot pilotgate.Gate
	// Proxmox reads a Proxmox VE cluster; nil hides its routes.
	Proxmox *proxmox.Service
	// Knowledge is the docs and skills the assistants look up; nil hides its routes.
	Knowledge *knowledge.Store
	// Memory is the notes of what fixed each problem; nil hides its routes.
	Memory *memory.Memory
	// StatusPage is the public status page and its own port; nil hides its settings.
	StatusPage *statuspage.Server
	// ConfigFile applies the YAML configuration file; nil hides its routes.
	ConfigFile *configfile.Service
	Dist       fs.FS
	// AgentScript returns the embedded install.sh.
	AgentScript func(name string) ([]byte, error)
	Version     string
	// NewVersion looks for a newer release when the person turned it on; nil hides the answer.
	NewVersion *newversion.Checker
	Log        *slog.Logger

	hasUsers    atomic.Bool
	proxyWarned atomic.Int64 // when the last wrong proxy secret was logged (Unix seconds)

	extra     []Route
	mounted   []Route
	buildOnce sync.Once
	handler   http.Handler
	mux       *http.ServeMux
	// Remediation verification: after is time.AfterFunc unless a test sets it.
	after func(d time.Duration, fn func())
	now   func() time.Time
}

// req carries the authenticated caller: a person (session or trusted header) or an API key.
type req struct {
	User *auth.User
	Key  *auth.APIKey
	// Sys is Farranest itself acting (runbooks, incorporation) with these scopes.
	Sys []string
	// Agent: Farranest's AI agent of that name reading with Sys ("agent:<name>").
	Agent string
	// approved: this key's destructive request was approved by a person
	// (approvedBy), so it runs once and the audit names both.
	approved   bool
	approvedBy string
	SessionID  int64
	CSRF       string
	IP         string
	// Via: "chat" when a person acts through the in-panel AI chat.
	Via string
	// Conv: caller.Caller.Conv.
	Conv int64
	// Unasked: caller.Caller.Unasked.
	Unasked bool
	// handsOn: caller.Caller.Approved.
	handsOn bool
}

func (c *req) actor() string {
	switch {
	case c == nil:
		return "system"
	case c.Key != nil && c.approvedBy != "":
		return "key:" + c.Key.Name + ", approved by " + c.approvedBy
	case c.Key != nil:
		return "key:" + c.Key.Name
	case c.Agent != "":
		return "agent:" + c.Agent
	case c.User != nil && c.Via == "chat":
		return c.User.Username + " (chat IA)"
	case c.User != nil:
		return c.User.Username
	}
	return "system"
}

// person: someone signed in on the web, not a key, an AI agent or the chat
// acting for them.
func (c *req) person() bool { return c.User != nil && c.Via == "" }

func (c *req) has(scope string) bool {
	switch {
	case c.Key != nil:
		return c.Key.Has(scope)
	case c.User != nil:
		return c.User.Has(scope)
	}
	return slices.Contains(c.Sys, scope)
}

type handler func(w http.ResponseWriter, r *http.Request, c *req)

const csp = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; font-src 'self'; manifest-src 'self'; worker-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'"

// Handler builds the mux once; later calls return the same handler.
func (s *Server) Handler() http.Handler {
	s.buildOnce.Do(func() {
		s.registerUndo()
		if s.Fleet != nil && s.Review != nil {
			s.registerReview()
		}
		if s.Review != nil {
			s.registerApprovalReview()
		}
		s.wireNetwork()
		s.wireUpdates()
		mux := http.NewServeMux()
		s.routes(mux)
		mux.HandleFunc("/", s.static)
		s.mux = mux
		s.handler = s.headers(l10n.Middleware(mux))
		if s.Notify != nil && s.Notify.Decorate == nil {
			s.Notify.Decorate = s.decorate
		}
		if s.Notify != nil && s.Notify.Muted == nil {
			s.Notify.Muted = func(ids []int64) bool { return uptime.Muted(context.Background(), s.Store.DB, ids, time.Now()) }
		}
		s.resumeRemediations()
	})
	return s.handler
}

func (s *Server) headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(self), payment=(), usb=()")
		if s.Cfg.CookieSecure {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

// --- helpers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": code, "message": msg})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "bad_request", "The request body is not valid JSON")
		return false
	}
	return true
}

func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if !s.trusted(host) {
		return host
	}
	parts := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	for i := len(parts) - 1; i >= 0; i-- {
		ip := strings.TrimSpace(parts[i])
		if ip != "" && !s.trusted(ip) {
			return ip
		}
	}
	return host
}

func (s *Server) trusted(ip string) bool {
	parsed := net.ParseIP(ip)
	for _, t := range s.Cfg.TrustedProxies {
		if t == ip {
			return true
		}
		if _, n, err := net.ParseCIDR(t); err == nil && parsed != nil && n.Contains(parsed) {
			return true
		}
	}
	return false
}

func (s *Server) setupDone(ctx context.Context) bool {
	if s.hasUsers.Load() {
		return true
	}
	n, err := s.Auth.UserCount(ctx)
	if err == nil && n > 0 {
		s.hasUsers.Store(true)
		return true
	}
	return false
}

// identify resolves the caller from a Bearer API key, the session cookie or a trusted proxy header.
func (s *Server) identify(r *http.Request) *req {
	c := &req{IP: s.clientIP(r)}
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		if k, err := s.Auth.LookupKey(r.Context(), strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))); err == nil {
			c.Key = k
		}
		return c // a bad key never falls back to a cookie
	}
	if sess, err := s.Auth.Lookup(r.Context(), r); err == nil {
		c.User, c.SessionID, c.CSRF = sess.User, sess.ID, sess.CSRF
		return c
	}
	p := s.Settings.Get().Auth.Proxy
	if p.Enabled && p.TrustedIP != "" && p.Header != "" {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		if host == p.TrustedIP {
			if name := strings.TrimSpace(r.Header.Get(p.Header)); name != "" && s.proxySecretOK(r, p) {
				if u, err := s.Auth.EnsureExternalUser(r.Context(), name, ""); err == nil {
					c.User, c.CSRF = u, s.Auth.ProxyCSRF(u.Username)
				}
			}
		}
	}
	return c
}

// proxySecretOK checks the secret shared with the proxy, if one is set. A
// stored secret that no longer opens refuses everyone: it must not turn into
// "no secret".
func (s *Server) proxySecretOK(r *http.Request, p settings.Proxy) bool {
	if p.Secret == "" {
		return true
	}
	want := s.Settings.Reveal(settings.FieldAuthProxySecret, p.Secret)
	// Hashed so the comparison does not depend on the length either.
	w, g := sha256.Sum256([]byte(want)), sha256.Sum256([]byte(r.Header.Get(settings.ProxySecretHeader)))
	if want != "" && subtle.ConstantTimeCompare(w[:], g[:]) == 1 {
		return true
	}
	msg := "trusted header refused: the request does not carry the proxy secret set in Settings"
	if want == "" {
		msg = "trusted header refused: the saved proxy secret does not open with this secret key; enter it again in Settings"
	}
	// Every request of a page fails at once: one line a minute is enough.
	now := time.Now().Unix()
	if last := s.proxyWarned.Load(); now-last >= 60 && s.proxyWarned.CompareAndSwap(last, now) {
		s.Log.Warn(msg, "header", settings.ProxySecretHeader, "ip", p.TrustedIP)
	}
	return false
}

func mutating(r *http.Request) bool {
	return r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions
}

// --- static UI ---

func acceptsGzip(r *http.Request) bool {
	for _, enc := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, q, _ := strings.Cut(strings.ReplaceAll(enc, " ", ""), ";q=")
		if v, err := strconv.ParseFloat(q, 64); strings.EqualFold(name, "gzip") && (q == "" || err == nil && v > 0) {
			return true
		}
	}
	return false
}

func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeErr(w, http.StatusNotFound, "not_found", "This API route does not exist")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "")
		return
	}
	p := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if p == "" || p == "status" {
		p = "index.html"
	}
	f, err := s.Dist.Open(p)
	if err != nil {
		if strings.HasPrefix(p, "assets/") {
			// A page from before an update asks for files of the old version. The
			// page in their place would be kept as if it were the file.
			http.NotFound(w, r)
			return
		}
		p = "index.html"
		if f, err = s.Dist.Open(p); err != nil {
			http.Error(w, "UI not built", http.StatusNotFound)
			return
		}
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		f.Close()
		if f, err = s.Dist.Open("index.html"); err != nil {
			http.NotFound(w, r)
			return
		}
		p = "index.html"
		st, _ = f.Stat()
	}
	switch {
	case strings.HasPrefix(p, "assets/"):
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	case p == "sw.js" || p == "index.html":
		w.Header().Set("Cache-Control", "no-cache")
	}
	switch path.Ext(p) {
	case ".webmanifest":
		w.Header().Set("Content-Type", "application/manifest+json")
	case ".js":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	}
	if gz, err := s.Dist.Open(p + ".gz"); err == nil {
		defer gz.Close()
		w.Header().Add("Vary", "Accept-Encoding")
		if acceptsGzip(r) && r.Header.Get("Range") == "" {
			w.Header().Set("Content-Encoding", "gzip")
			f = gz
		}
	}
	rs, ok := f.(io.ReadSeeker)
	if !ok {
		b, _ := io.ReadAll(f)
		w.Write(b)
		return
	}
	http.ServeContent(w, r, p, st.ModTime(), rs)
}
