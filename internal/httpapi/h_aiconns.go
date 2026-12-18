package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/settings"
)

// The connections of Ajustes › IA (ARCHITECTURE.md, «Conexiones de IA»):
// named AI servers the agents choose from. Only a person's session writes
// them, so an API key never sets, changes or carries a key; a key can
// only ask that an agent use another one (PUT /agents/{id}, approved by a
// person).

func (s *Server) aiConnRoutes() []Route {
	return []Route{
		r("GET", "/settings/ai/connections", "Ajustes", "aiConnsList", "Las conexiones de IA: nombre, proveedor, modelo, si es la predeterminada, la última prueba y qué agentes la eligieron (sin claves)", "read").with(s.aiConnsList).io("", "[]AiConnection"),
		r("POST", "/settings/ai/connections", "Ajustes", "aiConnsCreate", "Añade una conexión de IA; la primera es la predeterminada", "admin").person().with(s.aiConnsCreate).io("AiConnectionInput", "AiConnection"),
		r("PUT", "/settings/ai/connections/{id}", "Ajustes", "aiConnsUpdate", "Cambia una conexión de IA (la clave guardada solo sigue en el mismo servidor)", "admin").person().with(s.aiConnsUpdate).io("AiConnectionInput", "AiConnection"),
		r("DELETE", "/settings/ai/connections/{id}", "Ajustes", "aiConnsDelete", "Borra una conexión de IA que ningún agente usa y que no es la predeterminada", "admin").person().with(s.aiConnsDelete).io("", "Object"),
		r("POST", "/settings/ai/connections/{id}/test", "Ajustes", "aiConnsTest", "Prueba una conexión de IA con una llamada corta (pasa por la puerta de IA)", "admin").person().with(s.aiConnsTest).io("", "AiTestResult"),
	}
}

type aiConnView struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Provider string `json:"provider"`
	BaseURL  string `json:"baseUrl"`
	Model    string `json:"model"`
	HasKey   bool   `json:"hasKey"`
	// NoBinary: a claude-code connection and the CLI isn't on the server
	// (Farranest never ships it).
	NoBinary bool             `json:"noBinary"`
	Default  bool             `json:"default"`
	Test     *settings.AITest `json:"test"`
	// Agents are the ids of the agents that chose it (the default is also
	// every agent that didn't choose).
	Agents []string `json:"agents"`
}

func (s *Server) connView(a settings.AI, c settings.AIConn) aiConnView {
	v := aiConnView{ID: c.ID, Name: c.Name, Provider: c.Provider, BaseURL: c.BaseURL, Model: c.Model, HasKey: c.Key != "", NoBinary: noClaude(c.Provider), Default: c.ID == a.Default, Test: c.Test, Agents: []string{}}
	if s.Agents != nil {
		for _, p := range s.Agents.Using(c.ID) {
			v.Agents = append(v.Agents, p.ID)
		}
	}
	return v
}

// noClaude says a connection is claude-code and the CLI isn't installed.
func noClaude(provider string) bool {
	if provider != perfiles.ClaudeCode {
		return false
	}
	_, err := llm.ClaudePath()
	return err != nil
}

// publicConns is the connections without their keys.
func publicConns(a settings.AI) []aiConnView {
	out := make([]aiConnView, 0, len(a.Conns))
	for _, c := range a.Conns {
		out = append(out, aiConnView{ID: c.ID, Name: c.Name, Provider: c.Provider, BaseURL: c.BaseURL, Model: c.Model, HasKey: c.Key != "", NoBinary: noClaude(c.Provider), Default: c.ID == a.Default, Test: c.Test})
	}
	return out
}

func (s *Server) aiConnsList(w http.ResponseWriter, r *http.Request, c *req) {
	a := s.Settings.Get().AI
	out := make([]aiConnView, 0, len(a.Conns))
	for _, x := range a.Conns {
		out = append(out, s.connView(a, x))
	}
	writeJSON(w, 200, out)
}

