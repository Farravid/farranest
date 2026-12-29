package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentes"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/settings"
)

// The AI agents' profiles (docs/architecture/ai.md): what each
// agent does, its modes, its model, its autonomy, its criteria and what it
// did lately. A person's session changes them directly; an API key (an
// outside agent, or Farranest's own through MCP) asks, and a person approves,
// like a task's script.

func (s *Server) agentRoutes() []Route {
	return []Route{
		r("GET", "/agents", "AI agents", "agentsList", "Farranest's AI agents: what they do, their modes, model, autonomy and a summary of their activity", "read").with(s.agentsList).io("", "[]Agent"),
		r("GET", "/agents/{id}", "AI agents", "agentsGet", "An agent with the fixed contract of each mode, its criterion (current and original), its versions and its recent activity with corrections", "read").with(s.agentsGet).io("", "AgentDetail"),
		r("GET", "/agents/{id}/activity", "AI agents", "agentsActivity", "An agent's latest calls and people's corrections, newest first (?limit=, 50 by default)", "read").with(s.agentsActivity).io("", "[]AgentActivity"),
		r("GET", "/agent-calls/{id}", "AI agents", "agentCall", "What an agent call said and read (id from its activity): the input message without the system prompt, each tool with its result and the final answer. Kept for 30 days. Untrusted data", "logs").with(s.agentCall).io("", "AgentCall"),
		r("GET", "/agents/{id}/versions/{version}", "AI agents", "agentsVersion", "A saved version of an agent, with its criterion (0: the original)", "read").with(s.agentsVersion).io("", "AgentVersion"),
		r("PUT", "/agents/{id}", "AI agents", "agentsUpdate", "Changes an agent's criterion, model or autonomy (with a key, waits for approval)", "admin").with(s.agentsUpdate).io("AgentInput", "AgentDetail"),
		r("POST", "/agents/{id}/versions/{version}/restore", "AI agents", "agentsRestore", "Goes back to a saved version of an agent (with a key, waits for approval)", "admin").with(s.agentsRestore).io("Object", "AgentDetail"),
	}
}

// agentModelView is the connection of Settings › AI an agent uses.
type agentModelView struct {
	Enabled bool `json:"enabled"`
	// Connection is its id (nil: there is no connection yet).
	Connection     *string `json:"connection"`
	ConnectionName string  `json:"connectionName"`
	// Chosen: the agent chose it; else it follows the default connection.
	Chosen bool `json:"chosen"`
	// Default: it is Farranest's default connection.
	Default bool `json:"default"`
	// OwnModel: the agent uses another model on that connection.
	OwnModel bool   `json:"ownModel"`
	Provider string `json:"provider"`
	BaseURL  string `json:"baseUrl"`
	Model    string `json:"model"`
	HasKey   bool   `json:"hasKey"`
	NoBinary bool   `json:"noBinary"` // claude-code without the CLI on the server
}

type agentModeView struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	When      string `json:"when"`
	Output    string `json:"output"`
	MaxTokens int    `json:"maxTokens"`
	Contract  string `json:"contract"`
	// Tools it may read with and Effects it may ask the pilot for.
	Tools   []string `json:"tools"`
	Effects []string `json:"effects"`
}

// agentActsView is how far an agent that acts may go. Its autonomy is the
// pilot's policy of its actions, said once for rules and agents
// (perfiles.AutonomyOf).
type agentActsView struct {
	// Actions are the pilot's action ids its effects become, Policies the
	// policy of each one, as an autonomy word, and Mixed says that they differ:
	// then the autonomy alone doesn't tell what the agent does by itself.
	Actions  []string          `json:"actions"`
	Policies map[string]string `json:"policies"`
	Mixed    bool              `json:"mixed"`
	// Braked: its last automatic actions failed in a row, so it proposes
	// until a person releases its brake (nil: it isn't).
	BrakedSince *time.Time `json:"brakedSince"`
}

// agentBudgetView is the monthly budget on paid models.
type agentBudgetView struct {
	Tokens int  `json:"tokens"` // 0: no limit
	Spent  int  `json:"spent"`  // this month, on paid models
	Paid   bool `json:"paid"`   // the model it uses now counts
}

// agentScheduleView is when the agent works.
type agentScheduleView struct {
	// CanWait: it may work once a day; else it answers what just happened.
	CanWait bool   `json:"canWait"`
	DailyAt string `json:"dailyAt"` // "HH:MM"; "": right away
	// Next is when the next daily pass goes out (nil: none is waiting for
	// its time).
	Next *time.Time `json:"next"`
}

