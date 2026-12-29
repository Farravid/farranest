package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/redact"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
)

// The connections of Settings › AI (docs/architecture/ai.md):
// named AI servers the agents choose from. Only a person's session writes
// them, so an API key never sets, changes or carries a key; a key can
// only ask that an agent use another one (PUT /agents/{id}, approved by a
// person).

func (s *Server) aiConnRoutes() []Route {
	return []Route{
		r("GET", "/settings/ai/connections", "Settings", "aiConnsList", "AI connections: name, provider, model, whether it is the default, the last test and which agents chose it (no keys)", "read").with(s.aiConnsList).io("", "[]AiConnection"),
		r("POST", "/settings/ai/connections", "Settings", "aiConnsCreate", "Adds an AI connection; the first one is the default", "admin").person().with(s.aiConnsCreate).io("AiConnectionInput", "AiConnection"),
		r("PUT", "/settings/ai/connections/{id}", "Settings", "aiConnsUpdate", "Changes an AI connection (the saved key only stays with the same server)", "admin").person().with(s.aiConnsUpdate).io("AiConnectionInput", "AiConnection"),
		r("DELETE", "/settings/ai/connections/{id}", "Settings", "aiConnsDelete", "Deletes an AI connection that no agent uses and that is not the default", "admin").person().with(s.aiConnsDelete).io("", "Object"),
		r("POST", "/settings/ai/connections/{id}/test", "Settings", "aiConnsTest", "Tests an AI connection with a short call (goes through the AI gate)", "admin").person().with(s.aiConnsTest).io("", "AiTestResult"),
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

// addressPassword is the password in an address (http://sam:PASSWORD@host/v1),
// or its user when it has none: it may be a token (http://TOKEN@host/v1).
var addressPassword = regexp.MustCompile(`^([A-Za-z]+://(?:[^/?#:]*:)?)([^/?#]*)@`)

// maskAddress is an address as the API shows it.
func maskAddress(raw string) string {
	return addressPassword.ReplaceAllString(raw, "${1}"+redact.Masked+"@")
}

// unmaskAddress puts the saved password back in an address that comes as the
// API showed it, unless it goes to another server.
func unmaskAddress(raw, saved string) (string, error) {
	m := addressPassword.FindStringSubmatch(raw)
	if m == nil || m[2] != redact.Masked {
		return raw, nil
	}
	if old := addressPassword.FindStringSubmatch(saved); old != nil {
		if a := m[1] + old[2] + raw[len(m[0])-1:]; perfiles.SameServer(a, saved) {
			return a, nil
		}
	}
	return "", &fieldErr{"secret_needed", "Enter the password of the connection's address again (Farranest does not send the saved one to another server)"}
}

func (s *Server) connView(a settings.AI, c settings.AIConn) aiConnView {
	v := aiConnView{ID: c.ID, Name: c.Name, Provider: c.Provider, BaseURL: maskAddress(c.BaseURL), Model: c.Model, HasKey: c.Key != "", NoBinary: noClaude(c.Provider), Default: c.ID == a.Default, Test: c.Test, Agents: []string{}}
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

// publicConns is the connections without their keys and passwords.
func publicConns(a settings.AI) []aiConnView {
	out := make([]aiConnView, 0, len(a.Conns))
	for _, c := range a.Conns {
		out = append(out, aiConnView{ID: c.ID, Name: c.Name, Provider: c.Provider, BaseURL: maskAddress(c.BaseURL), Model: c.Model, HasKey: c.Key != "", NoBinary: noClaude(c.Provider), Default: c.ID == a.Default, Test: c.Test})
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
		var err error
		if c.BaseURL, err = unmaskAddress(strings.TrimRight(strings.TrimSpace(*in.BaseURL), "/"), old.BaseURL); err != nil {
			return err
		}
	}
	if in.Model != nil {
		c.Model = strings.TrimSpace(*in.Model)
	}
	if err := perfiles.CheckConn(*c); err != nil {
		return err
	}
	for _, o := range a.Conns {
		if o.ID != c.ID && strings.EqualFold(o.Name, c.Name) {
			return perfiles.ErrInvalid{Msg: fmt.Sprintf("A connection named “%s” already exists", o.Name)}
		}
	}
	if in.Key == nil && c.Key != "" && !perfiles.KeyFits(old.Provider, perfiles.Dest(old.Provider, old.BaseURL), c.Provider, perfiles.Dest(c.Provider, c.BaseURL)) {
		return &fieldErr{"secret_needed", "You changed the connection's server or provider: enter its key again (Farranest does not send the saved one elsewhere)"}
	}
	if err := s.sealInto(settings.FieldAIKey, &c.Key, in.Key); err != nil {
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

// saveConns applies fn to Settings › AI and records it, with the summary fn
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
	s.Audit.Record(ctx, c.actor(), "settings.ai", "settings:ai", "AI: "+summary, audit.NewUndo("settings.restore", prev))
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
			a.Default, a.Source, a.AutoFrom = conn.ID, "person", ""
		}
		return fmt.Sprintf("new connection “%s” (%s · %s)", conn.Name, conn.Provider, conn.Model), nil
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
				return fmt.Sprintf("connection “%s” changed (%s · %s)", conn.Name, conn.Provider, conn.Model), nil
			}
		}
		return "", &fieldErr{"unknown_connection", "No AI connection has that id"}
	})
	if err != nil {
		s.aiConnErr(w, err)
		return
	}
	writeJSON(w, 200, s.connView(s.Settings.Get().AI, conn))
}

