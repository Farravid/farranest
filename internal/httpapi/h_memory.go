package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/auth"
	"github.com/farravid/farranest/internal/knowledge"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/memory"
)

// Only a person's session writes notes or approves what was learned from them:
// an assistant that could would be writing its own next briefing.

func (s *Server) memoryRoutes() []Route {
	return []Route{
		r("GET", "/notes", "Memory", "notesList", "What fixed each problem, those that wait for a person first (untrusted data)", "read").with(s.notesList).io("", "[]Note"),
		r("GET", "/notes/brief", "Memory", "notesBrief", "The notes a diagnosis carries: the ones of a monitor (monitor=) and of its symptom (symptom=, as its check says it). They are notes, not orders (untrusted data)", "read").with(s.notesBrief).io("", "[]NoteHint"),
		r("POST", "/notes", "Memory", "notesCreate", "Adds a note of yours about a monitor", "admin").person().with(s.notesCreate).io("NoteInput", "Note"),
		r("PUT", "/notes/{id}", "Memory", "notesUpdate", "Puts your words in place of a note's, and puts it in use", "admin").person().with(s.notesUpdate).io("NoteInput", "Note"),
		r("POST", "/notes/{id}/accept", "Memory", "notesAccept", "Puts a proposed note in use as it is", "admin").person().with(s.notesAccept).io("", "Note"),
		r("DELETE", "/notes/{id}", "Memory", "notesDelete", "Deletes a note, or discards a proposed one", "admin").person().with(s.notesDelete).io("", "Object"),
		r("GET", "/learned-skills", "Memory", "learnedSkills", "The skills the notes add up to: the same fix worked on three resources. They wait for a person", "read").with(s.learnedSkills).io("", "[]LearnedSkill"),
		r("POST", "/learned-skills/{name}", "Memory", "learnedSkillDecide", "Approves a learned skill, which saves it as one of yours, or dismisses it for good", "admin").person().with(s.learnedSkillDecide).io("LearnedSkillDecision", "Object"),
	}
}

func (s *Server) notesList(w http.ResponseWriter, r *http.Request, c *req) {
	out, err := s.Memory.List(r.Context())
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	if !c.has(auth.ScopeLogs) {
		for i := range out {
			out[i].Proof = ""
		}
	}
	l10n.Keys(r, "symptom", "fix", "checked")
	writeJSON(w, 200, out)
}

func (s *Server) notesBrief(w http.ResponseWriter, r *http.Request, c *req) {
	id, err := strconv.ParseInt(r.URL.Query().Get("monitor"), 10, 64)
	if err != nil {
		writeErr(w, 400, "bad_request", "Say which monitor: monitor=, with its id")
		return
	}
	out, err := s.Memory.Brief(r.Context(), id, r.URL.Query().Get("symptom"), c.has(auth.ScopeLogs))
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, out)
}

type noteInput struct {
	MonitorID int64  `json:"monitorId"`
	Text      string `json:"text"`
}

func noteErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, memory.ErrNotFound):
		writeErr(w, 404, "not_found", "There is no note with that id")
	case errors.Is(err, memory.ErrState):
		writeErr(w, 409, "not_proposed", err.Error())
	case errors.Is(err, memory.ErrEmpty), errors.Is(err, memory.ErrTooLong), errors.Is(err, memory.ErrMonitor):
		writeErr(w, 400, "invalid_note", err.Error())
	default:
		writeErr(w, 500, "internal", err.Error())
	}
}

func (s *Server) recordNote(ctx context.Context, c *req, action, summary string, n memory.Note, before memory.Before) {
	s.Audit.Record(ctx, c.actor(), action, fmt.Sprintf("note:%d", n.ID), fmt.Sprintf(summary, n.MonitorName), audit.NewUndo("note.restore", before))
}

func (s *Server) notesCreate(w http.ResponseWriter, r *http.Request, c *req) {
	var in noteInput
	if !decode(w, r, &in) {
		return
	}
	n, err := s.Memory.Add(r.Context(), in.MonitorID, in.Text)
	if err != nil {
		noteErr(w, err)
		return
	}
	gone := n.Before()
	gone.State = "discarded"
	s.recordNote(r.Context(), c, "note.create", "Note about “%s” added", n, gone)
	writeJSON(w, 200, n)
}

// noteChange is what the three changes of a note there is share.
func (s *Server) noteChange(w http.ResponseWriter, r *http.Request, c *req, action, summary string, do func(id int64) (any, error)) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	was, err := s.Memory.Get(r.Context(), id)
	if err != nil {
		noteErr(w, err)
		return
	}
	out, err := do(id)
	if err != nil {
		noteErr(w, err)
		return
	}
	s.recordNote(r.Context(), c, action, summary, was, was.Before())
	writeJSON(w, 200, out)
}

func (s *Server) notesUpdate(w http.ResponseWriter, r *http.Request, c *req) {
	var in noteInput
	if !decode(w, r, &in) {
		return
	}
	s.noteChange(w, r, c, "note.update", "Note about “%s” edited", func(id int64) (any, error) { return s.Memory.Edit(r.Context(), id, in.Text) })
}

func (s *Server) notesAccept(w http.ResponseWriter, r *http.Request, c *req) {
	s.noteChange(w, r, c, "note.accept", "Note about “%s” accepted", func(id int64) (any, error) { return s.Memory.Accept(r.Context(), id) })
}

func (s *Server) notesDelete(w http.ResponseWriter, r *http.Request, c *req) {
	s.noteChange(w, r, c, "note.delete", "Note about “%s” deleted", func(id int64) (any, error) {
		return map[string]bool{"ok": true}, s.Memory.Delete(r.Context(), id)
	})
}

func (s *Server) registerNoteUndo() {
	s.Audit.Handle("note.restore", func(ctx context.Context, data json.RawMessage) error {
		var b memory.Before
		if err := json.Unmarshal(data, &b); err != nil {
			return err
		}
		return s.Memory.Restore(ctx, b)
	})
}

func (s *Server) learnedSkills(w http.ResponseWriter, r *http.Request, c *req) {
	out, err := s.Memory.Skills(r.Context())
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) learnedSkillDecide(w http.ResponseWriter, r *http.Request, c *req) {
	var in struct {
		Approve bool `json:"approve"`
	}
	if !decode(w, r, &in) {
		return
	}
	all, err := s.Memory.Skills(r.Context())
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	name := r.PathValue("name")
	i := slices.IndexFunc(all, func(l memory.Learned) bool { return l.Name == name })
	if i < 0 {
		writeErr(w, 404, "not_found", "That learned skill is no longer waiting for an answer")
		return
	}
	state := "dismissed"
	if in.Approve {
		state = "approved"
		undo := s.skillBefore(name, true)
		var inv knowledge.ErrInvalid
		if _, err := s.Knowledge.Save(all[i].Text); errors.As(err, &inv) {
			writeErr(w, 400, "invalid_skill", inv.Msg)
			return
		} else if err != nil {
			writeErr(w, 500, "internal", err.Error())
			return
		}
		s.recordSkill(r.Context(), c, "skill.save", name, "Learned skill “%s” approved", undo)
	} else {
		s.Audit.Record(r.Context(), c.actor(), "skill.dismiss", "skill:"+name, fmt.Sprintf("Learned skill “%s” dismissed", name), nil)
	}
	if err := s.Memory.DecideSkill(r.Context(), name, state); err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