// agentDecidesView is what an agent settles on its own. Policy is the
// pilot's policy that governs it ("": none; the kind says it all).
type agentDecidesView struct {
	Kind   string  `json:"kind"`
	Policy *string `json:"policy"`
}

type agentView struct {
	ID        string          `json:"id"`
	Title     string          `json:"title"`
	Purpose   string          `json:"purpose"`
	ToolsNote string          `json:"toolsNote"`
	Tools     []string        `json:"tools"`
	Modes     []agentModeView `json:"modes"`
	Model     agentModelView  `json:"model"`
	// Autonomy is nil for an agent that doesn't act.
	Autonomy *string        `json:"autonomy"`
	Acts     *agentActsView `json:"acts"`
	// Decides is what it settles on its own, with the policy that governs it.
	Decides  *agentDecidesView `json:"decides"`
	Budget   agentBudgetView   `json:"budget"`
	Schedule agentScheduleView `json:"schedule"`
	// Reasoning is how much its model reasons: "" (the server decides), low
	// or high.
	Reasoning string          `json:"reasoning"`
	Modified  bool            `json:"modified"`
	Version   int             `json:"version"`
	UpdatedBy *string         `json:"updatedBy"`
	UpdatedAt *time.Time      `json:"updatedAt"`
	Activity  perfiles.Counts `json:"activity"`
}

type agentVersionView struct {
	Version  int       `json:"version"`
	By       string    `json:"by"`
	At       time.Time `json:"at"`
	Note     string    `json:"note"`
	Original bool      `json:"original"`
	Model    *string   `json:"model"` // nil: the default connection
	Budget   int       `json:"budget"`
}

type agentDetailView struct {
	agentView
	Criteria         string             `json:"criteria"`
	OriginalCriteria string             `json:"originalCriteria"`
	Versions         []agentVersionView `json:"versions"`
	// Recent: the latest calls and corrections, so whoever reads the agent
	// (a person, or the asistente through get_agent) sees how it is doing.
	Recent []perfiles.Entry `json:"recent"`
}

// agentChoice is a version's choice of connection.
type agentChoice struct {
	Connection     string `json:"connection"`
	ConnectionName string `json:"connectionName"`
	Model          string `json:"model"` // "": the connection's
}

// recentActivity is how much of the activity GET /agents/{id} brings.
const recentActivity = 20

// modelLabel says which connection a version uses, for a person.
func modelLabel(ai settings.AI, m *perfiles.Model) string {
	if m == nil {
		return "default connection"
	}
	name := m.Conn
	if c, ok := ai.Conn(m.Conn); ok {
		name = c.Name
	}
	if m.Model != "" {
		return fmt.Sprintf("“%s” · %s", name, m.Model)
	}
	return fmt.Sprintf("“%s”", name)
}

func sameModel(a, b *perfiles.Model) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// strictestPolicy reads the pilot's policy of some actions as an autonomy
// word ("": no actions). If they differ (a person set them apart, or some are
// newer than that choice), the strictest counts. One that always asks counts
// only when there is no other.
func strictestPolicy(set settings.Pilot, actions []string) string {
	if len(actions) == 0 {
		return ""
	}
	rank := map[string]int{"auto": 0, "ask": 1, "never": 2}
	pol := "auto"
	for _, a := range actions {
		if pilotgate.AlwaysAsks(a) && len(actions) > 1 {
			continue
		}
		if m := set.Mode(a); rank[m] > rank[pol] {
			pol = m
		}
	}
	return perfiles.AutonomyOf(pol)
}

// policyFor is the policy an autonomy gives an action.
func policyFor(autonomy, action string) string {
	pol := perfiles.PolicyOf(autonomy)
	if pol == "auto" && pilotgate.AlwaysAsks(action) {
		return "ask"
	}
	return pol
}

// policyNow is an action's policy as it works: "auto" is "ask" for one that
// always asks.
func policyNow(set settings.Pilot, action string) string {
	return policyFor(perfiles.AutonomyOf(set.Mode(action)), action)
}

// agentAutonomy is the pilot's policy of an agent's actions as a word ("":
// the agent doesn't act).
func (s *Server) agentAutonomy(p perfiles.Profile) string {
	return strictestPolicy(s.Settings.Get().Pilot, p.Actions)
}