func (s *Server) aiConnsDelete(w http.ResponseWriter, r *http.Request, c *req) {
	id := r.PathValue("id")
	card, act, cardErr := s.Review.Last(r.Context(), "ai", "auto")
	found := false
	err := s.saveConns(r.Context(), c, func(a *settings.AI) (string, error) {
		conn, ok := a.Conn(id)
		if !ok {
			return "", &fieldErr{"unknown_connection", "No AI connection has that id"}
		}
		if s.Agents != nil {
			if ps := s.Agents.Using(id); len(ps) > 0 {
				names := make([]string, len(ps))
				for i, p := range ps {
					names[i] = "“" + p.Title + "”"
				}
				return "", &fieldErr{"connection_in_use", fmt.Sprintf("Cannot delete “%s”: %s uses it. Change that agent's connection first.", conn.Name, strings.Join(names, ", "))}
			}
		}
		if id == a.Default && len(a.Conns) > 1 {
			return "", &fieldErr{"connection_is_default", fmt.Sprintf("“%s” is the default: pick another one as the default first", conn.Name)}
		}
		kept := a.Conns[:0]
		for _, x := range a.Conns {
			if x.ID != id {
				kept = append(kept, x)
			}
		}
		a.Conns = kept
		if cardErr == nil && act != nil {
			// A card from before it kept its connection has only Source.
			var shown settings.AIConn
			json.Unmarshal(act.Data, &shown)
			found = shown.BaseURL == "" && a.Source == "auto" && id == a.Default ||
				shown.BaseURL != "" && conn.BaseURL == shown.BaseURL &&
					!slices.ContainsFunc(kept, func(x settings.AIConn) bool { return x.BaseURL == shown.BaseURL })
		}
		if id == a.Default {
			a.Default, a.Source, a.AutoFrom = "", "", ""
		}
		return fmt.Sprintf("connection “%s” deleted", conn.Name), nil
	})
	if err != nil {
		s.aiConnErr(w, err)
		return
	}
	if found {
		// Deleting the one Farranest found is a no: it must not come back.
		review.Ignore(r.Context(), s.Store.DB, "ai", "auto")
		if card.State == "open" {
			if _, err := s.Review.Decide(r.Context(), card.ID, "reject", c.actor()); err != nil && !errors.Is(err, review.ErrDecided) {
				s.Log.Warn("could not close the card of the AI that was found", "err", err)
			}
		}
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) aiConnsTest(w http.ResponseWriter, r *http.Request, c *req) {
	id := r.PathValue("id")
	conn, ok := s.Settings.Get().AI.Conn(id)
	if !ok {
		writeErr(w, 404, "unknown_connection", "No AI connection has that id")
		return
	}
	if s.TestAI == nil {
		writeErr(w, 503, "unavailable", "This Farranest cannot test connections")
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