// aiConnInput is a connection to create or change. Left out: unchanged.
type aiConnInput struct {
	Name     *string `json:"name"`
	Provider *string `json:"provider"`
	BaseURL  *string `json:"baseUrl"`
	Model    *string `json:"model"`
	// Key: left out keeps the saved one (only for the same server and
	// kind of key); "" removes it.
	Key *string `json:"key"`
	// Default: it becomes the default connection.
	Default bool `json:"default"`
}

// applyConn writes in into c, one of a's connections (or a new one).
func (s *Server) applyConn(a *settings.AI, c *settings.AIConn, in aiConnInput) error {
	old := *c
	if in.Name != nil {
		c.Name = strings.TrimSpace(*in.Name)
	}
	if in.Provider != nil {
		c.Provider = *in.Provider
	}
	if in.BaseURL != nil {
		c.BaseURL = strings.TrimRight(strings.TrimSpace(*in.BaseURL), "/")
	}
	if in.Model != nil {
		c.Model = strings.TrimSpace(*in.Model)
	}
	if err := perfiles.CheckConn(*c); err != nil {
		return err
	}
	for _, o := range a.Conns {
		if o.ID != c.ID && strings.EqualFold(o.Name, c.Name) {
			return perfiles.ErrInvalid{Msg: "Ya hay una conexión que se llama «" + o.Name + "»"}
		}
	}
	if in.Key == nil && c.Key != "" && !perfiles.KeyFits(old.Provider, perfiles.Dest(old.Provider, old.BaseURL), c.Provider, perfiles.Dest(c.Provider, c.BaseURL)) {
		return &fieldErr{"secret_needed", "Has cambiado el servidor o el proveedor de la conexión: vuelve a escribir su clave (Farranest no envía la guardada a otro sitio)"}
	}
	if err := s.sealInto(&c.Key, in.Key); err != nil {
		return err
	}
	if c.Provider != old.Provider || c.BaseURL != old.BaseURL || c.Model != old.Model || in.Key != nil {
		c.Test = nil // it said nothing about this one
	}
	return nil
}

// aiConnErr writes the error of a change to the connections.
func (s *Server) aiConnErr(w http.ResponseWriter, err error) {
	var inv perfiles.ErrInvalid
	var fe *fieldErr
	switch {
	case errors.As(err, &inv):
		writeErr(w, 400, "invalid_connection", inv.Msg)
	case errors.As(err, &fe):
		status := map[string]int{"unknown_connection": 404, "connection_in_use": 409, "connection_is_default": 409}[fe.code]
		if status == 0 {
			status = 400
		}
		writeErr(w, status, fe.code, fe.msg)
	default:
		writeErr(w, 500, "internal", err.Error())
	}
}

// saveConns applies fn to Ajustes › IA and records it, with the summary fn
// returns and its undo.
func (s *Server) saveConns(ctx context.Context, c *req, fn func(a *settings.AI) (string, error)) error {
	var summary string
	prev, err := s.Settings.Update(ctx, func(all *settings.All) (err error) {
		summary, err = fn(&all.AI)
		return err
	})
	if err != nil {
		return err
	}
	s.Audit.Record(ctx, c.actor(), "settings.ai", "settings:ai", "IA: "+summary, audit.NewUndo("settings.restore", prev))
	s.Hub.Publish("settings", map[string]string{"section": "ai"})
	return nil
}

func (s *Server) aiConnsCreate(w http.ResponseWriter, r *http.Request, c *req) {
	var in aiConnInput
	if !decode(w, r, &in) {
		return
	}
	var conn settings.AIConn
	err := s.saveConns(r.Context(), c, func(a *settings.AI) (string, error) {
		conn = settings.AIConn{ID: a.NewConnID()}
		if err := s.applyConn(a, &conn, in); err != nil {
			return "", err
		}
		a.Conns = append(a.Conns, conn)
		if in.Default || a.Default == "" {
			a.Default = conn.ID
		}
		return "conexión nueva «" + conn.Name + "» (" + conn.Provider + " · " + conn.Model + ")", nil
	})
	if err != nil {
		s.aiConnErr(w, err)
		return
	}
	writeJSON(w, 201, s.connView(s.Settings.Get().AI, conn))
}