// shownPolicy is the policy as the pilot works now: while it is paused
// nothing runs alone, so auto is shown as ask (engine.go does the same).
func shownPolicy(set settings.Pilot, policy string) string {
	if set.Paused && policy == perfiles.AutonomyAuto {
		return perfiles.AutonomyAsk
	}
	return policy
}

// agentDecides says what the agent settles on its own, from its profile and
// the pilot's settings.
func (s *Server) agentDecides(p perfiles.Profile) *agentDecidesView {
	if p.Decides == "" {
		return nil
	}
	set := s.Settings.Get().Pilot
	d := &agentDecidesView{Kind: p.Decides}
	var pol string
	switch p.Decides {
	case perfiles.DecidesRestarts:
		pol = s.agentAutonomy(p)
	case perfiles.DecidesApplies:
		pol = strictestPolicy(set, p.Applies)
		// Without the pilot's AI nobody asks the inventory agent (suggest.go).
		if !set.UseAI {
			pol = perfiles.AutonomyNever
		}
	}
	if pol != "" {
		pol = shownPolicy(set, pol)
		d.Policy = &pol
	}
	return d
}

// pilotBrakes is the pilot's brake on agents that fail in a row.
type pilotBrakes interface {
	Braked(ctx context.Context, source string) *time.Time
	Release(ctx context.Context, source, by string)
}

// agentSchedule is when the agent works, with its next daily pass.
func (s *Server) agentSchedule(ctx context.Context, p perfiles.Profile) agentScheduleView {
	v := agentScheduleView{CanWait: p.CanWait, DailyAt: s.Agents.Settings(p.ID).DailyAt}
	switch p.ID {
	case "diagrams":
		if s.Map != nil {
			v.Next = s.Map.NextPass(ctx)
		}
	case "review":
		if s.HouseReview != nil {
			v.Next = s.HouseReview.Next(ctx)
		}
	case "inventory":
		if d, ok := s.Pilot.(interface {
			NextAI(context.Context) *time.Time
		}); ok {
			v.Next = d.NextAI(ctx)
		}
	}
	return v
}

func (s *Server) agentView(ctx context.Context, p perfiles.Profile, c *req) agentView {
	cur := s.Agents.Current(p.ID)
	ai := s.Settings.Get().AI
	e := s.Agents.Endpoint(p.ID, ai)
	v := agentView{ID: p.ID, Title: p.Title, Purpose: p.Purpose, ToolsNote: p.Tools, Tools: []string{}, Modes: []agentModeView{},
		Modified: cur.Criteria != "", Version: cur.Version, Activity: s.Agents.Count(ctx, p.ID),
		Budget: agentBudgetView{Tokens: cur.Budget, Spent: s.Agents.Spent(ctx, p.ID), Paid: e.Enabled && e.Model != "" && agentes.Paid(e.Provider, e.BaseURL)},
		Model: agentModelView{Enabled: e.Enabled, ConnectionName: e.ConnName, Chosen: !e.Default, Default: e.Conn != "" && e.Conn == ai.Default,
			OwnModel: !e.Default && cur.Model.Model != "", Provider: e.Provider, BaseURL: maskAddress(e.BaseURL), Model: e.Model, HasKey: e.Key != "", NoBinary: noClaude(e.Provider)}}
	if e.Conn != "" {
		v.Model.Connection = &e.Conn
	}
	for _, m := range p.Modes {
		v.Modes = append(v.Modes, agentModeView{ID: m.ID, Title: m.Title, When: m.When, Output: m.Output, MaxTokens: m.MaxTokens, Contract: m.Contract,
			Tools: append([]string{}, m.Tools...), Effects: append([]string{}, m.Effects...)})
	}
	v.Schedule, v.Reasoning = s.agentSchedule(ctx, p), s.Agents.Settings(p.ID).Reasoning
	v.Decides = s.agentDecides(p)
	if au := s.agentAutonomy(p); au != "" {
		v.Autonomy = &au
		set := s.Settings.Get().Pilot
		v.Acts = &agentActsView{Actions: p.Actions, Policies: map[string]string{}}
		for _, a := range p.Actions {
			v.Acts.Policies[a] = perfiles.AutonomyOf(policyNow(set, a))
			v.Acts.Mixed = v.Acts.Mixed || policyNow(set, a) != policyFor(au, a)
		}
		if b, ok := s.Pilot.(pilotBrakes); ok {
			v.Acts.BrakedSince = b.Braked(ctx, "agent:"+p.ID)
		}
	}
	if p.MCP && s.AgentTools != nil {
		if names := s.AgentTools(c.caller()); names != nil {
			v.Tools = names
		}
	}
	if cur.Version > 0 {
		v.UpdatedBy, v.UpdatedAt = &cur.By, &cur.At
	}
	return v
}

