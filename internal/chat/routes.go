package chat

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/farravid/farranest/internal/caller"
)

// Route is one chat operation; cmd/farranest registers them as person-only API
// routes (ARCHITECTURE.md, «Chat», API).
type Route struct {
	Method, Path, Summary, OperationID string
	Request, Response                  string
	Admin                              bool // needs the admin scope (besides being a person)
	Stream                             bool // text/event-stream
	Handler                            func(w http.ResponseWriter, r *http.Request, c caller.Caller)
}

func (s *Service) Routes() []Route {
	return []Route{
		{Method: "GET", Path: "/api/v1/chat/status", Summary: "Whether AI chat is available and which tools your user sees", OperationID: "chatStatus", Response: "ChatStatus", Handler: s.hStatus},
		{Method: "GET", Path: "/api/v1/chat/server", Summary: "What the AI server is doing right now (only RustingStrata reports it; otherwise null)", OperationID: "chatServer", Response: "AiServerStats", Handler: s.hServer},
		{Method: "GET", Path: "/api/v1/chat/conversations", Summary: "Your conversations with the AI", OperationID: "chatList", Response: "[]ChatConversation", Handler: s.hList},
		{Method: "POST", Path: "/api/v1/chat/conversations", Summary: "Starts a conversation", OperationID: "chatCreate", Request: "ChatConversationInput", Response: "ChatConversation", Handler: s.hCreate},
		{Method: "DELETE", Path: "/api/v1/chat/conversations", Summary: "Deletes all your conversations", OperationID: "chatDeleteAll", Response: "Object", Handler: s.hDeleteAll},
		{Method: "GET", Path: "/api/v1/chat/conversations/{id}", Summary: "A conversation with its messages", OperationID: "chatGet", Response: "ChatConversationDetail", Handler: s.hGet},
		{Method: "PATCH", Path: "/api/v1/chat/conversations/{id}", Summary: "Changes a conversation's title", OperationID: "chatRename", Request: "ChatConversationInput", Response: "ChatConversation", Handler: s.hRename},
		{Method: "DELETE", Path: "/api/v1/chat/conversations/{id}", Summary: "Deletes a conversation", OperationID: "chatDelete", Response: "Object", Handler: s.hDelete},
		{Method: "POST", Path: "/api/v1/chat/conversations/{id}/messages", Summary: "Sends a message; the answer arrives as an event stream (message, delta, tool, confirm, error, done)", OperationID: "chatSend", Request: "ChatSend", Stream: true, Handler: s.hSend},
		{Method: "POST", Path: "/api/v1/chat/actions/{id}", Summary: "Confirms or cancels a chat card; the turn continues as an event stream", OperationID: "chatDecide", Request: "ChatDecision", Stream: true, Handler: s.hDecide},
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": code, "message": msg})
}

func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusNotFound, "not_found", "Not found")
		return 0, false
	}
	return id, true
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "bad_request", "The request body is not valid JSON")
		return false
	}
	return true
}

func fail(w http.ResponseWriter, err error) {
	var un *UnavailableError
	switch {
	case errors.Is(err, ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", "It does not exist or is not yours")
	case errors.Is(err, ErrBusy):
		writeErr(w, http.StatusConflict, "busy", "The AI is still answering in this conversation")
	case errors.Is(err, ErrDecided):
		writeErr(w, http.StatusConflict, "decided", "This card is already decided")
	case errors.Is(err, ErrExpired):
		writeErr(w, http.StatusConflict, "expired", "This card expired: ask the AI again")
	case errors.As(err, &un):
		writeErr(w, http.StatusConflict, "ai_"+un.Reason, un.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

func (s *Service) hStatus(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	writeJSON(w, 200, s.Status(c))
}

func (s *Service) hList(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	list, err := s.List(r.Context(), c.UserID)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, list)
}

func (s *Service) hServer(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	writeJSON(w, 200, s.Server(r.Context()))
}

func (s *Service) hCreate(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	var in struct {
		Title string `json:"title"`
	}
	if !decode(w, r, &in) {
		return
	}
	conv, err := s.Create(r.Context(), c.UserID, in.Title)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, conv)
}

func (s *Service) hGet(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	conv, msgs, err := s.Get(r.Context(), c.UserID, id)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, struct {
		Conversation
		Messages []Message `json:"messages"`
	}{conv, msgs})
}

func (s *Service) hRename(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in struct {
		Title string `json:"title"`
	}
	if !decode(w, r, &in) {
		return
	}
	conv, err := s.Rename(r.Context(), c.UserID, id, in.Title)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, conv)
}

func (s *Service) hDelete(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.Delete(r.Context(), c.UserID, id); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Service) hDeleteAll(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	n, err := s.DeleteAll(r.Context(), c.UserID)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "deleted": n})
}

// stream writes Server-Sent Events, one flush per event.
type stream struct {
	mu sync.Mutex
	w  http.ResponseWriter
	rc *http.ResponseController
}

func newStream(w http.ResponseWriter) *stream {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	st := &stream{w: w, rc: http.NewResponseController(w)}
	st.rc.Flush()
	return st
}

func (st *stream) emit(event string, data any) {
	b, _ := json.Marshal(data)
	st.mu.Lock()
	defer st.mu.Unlock()
	io.WriteString(st.w, "event: "+event+"\ndata: ")
	st.w.Write(b)
	io.WriteString(st.w, "\n\n")
	st.rc.Flush()
}

func (s *Service) hSend(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in struct {
		Text string `json:"text"`
		Page string `json:"page"` // route of the page the person has open
	}
	if !decode(w, r, &in) {
		return
	}
	in.Text = strings.TrimSpace(in.Text)
	if in.Text == "" || utf8.RuneCountInString(in.Text) > 4000 {
		writeErr(w, http.StatusBadRequest, "invalid_text", "The message must be between 1 and 4000 characters")
		return
	}
	if len(in.Page) > 500 {
		in.Page = ""
	}
	t, err := s.Begin(r.Context(), c, id)
	if err != nil {
		fail(w, err)
		return
	}
	defer t.Release()
	t.Send(r.Context(), in.Text, in.Page, newStream(w).emit)
}

func (s *Service) hDecide(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in struct {
		Confirm *bool `json:"confirm"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Confirm == nil {
		writeErr(w, http.StatusBadRequest, "invalid_decision", "confirm is missing: true or false")
		return
	}
	t, err := s.BeginDecision(r.Context(), c, id)
	if err != nil {
		fail(w, err)
		return
	}
	defer t.Release()
	t.Decide(r.Context(), *in.Confirm, newStream(w).emit)
}
