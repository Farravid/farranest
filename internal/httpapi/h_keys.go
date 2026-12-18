package httpapi

import (
	"errors"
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
		writeErr(w, 400, "invalid_expiry", "La fecha de caducidad ya ha pasado")
		return
	}
	k, token, err := s.Auth.CreateKey(r.Context(), body.Name, body.Scopes, body.AllowRestartWithDestructive, body.ExpiresAt, c.actor())
	switch {
	case errors.Is(err, auth.ErrKeyName):
		writeErr(w, 400, "invalid_name", "Ponle un nombre a la clave (por ejemplo, hermes)")
		return
	case errors.Is(err, auth.ErrKeyTaken):
		writeErr(w, 409, "name_taken", "Ya hay una clave con ese nombre")
		return
	case err != nil:
		writeErr(w, 400, err.Error(), scopeErrMessage(err))
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "apikey.create", "apikey:"+k.Name, "Clave de API «"+k.Name+"» creada ("+strings.Join(k.Scopes, ", ")+")", nil)
	writeJSON(w, 201, map[string]any{"key": k, "token": token})
}

func (s *Server) keysDelete(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "bad_id", "")
		return
	}
	k, err := s.Auth.KeyByID(r.Context(), id)
	if err != nil {
		writeErr(w, 404, "not_found", "Esa clave no existe")
		return
	}
	s.Auth.DeleteKey(r.Context(), id)
	s.Audit.Record(r.Context(), c.actor(), "apikey.delete", "apikey:"+k.Name, "Clave de API «"+k.Name+"» revocada", nil)
	w.WriteHeader(204)
}
