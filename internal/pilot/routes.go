package pilot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/settings"
)

// Route is one API operation; cmd/farranest turns it into an httpapi.Route.
type Route struct {
	Method, Path, Summary, OperationID string
	Request, Response                  string
	Scope                              string
	PersonOnly                         bool
	Handler                            func(w http.ResponseWriter, r *http.Request, c caller.Caller)
}

func (p *Pilot) Routes() []Route {
	return []Route{
		{Method: "GET", Path: "/api/v1/pilot", Scope: "read", OperationID: "pilotStatus", Response: "PilotStatus",
			Summary: "Autopilot status and policy", Handler: p.hStatus},
		{Method: "PUT", Path: "/api/v1/pilot", Scope: "admin", PersonOnly: true, OperationID: "pilotPut", Request: "PilotSettingsInput", Response: "PilotStatus",
			Summary: "Changes the pilot's policy (only a person from the web: no API keys, no MCP, no AI)", Handler: p.hPut},
		{Method: "GET", Path: "/api/v1/pilot/actions", Scope: "read", OperationID: "pilotActions", Response: "[]PilotAction",
			Summary: "What the pilot did and proposed, newest first (state, action, limit)", Handler: p.hActions},
		{Method: "POST", Path: "/api/v1/pilot/actions/{id}/undo", Scope: "admin", OperationID: "pilotUndo", Response: "PilotAction",
			Summary: "Undoes a pilot action", Handler: p.hUndo},
		{Method: "POST", Path: "/api/v1/pilot/actions/{id}/command", Scope: "admin", PersonOnly: true, OperationID: "pilotCommand", Response: "PilotCommand",
			Summary: "What a person has to know to decide on a command an agent proposed. Looks at the problem again and ends the proposal if it is no longer needed. Runs nothing", Handler: p.hCommand},
		{Method: "POST", Path: "/api/v1/pilot/run", Scope: "admin", OperationID: "pilotRun", Response: "Object",
			Summary: "Looks now for what needs doing", Handler: p.hRun},
		{Method: "GET", Path: "/api/v1/pilot/digest", Scope: "read", OperationID: "pilotDigest", Response: "PilotDigest",
			Summary: "The daily or weekly summary (period: day or week)", Handler: p.hDigest},
		{Method: "POST", Path: "/api/v1/pilot/digest/send", Scope: "admin", OperationID: "pilotDigestSend", Response: "Object",
			Summary: "Sends the summary now through ntfy and the webhook", Handler: p.hDigestSend},
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": code, "message": msg})
}

type policyView struct {
	ID           string  `json:"id"`
	Title        string  `json:"title"`
	Description  string  `json:"description"`
	Mode         string  `json:"mode"`
	Default      string  `json:"default"`
	Locked       bool    `json:"locked"`
	LockedReason *string `json:"lockedReason"`
	Reversible   bool    `json:"reversible"`
}

type Status struct {
	Paused          bool           `json:"paused"`
	MaxPerHour      int            `json:"maxPerHour"`
	UsedThisHour    int            `json:"usedThisHour"`
	UseAI           bool           `json:"useAI"`
	AllowExternalAI bool           `json:"allowExternalAI"`
	AI              AIInfo         `json:"ai"`
	Policies        []policyView   `json:"policies"`
	Digest          digestView     `json:"digest"`
	Counts          map[string]int `json:"counts"`
}

type digestView struct {
	settings.PilotDigest
	LastDailyAt  *time.Time `json:"lastDailyAt"`
	LastWeeklyAt *time.Time `json:"lastWeeklyAt"`
}

func (p *Pilot) Status(ctx context.Context) Status {
	set := p.settings()
	st := Status{Paused: set.Paused, MaxPerHour: set.MaxPerHour, UsedThisHour: p.UsedThisHour(ctx), UseAI: set.UseAI,
		AllowExternalAI: set.AllowExternalAI, Policies: []policyView{}, Counts: p.counts(ctx)}
	if p.AI != nil {
		_, st.AI = p.AI()
	}
	for _, id := range settings.PilotActions {
		h := p.handler(id)
		if h == nil {
			continue
		}
		v := policyView{ID: id, Title: h.Title, Description: h.Description, Mode: set.Mode(id), Default: "ask", Reversible: h.Reversible}
		if h.Locked != "" {
			v.Locked, v.LockedReason, v.Default = true, &h.Locked, "ask"
		}
		st.Policies = append(st.Policies, v)
	}
	st.Digest = digestView{PilotDigest: set.Digest, LastDailyAt: p.stateTime(ctx, "last_daily"), LastWeeklyAt: p.stateTime(ctx, "last_weekly")}
	return st
}

func (p *Pilot) hStatus(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	l10n.Keys(r, "title", "description")
	writeJSON(w, 200, p.Status(r.Context()))
}

type settingsInput struct {
	Paused          *bool             `json:"paused"`
	MaxPerHour      *int              `json:"maxPerHour"`
	UseAI           *bool             `json:"useAI"`
	AllowExternalAI *bool             `json:"allowExternalAI"`
	Policies        map[string]string `json:"policies"`
	Digest          *struct {
		Daily   *bool   `json:"daily"`
		Weekly  *bool   `json:"weekly"`
		At      *string `json:"at"`
		Weekday *int    `json:"weekday"`
	} `json:"digest"`
}

var hhmm = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

// ApplyInput validates a change of policy and applies it to a copy.
func (p *Pilot) ApplyInput(cur settings.Pilot, in settingsInput) (settings.Pilot, error) {
	next := cur.Clone()
	if in.Paused != nil {
		next.Paused = *in.Paused
	}
	if in.MaxPerHour != nil {
		if *in.MaxPerHour < 1 || *in.MaxPerHour > 100 {
			return cur, errors.New("the hourly cap goes from 1 to 100")
		}
		next.MaxPerHour = *in.MaxPerHour
	}
	if in.UseAI != nil {
		next.UseAI = *in.UseAI
	}
	if in.AllowExternalAI != nil {
		next.AllowExternalAI = *in.AllowExternalAI
	}
	for id, mode := range in.Policies {
		h := p.handler(id)
		if h == nil {
			return cur, fmt.Errorf("unknown action: %s", id)
		}
		if mode != "auto" && mode != "ask" && mode != "never" {
			return cur, fmt.Errorf("invalid mode for %s: %s", id, mode)
		}
		if mode == "auto" && h.Locked != "" {
			return cur, fmt.Errorf("%s cannot be automatic: %s", h.Title, h.Locked)
		}
		next.Policies[id] = mode
	}
	if d := in.Digest; d != nil {
		if d.Daily != nil {
			next.Digest.Daily = *d.Daily
		}
		if d.Weekly != nil {
			next.Digest.Weekly = *d.Weekly
		}
		if d.At != nil {
			if !hhmm.MatchString(*d.At) {
				return cur, errors.New("the summary time goes in HH:MM format")
			}
			next.Digest.At = *d.At
		}
		if d.Weekday != nil {
			if *d.Weekday < 1 || *d.Weekday > 7 {
				return cur, errors.New("the weekly summary day goes from 1 (Monday) to 7 (Sunday)")
			}
			next.Digest.Weekday = *d.Weekday
		}
	}
	return next, nil
}

// hPut: the route is person-only, but this checks again: the policy is the
// pilot's limit and nothing automatic may move it.
func (p *Pilot) hPut(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	if c.Kind != "user" {
		writeErr(w, 403, "person_only", "Only a person can change the pilot, from the web")
		return
	}
	var in settingsInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		writeErr(w, 400, "bad_request", "The request body is not valid JSON")
		return
	}
	if p.Update == nil {
		writeErr(w, 503, "unavailable", "The settings cannot be saved")
		return
	}
	var verr error
	prev, err := p.Update(r.Context(), func(cur *settings.Pilot) error {
		next, e := p.ApplyInput(*cur, in)
		if e != nil {
			verr = e
			return e
		}
		*cur = next
		return nil
	})
	if verr != nil {
		writeErr(w, 400, "invalid", verr.Error())
		return
	}
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	if p.Audit != nil {
		what := "Changed the pilot's policy"
		if in.Paused != nil {
			what = map[bool]string{true: "Paused the autopilot", false: "Resumed the autopilot"}[*in.Paused]
		}
		p.Audit.Record(r.Context(), c.Actor, "settings.pilot", "settings:pilot", what, auditRestore(prev))
	}
	p.publish(map[string]any{"settings": true})
	writeJSON(w, 200, p.Status(r.Context()))
}

