package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/auth"
)

func (s *Server) keysList(w http.ResponseWriter, r *http.Request, c *req) {
	ks, err := s.Auth.Keys(r.Context())
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, ks)
}

func (s *Server) keysCreate(w http.ResponseWriter, r *http.Request, c *req) {
	var body struct {
		Name                        string     `json:"name"`
		Scopes                      []string   `json:"scopes"`
		ExpiresAt                   *time.Time `json:"expiresAt"`
		AllowRestartWithDestructive bool       `json:"allowRestartWithDestructive"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.ExpiresAt != nil && body.ExpiresAt.Before(time.Now()) {
		writeErr(w, 400, "invalid_expiry", "The expiry date has already passed")
		return
	}
	k, token, err := s.Auth.CreateKey(r.Context(), body.Name, body.Scopes, body.AllowRestartWithDestructive, body.ExpiresAt, c.actor())
	switch {
	case errors.Is(err, auth.ErrKeyName):
		writeErr(w, 400, "invalid_name", "Give the key a name, without commas (for example, hermes)")
		return
	case errors.Is(err, auth.ErrKeyTaken):
		writeErr(w, 409, "name_taken", "A key with that name already exists")
		return
	case err != nil:
		writeErr(w, 400, err.Error(), scopeErrMessage(err))
		return
	}
	perms := make([]string, len(k.Scopes))
	for i, sc := range k.Scopes {
		perms[i] = scopeAudit[sc]
	}
	s.Audit.Record(r.Context(), c.actor(), "apikey.create", "apikey:"+k.Name, fmt.Sprintf("API key “%s” created (%s)", k.Name, strings.Join(perms, " · ")), nil)
	writeJSON(w, 201, map[string]any{"key": k, "token": token})
}

// scopeAudit names each scope as a phrase the l10n catalog translates; the
// bare ids look like enum values, which the catalog leaves alone.
var scopeAudit = map[string]string{
	auth.ScopeRead:        "can read",
	auth.ScopeLogs:        "can read logs",
	auth.ScopeRestart:     "can restart",
	auth.ScopeUpdate:      "can update",
	auth.ScopeDestructive: "can delete",
	auth.ScopeAdmin:       "can administer",
}

func (s *Server) keysDelete(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "bad_id", "")
		return
	}
	k, err := s.Auth.KeyByID(r.Context(), id)
	if err != nil {
		writeErr(w, 404, "not_found", "That key does not exist")
		return
	}
	if err := s.Auth.DeleteKey(r.Context(), id); err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "apikey.delete", "apikey:"+k.Name, fmt.Sprintf("API key “%s” revoked", k.Name), nil)
	w.WriteHeader(204)
}
