package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/outside"
)

// Outside tools (docs/architecture/outside-tools.md): other people's MCP servers that
// the agents
// may ask. Only a person adds them and says which agent uses what.

func (s *Server) outsideRoutes() []Route {
	return []Route{
		r("GET", "/settings/ai/outside", "Settings", "outsideList", "Outside MCP servers: address, last test, the tools each one has, which are on and for which agents (no tokens)", "admin").with(s.outsideList).io("", "OutsideServers"),
		r("POST", "/settings/ai/outside", "Settings", "outsideCreate", "Adds an outside MCP server and tests it; all its tools start off", "admin").person().with(s.outsideSave).io("OutsideServerInput", "OutsideServer"),
		r("PUT", "/settings/ai/outside/{id}", "Settings", "outsideUpdate", "Changes an outside MCP server and tests it (another address turns its tools off and needs the token again)", "admin").person().with(s.outsideSave).io("OutsideServerInput", "OutsideServer"),
		r("DELETE", "/settings/ai/outside/{id}", "Settings", "outsideDelete", "Deletes an outside MCP server", "admin").person().with(s.outsideDelete).io("", "Object"),
		r("POST", "/settings/ai/outside/{id}/test", "Settings", "outsideTest", "Tests an outside MCP server and reads its tools again", "admin").person().with(s.outsideTest).io("", "OutsideServer"),
		r("PUT", "/settings/ai/outside/{id}/tool", "Settings", "outsideTool", "Approves an outside tool as it is described now, for some agents; with none it goes off", "admin").person().with(s.outsideTool).io("OutsideToolInput", "OutsideServer"),
	}
}

func outsideErr(w http.ResponseWriter, err error) {
	var in *outside.InputError
	switch {
	case errors.As(err, &in):
		status := 400
		if in.Code == "tool_changed" {
			status = 409
		}
		writeErr(w, status, in.Code, in.Msg)
	case errors.Is(err, outside.ErrNotFound):
		writeErr(w, 404, "not_found", "No outside server has that id, or it has no such tool")
	default:
		writeErr(w, 500, "internal", err.Error())
	}
}

func (s *Server) outsideList(w http.ResponseWriter, r *http.Request, c *req) {
	all, err := s.Outside.List(r.Context())
	if err != nil {
		outsideErr(w, err)
		return
	}
	l10n.Keys(r, "servers.error")
	writeJSON(w, 200, map[string]any{"servers": all, "canRead": outside.CanUse(true), "canChange": outside.CanUse(false)})
}

// outsideDone records what the person did and answers with the server. The
// audit log carries only its host: the rest of the address may hold a key.
func (s *Server) outsideDone(w http.ResponseWriter, r *http.Request, c *req, status int, v outside.Server, summary string) {
	s.Audit.Record(r.Context(), c.actor(), "settings.ai", fmt.Sprintf("outside:%d", v.ID), summary, nil)
	s.Hub.Publish("settings", map[string]string{"section": "ai"})
	l10n.Keys(r, "error")
	writeJSON(w, status, v)
}

func (s *Server) outsideSave(w http.ResponseWriter, r *http.Request, c *req) {
	var id int64
	if r.PathValue("id") != "" {
		var ok bool
		if id, ok = pathID(r); !ok {
			outsideErr(w, outside.ErrNotFound)
			return
		}
	}
	var in outside.Input
	if !decode(w, r, &in) {
		return
	}
	v, err := s.Outside.Save(r.Context(), id, in)
	if err != nil {
		outsideErr(w, err)
		return
	}
	if v, err = s.Outside.Test(r.Context(), v.ID); err != nil {
		outsideErr(w, err)
		return
	}
	status, what := 200, "Outside server “%s” changed (%s)"
	if id == 0 {
		status, what = 201, "New outside server “%s” (%s)"
	}
	s.outsideDone(w, r, c, status, v, fmt.Sprintf(what, v.Name, outbound.Host(v.URL)))
}

func (s *Server) outsideDelete(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := pathID(r)
	if !ok {
		outsideErr(w, outside.ErrNotFound)
		return
	}
	v, err := s.Outside.Get(r.Context(), id)
	if err == nil {
		err = s.Outside.Delete(r.Context(), id)
	}
	if err != nil {
		outsideErr(w, err)
		return
	}
	s.outsideDone(w, r, c, 200, v, fmt.Sprintf("Outside server “%s” deleted", v.Name))
}

func (s *Server) outsideTest(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := pathID(r)
	if !ok {
		outsideErr(w, outside.ErrNotFound)
		return
	}
	v, err := s.Outside.Test(r.Context(), id)
	if err != nil {
		outsideErr(w, err)
		return
	}
	s.Hub.Publish("settings", map[string]string{"section": "ai"})
	l10n.Keys(r, "error")
	writeJSON(w, 200, v)
}

func (s *Server) outsideTool(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := pathID(r)
	if !ok {
		outsideErr(w, outside.ErrNotFound)
		return
	}
	var in struct {
		Name   string   `json:"name"`
		Mark   string   `json:"mark"`
		Agents []string `json:"agents"`
	}
	if !decode(w, r, &in) {
		return
	}
	v, err := s.Outside.Choose(r.Context(), id, in.Name, in.Mark, in.Agents)
	if err != nil {
		outsideErr(w, err)
		return
	}
	summary := fmt.Sprintf("Outside tool “%s” of “%s” turned off", in.Name, v.Name)
	if len(in.Agents) > 0 {
		summary = fmt.Sprintf("Outside tool “%s” of “%s” approved for: %s", in.Name, v.Name, strings.Join(in.Agents, ", "))
	}
	s.outsideDone(w, r, c, 200, v, summary)
}