func (s *Server) agentDetail(ctx context.Context, p perfiles.Profile, c *req) (agentDetailView, error) {
	cur := s.Agents.Current(p.ID)
	d := agentDetailView{agentView: s.agentView(ctx, p, c), Criteria: p.Criteria, OriginalCriteria: p.Criteria, Versions: []agentVersionView{}}
	if cur.Criteria != "" {
		d.Criteria = cur.Criteria
	}
	vs, err := s.Agents.Versions(ctx, p.ID)
	if err != nil {
		return d, err
	}
	ai := s.Settings.Get().AI
	for _, v := range vs {
		vv := agentVersionView{Version: v.Version, By: v.By, At: v.At, Note: v.Note, Original: v.Criteria == "", Budget: v.Budget}
		if v.Model != nil {
			l := modelLabel(ai, v.Model)
			vv.Model = &l
		}
		d.Versions = append(d.Versions, vv)
	}
	if d.Recent, err = s.Agents.Activity(ctx, p.ID, recentActivity); err != nil {
		return d, err
	}
	return d, nil
}

func (s *Server) agentErr(w http.ResponseWriter, err error) {
	var inv perfiles.ErrInvalid
	var fe *fieldErr
	switch {
	case errors.Is(err, perfiles.ErrUnknown):
		writeErr(w, 404, "unknown_agent", "No agent has that id")
	case errors.Is(err, perfiles.ErrNoVersion):
		writeErr(w, 404, "unknown_version", "That agent has no such version")
	case errors.As(err, &inv):
		writeErr(w, 400, "invalid_agent_change", inv.Msg)
	case errors.As(err, &fe):
		writeErr(w, 400, fe.code, fe.msg)
	default:
		writeErr(w, 500, "internal", err.Error())
	}
}

// agentProfile finds the agent of the path.
func agentProfile(w http.ResponseWriter, r *http.Request) (perfiles.Profile, bool) {
	id := r.PathValue("id")
	p, ok := perfiles.Get(id)
	if !ok {
		writeErr(w, 404, "unknown_agent", "No agent has that id")
	}
	return p, ok
}

func (s *Server) agentsList(w http.ResponseWriter, r *http.Request, c *req) {
	l10n.Keys(r, "title", "output")
	out := make([]agentView, 0, len(perfiles.All))
	for _, p := range perfiles.All {
		out = append(out, s.agentView(r.Context(), p, c))
	}
	writeJSON(w, 200, out)
}

func (s *Server) agentsGet(w http.ResponseWriter, r *http.Request, c *req) {
	l10n.Keys(r, "title", "output")
	p, ok := agentProfile(w, r)
	if !ok {
		return
	}
	d, err := s.agentDetail(r.Context(), p, c)
	if err != nil {
		s.agentErr(w, err)
		return
	}
	writeJSON(w, 200, d)
}

