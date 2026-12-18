package httpapi

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/farravid/farranest/internal/caller"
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

func (s *Server) events(w http.ResponseWriter, r *http.Request, _ *req) { s.Hub.ServeHTTP(w, r) }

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
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.setupDone(r.Context()) {
			writeErr(w, http.StatusConflict, "setup_required", "Falta crear la cuenta de administración")
			return
		}
		c, viaDo := r.Context().Value(doKey{}).(*req)
		if !viaDo {
			c = s.identify(r)
		}
		if c.User == nil && c.Key == nil && c.Sys == nil {
			writeErr(w, http.StatusUnauthorized, "unauthorized", "Inicia sesión o usa una clave de API válida")
			return
		}
		if !viaDo && c.Key == nil && mutating(r) && (c.CSRF == "" || r.Header.Get("X-Farranest-CSRF") != c.CSRF) {
			writeErr(w, http.StatusForbidden, "csrf", "La petición no lleva un token CSRF válido; recarga la página")
			return
		}
		if rt.PersonOnly && c.User == nil {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "required": "session", "message": "Esta acción es de una cuenta de persona, no de una clave de API"})
			return
		}
		if len(rt.Scopes) > 0 && !slices.ContainsFunc(rt.Scopes, c.has) {
			writeJSON(w, http.StatusForbidden, map[string]string{
				"error":    "forbidden",
				"required": strings.Join(rt.Scopes, "|"),
				"message":  "Falta el permiso «" + strings.Join(rt.Scopes, "» o «") + "» para hacer esto",
			})
			return
		}
		if rt.Acts && s.Cfg.ReadOnly {
			writeErr(w, http.StatusForbidden, "read_only", "Farranest está en modo solo lectura (FARRANEST_READ_ONLY): no reinicia, para, actualiza ni poda nada")
			return
		}
		if (rt.Destructive || rt.destructiveIf != nil && rt.destructiveIf(r)) && c.Key != nil && !c.approved {
			s.requestApproval(w, r, c, rt)
			return
		}
		if rt.Remediation && c.User == nil && r.Header.Get("X-Farranest-Incident") == "" && c.Key != nil {
			if inc := s.targetIncident(r, rt); inc != 0 {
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
		return caller.Caller{Kind: "apikey", Name: c.Key.Name, Actor: c.actor(), Scopes: c.Key.Scopes, KeyID: c.Key.ID}
	case c.User != nil:
		return caller.Caller{Kind: "user", Name: c.User.Username, Actor: c.actor(), Scopes: c.User.Scopes, UserID: c.User.ID, Via: c.Via}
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
		return &req{Key: k, IP: "interno"}, nil
	case "user":
		u, err := s.Auth.UserByID(ctx, c.UserID)
		if err != nil {
			return nil, errUserGone
		}
		return &req{User: u, IP: "interno", Via: c.Via}, nil
	}
	sc := c.Scopes
	if sc == nil {
		sc = []string{}
	}
	if c.Kind == "agent" {
		return &req{Sys: sc, Agent: c.Name, IP: "interno"}, nil
	}
	return &req{Sys: sc, IP: "interno"}, nil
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