func (s *Server) aiConnsUpdate(w http.ResponseWriter, r *http.Request, c *req) {
	id := r.PathValue("id")
	var in aiConnInput
	if !decode(w, r, &in) {
		return
	}
	var conn settings.AIConn
	err := s.saveConns(r.Context(), c, func(a *settings.AI) (string, error) {
		for i := range a.Conns {
			if a.Conns[i].ID == id {
				if err := s.applyConn(a, &a.Conns[i], in); err != nil {
					return "", err
				}
				if in.Default {
					a.Default = id
				}
				if id == a.Default {
					a.Source, a.AutoFrom = "person", ""
				}
				conn = a.Conns[i]
				return "conexión «" + conn.Name + "» cambiada (" + conn.Provider + " · " + conn.Model + ")", nil
			}
		}
		return "", &fieldErr{"unknown_connection", "No hay ninguna conexión de IA con ese id"}
	})
	if err != nil {
		s.aiConnErr(w, err)
		return
	}
	writeJSON(w, 200, s.connView(s.Settings.Get().AI, conn))
}

func (s *Server) aiConnsDelete(w http.ResponseWriter, r *http.Request, c *req) {
	id := r.PathValue("id")
	err := s.saveConns(r.Context(), c, func(a *settings.AI) (string, error) {
		conn, ok := a.Conn(id)
		if !ok {
			return "", &fieldErr{"unknown_connection", "No hay ninguna conexión de IA con ese id"}
		}
		if s.Agents != nil {
			if ps := s.Agents.Using(id); len(ps) > 0 {
				names := make([]string, len(ps))
				for i, p := range ps {
					names[i] = "«" + p.Title + "»"
				}
				return "", &fieldErr{"connection_in_use", "No se puede borrar «" + conn.Name + "»: la usa " + strings.Join(names, ", ") + ". Cambia antes la conexión de ese agente."}
			}
		}
		if id == a.Default && len(a.Conns) > 1 {
			return "", &fieldErr{"connection_is_default", "«" + conn.Name + "» es la predeterminada: elige antes otra como predeterminada"}
		}
		kept := a.Conns[:0]
		for _, x := range a.Conns {
			if x.ID != id {
				kept = append(kept, x)
			}
		}
		a.Conns = kept
		if id == a.Default {
			a.Default, a.Source, a.AutoFrom = "", "", ""
		}
		return "conexión «" + conn.Name + "» borrada", nil
	})
	if err != nil {
		s.aiConnErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) aiConnsTest(w http.ResponseWriter, r *http.Request, c *req) {
	id := r.PathValue("id")
	conn, ok := s.Settings.Get().AI.Conn(id)
	if !ok {
		writeErr(w, 404, "unknown_connection", "No hay ninguna conexión de IA con ese id")
		return
	}
	if s.TestAI == nil {
		writeErr(w, 503, "unavailable", "Esta Farranest no puede probar conexiones")
		return
	}
	res := s.TestAI(r.Context(), conn)
	res.At = time.Now()
	// Kept only if the connection is still the one tested.
	s.Settings.Update(r.Context(), func(all *settings.All) error {
		for i, x := range all.AI.Conns {
			if x.ID == id && x.Provider == conn.Provider && x.BaseURL == conn.BaseURL && x.Model == conn.Model && x.Key == conn.Key {
				all.AI.Conns[i].Test = &res
			}
		}
		return nil
	})
	s.Hub.Publish("settings", map[string]string{"section": "ai"})
	writeJSON(w, 200, res)
}