func (s *Server) agentsActivity(w http.ResponseWriter, r *http.Request, c *req) {
	p, ok := agentProfile(w, r)
	if !ok {
		return
	}
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 500 {
			writeErr(w, 400, "bad_limit", "limit goes from 1 to 500")
			return
		}
		limit = n
	}
	out, err := s.Agents.Activity(r.Context(), p.ID, limit)
	if err != nil {
		s.agentErr(w, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) agentCall(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := idOf(w, r)
	if !ok {
		return
	}
	call, err := s.Agents.Call(r.Context(), id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeErr(w, 404, "unknown_call", "No text is stored for that call (only 30 days, and not every call has it)")
	case err != nil:
		s.agentErr(w, err)
	default:
		writeJSON(w, 200, call)
	}
}

func (s *Server) agentsVersion(w http.ResponseWriter, r *http.Request, c *req) {
	p, ok := agentProfile(w, r)
	if !ok {
		return
	}
	n, err := strconv.Atoi(r.PathValue("version"))
	if err != nil || n < 0 {
		writeErr(w, 400, "bad_version", "")
		return
	}
	v, err := s.Agents.Version(r.Context(), p.ID, n)
	if err != nil {
		s.agentErr(w, err)
		return
	}
	out := map[string]any{"version": v.Version, "by": v.By, "at": nil, "note": v.Note, "original": v.Criteria == "", "criteria": firstNonEmptyStr(v.Criteria, p.Criteria),
		"model": nil, "budget": v.Budget}
	if n > 0 {
		out["at"] = v.At
	}
	if v.Model != nil {
		ch := agentChoice{Connection: v.Model.Conn, Model: v.Model.Model}
		if c, ok := s.Settings.Get().AI.Conn(v.Model.Conn); ok {
			ch.ConnectionName = c.Name
		}
		out["model"] = ch
	}
	writeJSON(w, 200, out)
}

// agentInput is PUT /agents/{id}. Left out: unchanged.
type agentInput struct {
	Criteria *string `json:"criteria"`
	// Original: the criteria goes back to the one in the binary.
	Original bool `json:"original"`
	// Model: null is the default connection; an object, a connection of
	// Settings › AI and maybe another model on it.
	Model json.RawMessage `json:"model,omitempty"`
	// Autonomy: auto | ask | never, only for an agent that acts.
	// It is the pilot's policy of its actions: it changes that policy, not
	// a version of the agent.
	Autonomy *string `json:"autonomy"`
	// Actions are the action ids the autonomy is for (left out: all of the
	// agent's). "auto" has to name the ones it would let act alone.
	Actions []string `json:"actions"`
	// Release lifts the brake, and changes no policy.
	Release bool `json:"release"`
	// Budget: tokens a month on a paid model (0: no limit). Not the assistant's.
	Budget *int `json:"budget"`
	// DailyAt is the time of day ("06:00") an agent that can wait works at
	// ("": right away), and Reasoning how much its model reasons (low, high
	// or "", the server decides). Neither makes a version.
	DailyAt   *string `json:"dailyAt"`
	Reasoning *string `json:"reasoning"`

	Note string `json:"note"`
}

type agentModelInput struct {
	Connection string `json:"connection"`
	Model      string `json:"model"` // "": the connection's
}

// agentState is what a change leaves. autonomy is the policy word for an
// agent that acts ("" otherwise), kept apart from the version.
type agentState struct {
	criteria string
	model    *perfiles.Model
	budget   int
	autonomy string
	// policies are the pilot's policies it changes, by action.
	policies map[string]string
	// release: the brake is lifted, by itself or with "auto".
	release bool
	// settings are kept apart from the version too.
	settings perfiles.SettingsChange
}

// versionChanged: the change needs a new version of the agent (an
// autonomy change alone is the pilot's policy).
func versionChanged(cur perfiles.Version, next agentState) bool {
	return next.criteria != cur.Criteria || !sameModel(cur.Model, next.model) || next.budget != cur.Budget
}

// agentNext is the state a change would leave.
func (s *Server) agentNext(id string, in agentInput) (agentState, error) {
	cur := s.Agents.Current(id)
	p, _ := perfiles.Get(id)
	st := agentState{criteria: cur.Criteria, model: cur.Model, budget: cur.Budget, autonomy: s.agentAutonomy(p), settings: perfiles.SettingsChange{DailyAt: in.DailyAt, Reasoning: in.Reasoning}}
	switch {
	case in.Original:
		st.criteria = ""
	case in.Criteria != nil:
		st.criteria = strings.TrimSpace(*in.Criteria)
		if st.criteria == "" {
			return st, perfiles.ErrInvalid{Msg: "The criterion cannot be empty; to go back to Farranest's, use \"Back to original\""}
		}
	}
	if in.Autonomy != nil {
		if st.autonomy == "" {
			return st, perfiles.ErrInvalid{Msg: "This agent does not act, so it has no autonomy"}
		}
		st.autonomy, st.policies = *in.Autonomy, map[string]string{}
		set := s.Settings.Get().Pilot
		for _, a := range in.Actions {
			if !slices.Contains(p.Actions, a) {
				return st, perfiles.ErrInvalid{Msg: fmt.Sprintf("%s is not an action of this agent: %s", a, strings.Join(p.Actions, ", "))}
			}
		}
		for _, a := range p.Actions {
			if pol := policyFor(*in.Autonomy, a); pol != policyNow(set, a) && (len(in.Actions) == 0 || slices.Contains(in.Actions, a)) {
				st.policies[a] = pol
			}
		}
		if *in.Autonomy == perfiles.AutonomyAuto {
			// Whoever turns it on sees what they turn on: an install may have
			// chosen "auto" when the agent could do less.
			if len(in.Actions) == 0 && len(st.policies) > 0 {
				return st, perfiles.ErrInvalid{Msg: fmt.Sprintf("Name in \"actions\" what it may do without asking: %s", strings.Join(slices.Sorted(maps.Keys(st.policies)), ", "))}
			}
			st.release = true
		}
	} else if len(in.Actions) > 0 {
		return st, perfiles.ErrInvalid{Msg: "\"actions\" goes with an autonomy"}
	}
	if in.Release {
		if st.autonomy == "" {
			return st, perfiles.ErrInvalid{Msg: "This agent does not act, so it has no autonomy"}
		}
		st.release = true
	}
	if in.Budget != nil {
		if id == "assistant" && *in.Budget != 0 {
			return st, perfiles.ErrInvalid{Msg: "The assistant has no monthly budget: on a paid model, each message has its own limit"}
		}
		st.budget = *in.Budget
	}
	if err := perfiles.CheckSettings(p, st.settings.Over(s.Agents.Settings(id))); err != nil {
		return st, err
	}
	if len(in.Note) > 500 {
		return st, perfiles.ErrInvalid{Msg: "The note cannot be longer than 500 characters"}
	}
	ai := s.Settings.Get().AI
	if len(in.Model) > 0 {
		// No server and no key here: those belong to the connection, which
		// only a person writes in Settings › AI.
		dec := json.NewDecoder(bytes.NewReader(in.Model))
		dec.DisallowUnknownFields()
		var mi *agentModelInput
		if err := dec.Decode(&mi); err != nil {
			return st, perfiles.ErrInvalid{Msg: "The agent picks a connection from Settings › AI: {\"connection\": id, \"model\": optional}. The server and key belong to the connection"}
		}
		st.model = nil
		if mi != nil && (mi.Connection != "" || mi.Model != "") {
			if mi.Connection == "" {
				return st, perfiles.ErrInvalid{Msg: "To change the model, also choose the connection"}
			}
			m := &perfiles.Model{Conn: mi.Connection, Model: strings.TrimSpace(mi.Model)}
			if c, ok := ai.Conn(m.Conn); ok && m.Model == c.Model {
				m.Model = "" // follows the connection's when it changes
			}
			st.model = m
		}
	}
	if !sameModel(st.model, cur.Model) {
		if err := perfiles.CheckModel(ai, st.model); err != nil {
			return st, err
		}
	}
	au := st.autonomy
	if au == "" {
		au = perfiles.AutonomyAsk
	}
	if err := perfiles.Check(st.criteria, au, st.budget); err != nil {
		return st, err
	}
	return st, nil
}

// joinChanges chains the parts so the catalog can translate each in turn.
func joinChanges(parts []string) string {
	if len(parts) == 1 {
		return parts[0]
	}
	return fmt.Sprintf("%s; also %s", parts[0], joinChanges(parts[1:]))
}

// agentChange says in a line what changes from cur to next.
func agentChange(ai settings.AI, p perfiles.Profile, cur perfiles.Version, curSet perfiles.Settings, next agentState) string {
	var parts []string
	switch {
	case next.criteria == cur.Criteria:
	case next.criteria == "":
		parts = append(parts, "original criterion")
	default:
		parts = append(parts, "new criterion")
	}
	if !sameModel(cur.Model, next.model) {
		parts = append(parts, fmt.Sprintf("AI connection %s", modelLabel(ai, next.model)))
	}
	if len(next.policies) > 0 {
		parts = append(parts, fmt.Sprintf("autonomy “%s” (pilot policy of %s)", next.autonomy, strings.Join(slices.Sorted(maps.Keys(next.policies)), ", ")))
	}
	if next.release {
		parts = append(parts, "releases its brake")
	}
	if next.budget != cur.Budget {
		parts = append(parts, fmt.Sprintf("budget %s", budgetLabel(next.budget)))
	}
	parts = append(parts, settingsChange(curSet, next.settings.Over(curSet))...)
	if len(parts) == 0 {
		parts = append(parts, "no changes")
	}
	return fmt.Sprintf("agent “%s”: %s", p.Title, joinChanges(parts))
}

// settingsChange says what changes in when an agent works and how much it
// reasons.
func settingsChange(cur, next perfiles.Settings) []string {
	var parts []string
	if next.DailyAt != cur.DailyAt {
		if next.DailyAt == "" {
			parts = append(parts, "works right away")
		} else {
			parts = append(parts, fmt.Sprintf("works once a day at %s", next.DailyAt))
		}
	}
	if next.Reasoning != cur.Reasoning {
		switch next.Reasoning {
		case llm.ReasoningLow:
			parts = append(parts, "reasons a little")
		case llm.ReasoningHigh:
			parts = append(parts, "reasons a lot")
		default:
			parts = append(parts, "the server decides how much it reasons")
		}
	}
	return parts
}

func (s *Server) agentsUpdate(w http.ResponseWriter, r *http.Request, c *req) {
	p, ok := agentProfile(w, r)
	if !ok {
		return
	}
	body := readBody(r)
	var in agentInput
	if !decode(w, r, &in) {
		return
	}
	// A key waits for a person whatever it changes: a criteria, a
	// connection, or the autonomy ("auto" never without a person).
	needsPerson := c.Key != nil && !c.approved
	next, err := s.agentNext(p.ID, in)
	if err != nil {
		s.agentErr(w, err)
		return
	}
	if needsPerson {
		// The request keeps what its text says, and no more: a policy a person
		// changes before approving is not in it.
		if in.Autonomy != nil {
			in.Actions = slices.Sorted(maps.Keys(next.policies))
			if in.Release = next.release; len(in.Actions) == 0 {
				in.Autonomy = nil
			}
			body, _ = json.Marshal(in)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		s.requestApproval(w, r, c, s.routeByOp("agentsUpdate"))
		return
	}
	s.agentSave(w, r, c, p, next, in.Note)
}

func (s *Server) agentsRestore(w http.ResponseWriter, r *http.Request, c *req) {
	p, ok := agentProfile(w, r)
	if !ok {
		return
	}
	n, err := strconv.Atoi(r.PathValue("version"))
	if err != nil || n < 0 {
		writeErr(w, 400, "bad_version", "")
		return
	}
	body := readBody(r)
	var in struct {
		Note string `json:"note"`
	}
	if !decode(w, r, &in) {
		return
	}
	v, err := s.Agents.Version(r.Context(), p.ID, n)
	if err != nil {
		s.agentErr(w, err)
		return
	}
	if err := perfiles.CheckModel(s.Settings.Get().AI, v.Model); err != nil {
		s.agentErr(w, perfiles.ErrInvalid{Msg: "That version used an AI connection that no longer exists"})
		return
	}
	if c.Key != nil && !c.approved {
		r.Body = io.NopCloser(bytes.NewReader(body))
		s.requestApproval(w, r, c, s.routeByOp("agentsRestore"))
		return
	}
	note := in.Note
	if note == "" {
		note = fmt.Sprintf("Back to version %d", n)
	}
	// A version doesn't carry the autonomy: that is the pilot's policy now.
	s.agentSave(w, r, c, p, agentState{criteria: v.Criteria, model: v.Model, budget: v.Budget, autonomy: s.agentAutonomy(p)}, note)
}

func (s *Server) agentSave(w http.ResponseWriter, r *http.Request, c *req, p perfiles.Profile, next agentState, note string) {
	ctx := r.Context()
	cur := s.Agents.Current(p.ID)
	if err := s.setAgentPolicies(ctx, c, p, next); err != nil {
		s.agentErr(w, err)
		return
	}
	was, set, err := s.Agents.ChangeSettings(ctx, p.ID, next.settings)
	if err != nil {
		s.agentErr(w, err)
		return
	}
	if parts := settingsChange(was, set); len(parts) > 0 {
		s.Audit.Record(ctx, c.actor(), "agent.update", "agent:"+p.ID, fmt.Sprintf("Changes agent “%s”: %s", p.Title, joinChanges(parts)), nil)
		s.Hub.Publish("agent", map[string]any{"id": p.ID})
	}
	if versionChanged(cur, next) {
		change := agentChange(s.Settings.Get().AI, p, cur, set, agentState{criteria: next.criteria, model: next.model, budget: next.budget})
		v, err := s.Agents.Save(ctx, p.ID, next.criteria, next.model, cur.Autonomy, next.budget, c.actor(), strings.TrimSpace(note))
		if err != nil {
			s.agentErr(w, err)
			return
		}
		summary := fmt.Sprintf("Changes %s (version %d)", change, v.Version)
		if v.Note != "" {
			summary = fmt.Sprintf("Changes %s (version %d). Reason: %s", change, v.Version, v.Note)
		}
		s.Audit.Record(ctx, c.actor(), "agent.update", "agent:"+p.ID, summary, nil)
		s.Hub.Publish("agent", map[string]any{"id": p.ID, "version": v.Version})
	}
	d, err := s.agentDetail(ctx, p, c)
	if err != nil {
		s.agentErr(w, err)
		return
	}
	writeJSON(w, 200, d)
}

// setAgentPolicies writes an agent's autonomy where it lives, the pilot's policy
// of the actions that change, and lifts its brake if asked to.
func (s *Server) setAgentPolicies(ctx context.Context, c *req, p perfiles.Profile, next agentState) error {
	if len(next.policies) > 0 {
		prev, err := s.Settings.Update(ctx, func(a *settings.All) error {
			if a.Pilot.Policies == nil {
				a.Pilot.Policies = map[string]string{}
			}
			maps.Copy(a.Pilot.Policies, next.policies)
			return nil
		})
		if err != nil {
			return err
		}
		s.Audit.Record(ctx, c.actor(), "settings.pilot", "settings:pilot",
			fmt.Sprintf("Autonomy of agent “%s”: “%s” for %s", p.Title, next.autonomy, strings.Join(slices.Sorted(maps.Keys(next.policies)), ", ")),
			audit.NewUndo("settings.restore", prev))
		s.Hub.Publish("pilot", map[string]any{"settings": true})
	}
	if b, ok := s.Pilot.(pilotBrakes); ok && next.release {
		b.Release(ctx, "agent:"+p.ID, c.actor())
	}
	return nil
}

func budgetLabel(n int) string {
	if n == 0 {
		return "no limit"
	}
	return fmt.Sprintf("%d tokens per month", n)
}

// --- approvals: what the person approving sees ---

// requestedAgent is the state a stored request would leave.
func (s *Server) requestedAgent(ctx context.Context, op string, r *http.Request, body []byte) (p perfiles.Profile, next agentState, note string, ok bool) {
	p, ok = perfiles.Get(r.PathValue("id"))
	if !ok {
		return
	}
	switch op {
	case "agentsUpdate":
		var in agentInput
		if json.Unmarshal(body, &in) != nil {
			return p, next, "", false
		}
		st, err := s.agentNext(p.ID, in)
		if err != nil {
			return p, next, "", false
		}
		return p, st, in.Note, true
	case "agentsRestore":
		n, _ := strconv.Atoi(r.PathValue("version"))
		v, err := s.Agents.Version(ctx, p.ID, n)
		if err != nil {
			return p, next, "", false
		}
		var in struct{ Note string }
		json.Unmarshal(body, &in)
		return p, agentState{criteria: v.Criteria, model: v.Model, budget: v.Budget, autonomy: s.agentAutonomy(p)}, firstNonEmptyStr(in.Note, fmt.Sprintf("Back to version %d", n)), true
	}
	return p, next, "", false
}

func (s *Server) describeAgent(ctx context.Context, op string, r *http.Request, body []byte) string {
	p, next, note, ok := s.requestedAgent(ctx, op, r, body)
	if !ok {
		return ""
	}
	change := agentChange(s.Settings.Get().AI, p, s.Agents.Current(p.ID), s.Agents.Settings(p.ID), next)
	if note != "" {
		return fmt.Sprintf("change %s. Reason: %s", change, note)
	}
	return fmt.Sprintf("change %s", change)
}

// agentApprovalDetail is the model and autonomy change and the criteria as
// a diff against the current one.
func (s *Server) agentApprovalDetail(ctx context.Context, op string, r *http.Request, body []byte) string {
	p, next, note, ok := s.requestedAgent(ctx, op, r, body)
	if !ok {
		return ""
	}
	cur := s.Agents.Current(p.ID)
	var b strings.Builder
	if note != "" {
		fmt.Fprintf(&b, "Reason: %s\n", note)
	}
	ai := s.Settings.Get().AI
	fmt.Fprintf(&b, "AI: %s → %s\n", modelLabel(ai, cur.Model), modelLabel(ai, next.model))
	set := s.Settings.Get().Pilot
	for _, a := range slices.Sorted(maps.Keys(next.policies)) {
		fmt.Fprintf(&b, "Autonomy: %s: %s → %s\n", a, policyNow(set, a), next.policies[a])
	}
	if next.release {
		b.WriteString("Brake: released\n")
	}
	fmt.Fprintf(&b, "Budget: %s → %s\n", budgetLabel(cur.Budget), budgetLabel(next.budget))
	when := s.Agents.Settings(p.ID)
	if parts := settingsChange(when, next.settings.Over(when)); len(parts) > 0 {
		fmt.Fprintf(&b, "When and how much it reasons: %s\n", joinChanges(parts))
	}
	b.WriteString("Criterion:\n")
	b.WriteString(LineDiff(firstNonEmptyStr(cur.Criteria, p.Criteria), firstNonEmptyStr(next.criteria, p.Criteria)))
	return b.String()
}
