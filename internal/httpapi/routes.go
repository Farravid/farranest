package httpapi

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/chat"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/uptime"
)

// routes mounts every registered operation (registry.go).
func (s *Server) routes(m *http.ServeMux) {
	s.mounted = s.Routes()
	for _, rt := range s.mounted {
		m.HandleFunc(rt.pattern(), s.wrap(rt))
	}
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.DB.PingContext(r.Context()); err != nil {
		writeErr(w, http.StatusServiceUnavailable, "db", err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) events(w http.ResponseWriter, r *http.Request, c *req) {
	var user int64
	if c.User != nil {
		user = c.User.ID
	}
	var live func() bool
	if c.SessionID != 0 {
		live = func() bool { return s.Auth.SessionLive(r.Context(), c.SessionID) }
	}
	l10n.Keys(r, chat.CallKeys...) // chat-turn
	s.Hub.Serve(w, r, user, live)
}

// doKey marks a request made in-process by Do: the caller is already known.
type doKey struct{}

// wrap is the guard every non-public route goes through, for HTTP and for Do:
// setup, identity, CSRF (cookie sessions only), person-only, scopes, the
// approval gate for destructive routes asked by a key, and remediation
// tracking.
func (s *Server) wrap(rt Route) http.HandlerFunc {
	if rt.Public {
		return rt.raw
	}
	h := rt.h
	if h == nil && rt.Handle != nil {
		handle := rt.Handle
		h = func(w http.ResponseWriter, r *http.Request, c *req) { handle(w, r, c.caller()) }
	}
	// Only the ones that just read.
	if rt.Method == http.MethodGet && rt.ContentType == "text/event-stream" && s.Stopping != nil {
		live := h
		h = func(w http.ResponseWriter, r *http.Request, c *req) {
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			defer context.AfterFunc(s.Stopping, cancel)()
			live(w, r.WithContext(ctx), c)
		}
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.setupDone(r.Context()) {
			writeErr(w, http.StatusConflict, "setup_required", "The admin account has not been created yet")
			return
		}
		c, viaDo := r.Context().Value(doKey{}).(*req)
		if !viaDo {
			c = s.identify(r)
		}
		if c.User == nil && c.Key == nil && c.Sys == nil {
			writeErr(w, http.StatusUnauthorized, "unauthorized", "Sign in or use a valid API key")
			return
		}
		if !viaDo && c.Key == nil && mutating(r) && (c.CSRF == "" || r.Header.Get("X-Farranest-CSRF") != c.CSRF) {
			writeErr(w, http.StatusForbidden, "csrf", "The request has no valid CSRF token; reload the page")
			return
		}
		if rt.PersonOnly && c.User == nil {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "required": "session", "message": "This action is for a person's account, not an API key"})
			return
		}
		if len(rt.Scopes) > 0 && !slices.ContainsFunc(rt.Scopes, c.has) {
			writeJSON(w, http.StatusForbidden, map[string]string{
				"error":    "forbidden",
				"required": strings.Join(rt.Scopes, "|"),
				"message":  scopesMissing(rt.Scopes),
			})
			return
		}
		if rt.Acts && s.Cfg.ReadOnly {
			writeErr(w, http.StatusForbidden, "read_only", "Farranest is in read-only mode (FARRANEST_READ_ONLY): it does not restart, stop, update or prune anything")
			return
		}
		if (rt.Destructive || rt.destructiveIf != nil && rt.destructiveIf(r)) && c.Key != nil && !c.approved {
			// Nobody should be asked to approve what will be refused anyway.
			if id, _ := pathID(r); rt.OperationID == "monitorsDelete" && s.Engine.Managed(id) {
				monitorErr(w, uptime.ErrManaged)
				return
			}
			s.requestApproval(w, r, c, rt)
			return
		}
		if s.heldOff(w, r, c, rt) {
			return
		}
		if rt.Remediation && c.User == nil && r.Header.Get("X-Farranest-Incident") == "" && c.Key != nil {
			if inc := s.targetIncident(r, rt, c.actor()); inc != 0 {
				r.Header.Set("X-Farranest-Incident", strconv.FormatInt(inc, 10))
			}
		}
		if rt.Remediation && c.User == nil && r.Header.Get("X-Farranest-Incident") != "" {
			s.withRemediation(w, r, c, rt, h)
			return
		}
		h(w, r, c)
	}
}

// caller converts the HTTP identity to the shared caller type.
func (c *req) caller() caller.Caller {
	switch {
	case c.Key != nil:
		return caller.Caller{Kind: "apikey", Name: c.Key.Name, Actor: c.actor(), Scopes: c.Key.Scopes, KeyID: c.Key.ID, Approved: c.approved || c.handsOn}
	case c.User != nil:
		return caller.Caller{Kind: "user", Name: c.User.Username, Actor: c.actor(), Scopes: c.User.Scopes, UserID: c.User.ID, SessionID: c.SessionID, Via: c.Via, Conv: c.Conv, Unasked: c.Unasked}
	case c.Agent != "":
		return caller.Agent(c.Agent, c.Sys...)
	}
	return caller.System(c.Sys...)
}

// reqFor resolves a caller.Caller back to a live identity: keys and users are
// re-read, so a revoked key or a removed scope takes effect at once.
func (s *Server) reqFor(ctx context.Context, c caller.Caller) (*req, error) {
	switch c.Kind {
	case "apikey":
		k, err := s.Auth.KeyByID(ctx, c.KeyID)
		if err != nil {
			return nil, errKeyGone
		}
		if k.ExpiresAt != nil && k.ExpiresAt.Before(timeNow()) {
			return nil, errKeyGone
		}
		return &req{Key: k, IP: "internal", handsOn: c.Approved}, nil
	case "user":
		u, err := s.Auth.UserByID(ctx, c.UserID)
		if err != nil {
			return nil, errUserGone
		}
		// A chat turn goes on without its page: signing out, or closing that
		// session from another device, ends what it may do.
		if c.Via == "chat" && c.SessionID != 0 && !s.Auth.SessionLive(ctx, c.SessionID) {
			return nil, errSessionGone
		}
		return &req{User: u, IP: "internal", Via: c.Via, Conv: c.Conv, Unasked: c.Unasked}, nil
	}
	sc := c.Scopes
	if sc == nil {
		sc = []string{}
	}
	if c.Kind == "agent" {
		return &req{Sys: sc, Agent: c.Name, IP: "internal"}, nil
	}
	return &req{Sys: sc, IP: "internal"}, nil
}

// readBody returns the request body and puts it back for the handler.
func readBody(r *http.Request) []byte {
	if r.Body == nil {
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	r.Body = io.NopCloser(bytes.NewReader(b))
	return b
}

// scopesMissing says which permission the route needs.
func scopesMissing(scopes []string) string {
	switch len(scopes) {
	case 1:
		return fmt.Sprintf("The “%s” permission is needed to do this", scopes[0])
	case 2:
		return fmt.Sprintf("The “%s” or “%s” permission is needed to do this", scopes[0], scopes[1])
	}
	return fmt.Sprintf("One of these permissions is needed to do this: %s", strings.Join(scopes, ", "))
}
