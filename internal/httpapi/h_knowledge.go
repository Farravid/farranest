package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/knowledge"
	"github.com/farravid/farranest/internal/settings"
)

// Only a person's session writes a skill: the assistants take its text as
// guidance and not as data, so nothing an assistant or a key can reach may
// write one.

func (s *Server) knowledgeRoutes() []Route {
	return []Route{
		r("GET", "/knowledge/search", "Knowledge", "knowledgeSearch", "Searches the documentation and the skills in use (?q=); it ignores accents", "read").with(s.knowledgeSearch).io("", "[]KnowledgeHit"),
		r("GET", "/knowledge/read", "Knowledge", "knowledgeRead", "A whole skill, or a page or section of the documentation (?ref=, as the search gives it)", "read").with(s.knowledgeRead).io("", "KnowledgeDoc"),
		r("GET", "/skills", "Knowledge", "skillsList", "The skills with their text, also the ones turned off and the ones with an error", "read").with(s.skillsList).io("", "[]Skill"),
		r("POST", "/skills", "Knowledge", "skillsCreate", "Adds a skill; its header says its name", "admin").person().with(s.skillsCreate).io("SkillInput", "Skill"),
		r("PUT", "/skills/{name}", "Knowledge", "skillsUpdate", "Changes a skill; one that comes with Farranest is replaced by yours", "admin").person().with(s.skillsUpdate).io("SkillInput", "Skill"),
		r("DELETE", "/skills/{name}", "Knowledge", "skillsDelete", "Deletes one of your skills; if it replaced one that comes with Farranest, that one is back", "admin").person().with(s.skillsDelete).io("", "Object"),
		r("PUT", "/skills/{name}/enabled", "Knowledge", "skillsEnable", "Turns a skill on or off", "admin").person().with(s.skillsEnable).io("SkillEnabled", "Object"),
	}
}

func (s *Server) knowledgeSearch(w http.ResponseWriter, r *http.Request, c *req) {
	out, err := s.Knowledge.Search(r.Context(), r.URL.Query().Get("q"))
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) knowledgeRead(w http.ResponseWriter, r *http.Request, c *req) {
	d, ok := s.Knowledge.Read(r.URL.Query().Get("ref"))
	if !ok {
		writeErr(w, 404, "not_found", "No skill in use and no page has that ref: take it from the search")
		return
	}
	writeJSON(w, 200, d)
}

func (s *Server) skillsList(w http.ResponseWriter, r *http.Request, c *req) {
	writeJSON(w, 200, s.Knowledge.Skills())
}

type skillInput struct {
	Text string `json:"text"`
}

func (s *Server) skillsCreate(w http.ResponseWriter, r *http.Request, c *req) {
	s.saveSkill(w, r, c, "")
}

func (s *Server) skillsUpdate(w http.ResponseWriter, r *http.Request, c *req) {
	s.saveSkill(w, r, c, r.PathValue("name"))
}

// saveSkill writes it. With a name, the header must say the same: another name
// would leave the old one there too.
func (s *Server) saveSkill(w http.ResponseWriter, r *http.Request, c *req, name string) {
	var in skillInput
	if !decode(w, r, &in) {
		return
	}
	k, err := knowledge.Parse(in.Text)
	if err == nil {
		exists := slices.ContainsFunc(s.Knowledge.Skills(), func(x knowledge.Skill) bool { return x.Name == k.Name })
		switch {
		case name == "" && exists:
			writeErr(w, 409, "exists", fmt.Sprintf("There is already a skill called “%s”: edit it, or use another name", k.Name))
			return
		case name != "" && name != k.Name:
			writeErr(w, 400, "invalid_skill", fmt.Sprintf("The header says “%s” and the folder “%s”: they must be the same", k.Name, name))
			return
		}
	}
	var before *string
	if text, ok := s.Knowledge.OwnText(k.Name); ok {
		before = &text
	}
	if err == nil {
		k, err = s.Knowledge.Save(in.Text)
	}
	var inv knowledge.ErrInvalid
	switch {
	case errors.As(err, &inv):
		writeErr(w, 400, "invalid_skill", inv.Msg)
		return
	case err != nil:
		writeErr(w, 500, "internal", err.Error())
		return
	}
	s.recordSkill(r.Context(), c, "skill.save", k.Name, "Skill “%s” saved", before)
	writeJSON(w, 200, k)
}

// skillUndo is the person's file as it was; nil: there was none.
type skillUndo struct {
	Name string  `json:"name"`
	Text *string `json:"text"`
}

func (s *Server) recordSkill(ctx context.Context, c *req, action, name, summary string, before *string) {
	s.Audit.Record(ctx, c.actor(), action, "skill:"+name, fmt.Sprintf(summary, name), audit.NewUndo("skill.restore", skillUndo{name, before}))
	s.Hub.Publish("settings", map[string]string{"section": "skills"})
}

func (s *Server) skillsDelete(w http.ResponseWriter, r *http.Request, c *req) {
	name := r.PathValue("name")
	text, _ := s.Knowledge.OwnText(name)
	if err := s.Knowledge.Delete(name); errors.Is(err, knowledge.ErrNotFound) {
		writeErr(w, 404, "not_found", "There is no skill of yours with that name; one that comes with Farranest can be turned off")
		return
	} else if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	s.recordSkill(r.Context(), c, "skill.delete", name, "Skill “%s” deleted", &text)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) skillsEnable(w http.ResponseWriter, r *http.Request, c *req) {
	name := r.PathValue("name")
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Enabled == nil {
		writeErr(w, 400, "bad_request", "Say whether it is on: enabled, true or false")
		return
	}
	if !slices.ContainsFunc(s.Knowledge.Skills(), func(k knowledge.Skill) bool { return k.Name == name }) {
		writeErr(w, 404, "not_found", "There is no skill with that name")
		return
	}
	prev, err := s.Settings.Update(r.Context(), func(all *settings.All) error {
		off := slices.DeleteFunc(slices.Clone(all.Skills.Off), func(n string) bool { return n == name })
		if !*in.Enabled {
			off = append(off, name)
		}
		all.Skills.Off = off
		return nil
	})
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	summary := "Skill “%s” turned off"
	if *in.Enabled {
		summary = "Skill “%s” turned on"
	}
	s.Audit.Record(r.Context(), c.actor(), "settings.skills", "settings:skills", fmt.Sprintf(summary, name), audit.NewUndo("settings.restore", prev))
	s.Hub.Publish("settings", map[string]string{"section": "skills"})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) registerSkillUndo() {
	s.Audit.HandleBack("skill.restore", func(_ context.Context, data json.RawMessage) *audit.Undo {
		var d skillUndo
		json.Unmarshal(data, &d)
		now := skillUndo{Name: d.Name}
		if text, ok := s.Knowledge.OwnText(d.Name); ok {
			now.Text = &text
		}
		return audit.NewUndo("skill.restore", now)
	}, func(_ context.Context, data json.RawMessage) error {
		var d skillUndo
		if err := json.Unmarshal(data, &d); err != nil {
			return err
		}
		defer s.Hub.Publish("settings", map[string]string{"section": "skills"})
		if d.Text != nil {
			return s.Knowledge.Restore(d.Name, *d.Text)
		}
		if err := s.Knowledge.Delete(d.Name); !errors.Is(err, knowledge.ErrNotFound) {
			return err
		}
		return nil
	})
}
