package chat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/l10n"
)

// Route is one chat operation; cmd/farranest registers them as person-only API
// routes (ARCHITECTURE.md, «Chat», API).
type Route struct {
	Method, Path, Summary, OperationID string
	Request, Response                  string
	Admin                              bool // needs the admin scope (besides being a person)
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
		{Method: "POST", Path: "/api/v1/chat/conversations/{id}/messages", Summary: "Sends a message. The answer goes on by itself and arrives as chat-turn events in /events; with a turn under way, the message joins it", OperationID: "chatSend", Request: "ChatSend", Response: "Object", Handler: s.hSend},
		{Method: "POST", Path: "/api/v1/chat/actions/{id}", Summary: "Confirms or cancels a chat card; the turn goes on by itself", OperationID: "chatDecide", Request: "ChatDecision", Response: "Object", Handler: s.hDecide},
		{Method: "POST", Path: "/api/v1/chat/conversations/{id}/stop", Summary: "Stops the answer under way, and the approved command it waits for; any other change already begun finishes", OperationID: "chatStop", Response: "Object", Handler: s.hStop},
		{Method: "POST", Path: "/api/v1/chat/conversations/{id}/continue", Summary: "Continues an answer that was stopped, failed or was cut by a restart", OperationID: "chatContinue", Response: "Object", Handler: s.hContinue},
		{Method: "POST", Path: "/api/v1/chat/conversations/{id}/seen", Summary: "Says that the person saw the answer end, so no notice is sent", OperationID: "chatSeen", Response: "Object", Handler: s.hSeen},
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
	case errors.Is(err, ErrNothing):
		writeErr(w, http.StatusConflict, "nothing_to_continue", "There is nothing to continue in this conversation")
	case errors.As(err, &un):
		writeErr(w, http.StatusConflict, "ai_"+un.Reason, un.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

// CallKeys are the keys of a call whose strings Farranest writes, for l10n.Keys. The
// names among them are of its own things: the others stay as a person wrote them.
var CallKeys = []string{"tools.title", "call.title", "action.result", "action.why",
	"names.runbookId", "names.agentId", "names.auditId", "names.actionId"}

func (s *Service) hStatus(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	l10n.Keys(r, "tools.title")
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
	l10n.Keys(r, CallKeys...)
	conv, msgs, turn, err := s.Open(r.Context(), c.UserID, id)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, struct {
		Conversation
		Messages []Message  `json:"messages"`
		Turn     *TurnState `json:"turn"`
	}{conv, msgs, turn})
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

// start answers at once and leaves the turn running: what happens in it reaches
// the pages of its person through the hub's events (chat-turn).
func start(w http.ResponseWriter, t *Turn, run func(ctx context.Context, emit Emit)) {
	t.Go(run)
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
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
	// With a turn under way the message joins it. One that is just ending takes no
	// more: this waits for it to end and starts another.
	for tries := 0; ; tries++ {
		t, err := s.Begin(r.Context(), c, id)
		if err == nil {
			start(w, t, func(ctx context.Context, emit Emit) { t.Send(ctx, in.Text, in.Page, emit) })
			return
		}
		if errors.Is(err, ErrBusy) {
			if err = s.Say(r.Context(), id, in.Text, in.Page); err == nil {
				writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
				return
			}
		}
		if !errors.Is(err, ErrBusy) || tries == 50 {
			fail(w, err)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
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
	start(w, t, func(ctx context.Context, emit Emit) { t.Decide(ctx, *in.Confirm, emit) })
}

func (s *Service) hContinue(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	t, err := s.BeginContinue(r.Context(), c, id)
	if err != nil {
		fail(w, err)
		return
	}
	start(w, t, t.Continue)
}

func (s *Service) hStop(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	s.told(w, r, c, func(ctx context.Context, _, conv int64) error { return s.stopAll(ctx, c, conv) })
}
func (s *Service) hSeen(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	s.told(w, r, c, s.Seen)
}

func (s *Service) told(w http.ResponseWriter, r *http.Request, c caller.Caller, do func(ctx context.Context, userID, conv int64) error) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := do(r.Context(), c.UserID, id); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