func (p *Pilot) hActions(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	l10n.Keys(r, "title", "reason", "result", "note")
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	list, err := p.ListBefore(r.Context(), q.Get("state"), q.Get("action"), q.Get("origin"), limit, before)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, list)
}

func (p *Pilot) hUndo(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	id, ok := handsoff.ID(r.PathValue("id"))
	if !ok {
		writeErr(w, 400, "bad_id", "")
		return
	}
	switch err := p.UndoAction(r.Context(), id, c.Actor); {
	case errors.Is(err, sql.ErrNoRows):
		writeErr(w, 404, "not_found", "That action does not exist")
		return
	case errors.Is(err, ErrNotUndoable):
		writeErr(w, 409, "not_undoable", "This action cannot be undone or was already undone")
		return
	case err != nil:
		writeErr(w, 502, "undo_failed", err.Error())
		return
	}
	a, _ := p.get(r.Context(), id)
	writeJSON(w, 200, a)
}

func (p *Pilot) hRun(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	n := p.detect(r.Context(), true)
	writeJSON(w, 200, map[string]int{"proposed": n})
}

func (p *Pilot) hDigest(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	l10n.Keys(r, "text", "title", "reason", "result", "note")
	writeJSON(w, 200, p.BuildDigest(r.Context(), r.URL.Query().Get("period"), l10n.Lang(r)))
}

func (p *Pilot) hDigestSend(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	period := r.URL.Query().Get("period")
	if !strings.Contains("day week", period) || period == "" {
		period = "day"
	}
	writeJSON(w, 200, map[string]bool{"sent": p.SendDigest(r.Context(), period, true)})
}

// auditRestore lets a person undo a policy change from the audit, like any
// other settings change.
func auditRestore(prev any) *audit.Undo {
	if prev == nil {
		return nil
	}
	return audit.NewUndo("settings.restore", prev)
}
