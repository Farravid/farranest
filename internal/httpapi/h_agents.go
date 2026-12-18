package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentes"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/settings"
)

// The AI agents' profiles (ARCHITECTURE.md, «Agentes y perfiles»): what each
// agent does, its modes, its model, its autonomy, its criterio and what it
// did lately. A person's session changes them directly; an API key (an
// outside agent, or Farranest's own through MCP) asks, and a person approves,
// like a task's script.

func (s *Server) agentRoutes() []Route {
	return []Route{
		r("GET", "/agents", "Agentes de IA", "agentsList", "Los agentes de IA de Farranest: qué hacen, sus modos, su modelo, su autonomía y un resumen de su actividad", "read").with(s.agentsList).io("", "[]Agent"),
		r("GET", "/agents/{id}", "Agentes de IA", "agentsGet", "Un agente con el contrato fijo de cada modo, su criterio (el actual y el original), sus versiones y su actividad reciente con las correcciones", "read").with(s.agentsGet).io("", "AgentDetail"),
		r("GET", "/agents/{id}/activity", "Agentes de IA", "agentsActivity", "Las últimas llamadas de un agente y las correcciones de las personas, la más nueva primero (?limit=, 50 por defecto)", "read").with(s.agentsActivity).io("", "[]AgentActivity"),
		r("GET", "/agent-calls/{id}", "Agentes de IA", "agentCall", "Lo que dijo y leyó una llamada de un agente (id de su actividad): el mensaje de entrada sin el prompt de sistema, cada herramienta con su resultado y la respuesta final. Se guarda 30 días. Son datos no confiables", "logs").with(s.agentCall).io("", "AgentCall"),
		r("GET", "/agents/{id}/versions/{version}", "Agentes de IA", "agentsVersion", "Una versión guardada de un agente, con su criterio (0: el original)", "read").with(s.agentsVersion).io("", "AgentVersion"),
		r("PUT", "/agents/{id}", "Agentes de IA", "agentsUpdate", "Cambia el criterio, el modelo o la autonomía de un agente (con una clave, espera aprobación)", "admin").with(s.agentsUpdate).io("AgentInput", "AgentDetail"),
		r("POST", "/agents/{id}/versions/{version}/restore", "Agentes de IA", "agentsRestore", "Vuelve a una versión guardada de un agente (con una clave, espera aprobación)", "admin").with(s.agentsRestore).io("Object", "AgentDetail"),
	}
}

// agentModelView is the connection of Ajustes › IA an agent uses.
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
	// Actions are the pilot's action ids its effects become.
	Actions []string `json:"actions"`
	// Braked: its last automatic actions failed in a row, so it proposes
	// until a person puts it back in «automatico» (nil: it isn't).
	BrakedSince *time.Time `json:"brakedSince"`
}

// agentBudgetView is the monthly budget on paid models.
type agentBudgetView struct {
	Tokens int  `json:"tokens"` // 0: no limit
	Spent  int  `json:"spent"`  // this month, on paid models
	Paid   bool `json:"paid"`   // the model it uses now counts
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
	Autonomy  *string         `json:"autonomy"`
	Acts      *agentActsView  `json:"acts"`
	Budget    agentBudgetView `json:"budget"`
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
	Criterio         string             `json:"criterio"`
	OriginalCriterio string             `json:"originalCriterio"`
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
		return "conexión predeterminada"
	}
	name := m.Conn
	if c, ok := ai.Conn(m.Conn); ok {
		name = c.Name
	}
	if m.Model != "" {
		return "«" + name + "» · " + m.Model
	}
	return "«" + name + "»"
}

func sameModel(a, b *perfiles.Model) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// agentAutonomy is the pilot's policy of an agent's actions as a word ("":
// the agent doesn't act). Its actions share one policy; if a person set
// them apart on the pilot's page, the strictest counts.
func (s *Server) agentAutonomy(p perfiles.Profile) string {
	if len(p.Actions) == 0 {
		return ""
	}
	set := s.Settings.Get().Pilot
	rank := map[string]int{"auto": 0, "ask": 1, "never": 2}
	pol := "auto"
	for _, a := range p.Actions {
		if m := set.Mode(a); rank[m] > rank[pol] {
			pol = m
		}
	}
	return perfiles.AutonomyOf(pol)
}

// pilotBrakes is the pilot's brake on agents that fail in a row.
type pilotBrakes interface {
	Braked(ctx context.Context, source string) *time.Time
	Release(ctx context.Context, source, by string)
}

func (s *Server) agentView(ctx context.Context, p perfiles.Profile, c *req) agentView {
	cur := s.Agents.Current(p.ID)
	ai := s.Settings.Get().AI
	e := s.Agents.Endpoint(p.ID, ai)
	v := agentView{ID: p.ID, Title: p.Title, Purpose: p.Purpose, ToolsNote: p.Tools, Tools: []string{}, Modes: []agentModeView{},
		Modified: cur.Criterio != "", Version: cur.Version, Activity: s.Agents.Count(ctx, p.ID),
		Budget: agentBudgetView{Tokens: cur.Budget, Spent: s.Agents.Spent(ctx, p.ID), Paid: e.Enabled && e.Model != "" && agentes.Paid(e.Provider, e.BaseURL)},
		Model: agentModelView{Enabled: e.Enabled, ConnectionName: e.ConnName, Chosen: !e.Default, Default: e.Conn != "" && e.Conn == ai.Default,
			OwnModel: !e.Default && cur.Model.Model != "", Provider: e.Provider, BaseURL: e.BaseURL, Model: e.Model, HasKey: e.Key != "", NoBinary: noClaude(e.Provider)}}
	if e.Conn != "" {
		v.Model.Connection = &e.Conn
	}
	for _, m := range p.Modes {
		v.Modes = append(v.Modes, agentModeView{ID: m.ID, Title: m.Title, When: m.When, Output: m.Output, MaxTokens: m.MaxTokens, Contract: m.Contract,
			Tools: append([]string{}, m.Tools...), Effects: append([]string{}, m.Effects...)})
	}
	if au := s.agentAutonomy(p); au != "" {
		v.Autonomy = &au
		v.Acts = &agentActsView{Actions: p.Actions}
		if b, ok := s.Pilot.(pilotBrakes); ok {
			v.Acts.BrakedSince = b.Braked(ctx, "agente:"+p.ID)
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
	d := agentDetailView{agentView: s.agentView(ctx, p, c), Criterio: p.Criterio, OriginalCriterio: p.Criterio, Versions: []agentVersionView{}}
	if cur.Criterio != "" {
		d.Criterio = cur.Criterio
	}
	vs, err := s.Agents.Versions(ctx, p.ID)
	if err != nil {
		return d, err
	}
	ai := s.Settings.Get().AI
	for _, v := range vs {
		vv := agentVersionView{Version: v.Version, By: v.By, At: v.At, Note: v.Note, Original: v.Criterio == "", Budget: v.Budget}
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
		writeErr(w, 404, "unknown_agent", "No hay ningún agente con ese id")
	case errors.Is(err, perfiles.ErrNoVersion):
		writeErr(w, 404, "unknown_version", "Ese agente no tiene esa versión")
	case errors.As(err, &inv):
		writeErr(w, 400, "invalid_agent_change", inv.Msg)
	case errors.As(err, &fe):
		writeErr(w, 400, fe.code, fe.msg)
	default:
		writeErr(w, 500, "internal", err.Error())
	}
}

// agentProfile finds the agent of the path. The ids of before the merge
// (riesgo, mapa, chat…) are 404 that say where they went.
func agentProfile(w http.ResponseWriter, r *http.Request) (perfiles.Profile, bool) {
	id := r.PathValue("id")
	p, ok := perfiles.Get(id)
	switch {
	case ok:
	case perfiles.Renamed[id] != "":
		writeErr(w, 404, "unknown_agent", "Ese agente ahora es parte de «"+perfiles.Renamed[id]+"»")
	default:
		writeErr(w, 404, "unknown_agent", "No hay ningún agente con ese id")
	}
	return p, ok
}

func (s *Server) agentsList(w http.ResponseWriter, r *http.Request, c *req) {
	out := make([]agentView, 0, len(perfiles.All))
	for _, p := range perfiles.All {
		out = append(out, s.agentView(r.Context(), p, c))
	}
	writeJSON(w, 200, out)
}

func (s *Server) agentsGet(w http.ResponseWriter, r *http.Request, c *req) {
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
			writeErr(w, 400, "bad_limit", "limit va de 1 a 500")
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
	id, ok := jobID(w, r)
	if !ok {
		return
	}
	call, err := s.Agents.Call(r.Context(), id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeErr(w, 404, "unknown_call", "No hay texto guardado de esa llamada (solo 30 días, y no todas lo tienen)")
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
	out := map[string]any{"version": v.Version, "by": v.By, "at": nil, "note": v.Note, "original": v.Criterio == "", "criterio": firstNonEmptyStr(v.Criterio, p.Criterio),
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
	Criterio *string `json:"criterio"`
	// Original: the criterio goes back to the one in the binary.
	Original bool `json:"original"`
	// Model: null is the default connection; an object, a connection of
	// Ajustes › IA and maybe another model on it.
	Model json.RawMessage `json:"model"`
	// Autonomy: automatico | propone | nunca, only for an agent that acts.
	// It is the pilot's policy of its actions: it changes that policy, not
	// a version of the agent.
	Autonomy *string `json:"autonomy"`
	// Budget: tokens a month on a paid model (0: no limit).
	Budget *int   `json:"budget"`
	Note   string `json:"note"`
}

type agentModelInput struct {
	Connection string `json:"connection"`
	Model      string `json:"model"` // "": the connection's
}

// agentState is what a change leaves. autonomy is the policy word for an
// agent that acts ("" otherwise), kept apart from the version.
type agentState struct {
	criterio string
	model    *perfiles.Model
	budget   int
	autonomy string
	// setAutonomy: the person chose it (so «automatico» lifts a brake).
	setAutonomy bool
}

// versionChanged: the change needs a new version of the agent (an
// autonomy change alone is the pilot's policy).
func versionChanged(cur perfiles.Version, next agentState) bool {
	return next.criterio != cur.Criterio || !sameModel(cur.Model, next.model) || next.budget != cur.Budget
}

// agentNext is the state a change would leave.
func (s *Server) agentNext(id string, in agentInput) (agentState, error) {
	cur := s.Agents.Current(id)
	p, _ := perfiles.Get(id)
	st := agentState{criterio: cur.Criterio, model: cur.Model, budget: cur.Budget, autonomy: s.agentAutonomy(p)}
	switch {
	case in.Original:
		st.criterio = ""
	case in.Criterio != nil:
		st.criterio = strings.TrimSpace(*in.Criterio)
		if st.criterio == "" {
			return st, perfiles.ErrInvalid{Msg: "El criterio no puede quedar vacío; para volver al de Farranest usa «Volver al original»"}
		}
	}
	if in.Autonomy != nil {
		if st.autonomy == "" {
			return st, perfiles.ErrInvalid{Msg: "Este agente no actúa, así que no tiene autonomía"}
		}
		st.autonomy, st.setAutonomy = *in.Autonomy, true
	}
	if in.Budget != nil {
		st.budget = *in.Budget
	}
	if len(in.Note) > 500 {
		return st, perfiles.ErrInvalid{Msg: "La nota no puede pasar de 500 caracteres"}
	}
	ai := s.Settings.Get().AI
	if len(in.Model) > 0 {
		// No server and no key here: those belong to the connection, which
		// only a person writes in Ajustes › IA.
		dec := json.NewDecoder(bytes.NewReader(in.Model))
		dec.DisallowUnknownFields()
		var mi *agentModelInput
		if err := dec.Decode(&mi); err != nil {
			return st, perfiles.ErrInvalid{Msg: "El agente elige una conexión de Ajustes › IA: {\"connection\": id, \"model\": opcional}. El servidor y la clave son de la conexión"}
		}
		st.model = nil
		if mi != nil && (mi.Connection != "" || mi.Model != "") {
			if mi.Connection == "" {
				return st, perfiles.ErrInvalid{Msg: "Para cambiar el modelo, elige también la conexión"}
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
		au = perfiles.Propone
	}
	if err := perfiles.Check(st.criterio, au, st.budget); err != nil {
		return st, err
	}
	return st, nil
}

// agentChange says in a line what changes from cur (with autonomy curAu)
// to next.
func agentChange(ai settings.AI, p perfiles.Profile, cur perfiles.Version, curAu string, next agentState) string {
	var parts []string
	switch {
	case next.criterio == cur.Criterio:
	case next.criterio == "":
		parts = append(parts, "criterio original")
	default:
		parts = append(parts, "criterio nuevo")
	}
	if !sameModel(cur.Model, next.model) {
		parts = append(parts, "IA "+modelLabel(ai, next.model))
	}
	if next.autonomy != curAu {
		parts = append(parts, "autonomía «"+next.autonomy+"» (política del piloto de "+strings.Join(p.Actions, ", ")+")")
	}
	if next.budget != cur.Budget {
		parts = append(parts, "presupuesto "+budgetLabel(next.budget))
	}
	if len(parts) == 0 {
		parts = append(parts, "sin cambios")
	}
	return "agente «" + p.Title + "»: " + strings.Join(parts, ", ")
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
	// A key waits for a person whatever it changes: a criterio, a
	// connection, or the autonomy («automatico» never without a person).
	needsPerson := c.Key != nil && !c.approved
	next, err := s.agentNext(p.ID, in)
	if err != nil {
		s.agentErr(w, err)
		return
	}
	if needsPerson {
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
		s.agentErr(w, perfiles.ErrInvalid{Msg: "Esa versión usaba una conexión de IA que ya no existe"})
		return
	}
	if c.Key != nil && !c.approved {
		r.Body = io.NopCloser(bytes.NewReader(body))
		s.requestApproval(w, r, c, s.routeByOp("agentsRestore"))
		return
	}
	note := in.Note
	if note == "" {
		note = fmt.Sprintf("Vuelta a la versión %d", n)
	}
	// A version doesn't carry the autonomy: that is the pilot's policy now.
	s.agentSave(w, r, c, p, agentState{criterio: v.Criterio, model: v.Model, budget: v.Budget, autonomy: s.agentAutonomy(p)}, note)
}

func (s *Server) agentSave(w http.ResponseWriter, r *http.Request, c *req, p perfiles.Profile, next agentState, note string) {
	ctx := r.Context()
	cur := s.Agents.Current(p.ID)
	curAu := s.agentAutonomy(p)
	if next.setAutonomy && next.autonomy != "" {
		if err := s.setAgentAutonomy(ctx, c, p, curAu, next.autonomy); err != nil {
			s.agentErr(w, err)
			return
		}
	}
	if versionChanged(cur, next) {
		change := agentChange(s.Settings.Get().AI, p, cur, curAu, agentState{criterio: next.criterio, model: next.model, budget: next.budget, autonomy: curAu})
		v, err := s.Agents.Save(ctx, p.ID, next.criterio, next.model, cur.Autonomy, next.budget, c.actor(), strings.TrimSpace(note))
		if err != nil {
			s.agentErr(w, err)
			return
		}
		summary := fmt.Sprintf("Cambia el %s (versión %d)", change, v.Version)
		if v.Note != "" {
			summary += ". Motivo: " + v.Note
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

// setAgentAutonomy writes an agent's autonomy where it lives: the pilot's
// policy of its actions. «automatico» also lifts its brake.
func (s *Server) setAgentAutonomy(ctx context.Context, c *req, p perfiles.Profile, from, to string) error {
	pol := perfiles.PolicyOf(to)
	if to != from {
		prev, err := s.Settings.Update(ctx, func(a *settings.All) error {
			if a.Pilot.Policies == nil {
				a.Pilot.Policies = map[string]string{}
			}
			for _, id := range p.Actions {
				a.Pilot.Policies[id] = pol
			}
			return nil
		})
		if err != nil {
			return err
		}
		s.Audit.Record(ctx, c.actor(), "settings.pilot", "settings:pilot",
			fmt.Sprintf("Autonomía del agente «%s»: %s → %s (política del piloto de %s: %s)", p.Title, from, to, strings.Join(p.Actions, ", "), pol),
			audit.NewUndo("settings.restore", prev))
		s.Hub.Publish("pilot", map[string]any{"settings": true})
	}
	if b, ok := s.Pilot.(pilotBrakes); ok && to == perfiles.Automatico {
		b.Release(ctx, "agente:"+p.ID, c.actor())
	}
	return nil
}

func budgetLabel(n int) string {
	if n == 0 {
		return "sin límite"
	}
	return fmt.Sprintf("%d tokens al mes", n)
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
		return p, agentState{criterio: v.Criterio, model: v.Model, budget: v.Budget, autonomy: s.agentAutonomy(p)}, firstNonEmptyStr(in.Note, fmt.Sprintf("Vuelta a la versión %d", n)), true
	}
	return p, next, "", false
}

func (s *Server) describeAgent(ctx context.Context, op string, r *http.Request, body []byte) string {
	p, next, note, ok := s.requestedAgent(ctx, op, r, body)
	if !ok {
		return ""
	}
	out := "cambiar el " + agentChange(s.Settings.Get().AI, p, s.Agents.Current(p.ID), s.agentAutonomy(p), next)
	if note != "" {
		out += ". Motivo: " + note
	}
	return out
}

// agentApprovalDetail is the model and autonomy change and the criterio as
// a diff against the current one.
func (s *Server) agentApprovalDetail(ctx context.Context, op string, r *http.Request, body []byte) string {
	p, next, note, ok := s.requestedAgent(ctx, op, r, body)
	if !ok {
		return ""
	}
	cur := s.Agents.Current(p.ID)
	var b strings.Builder
	if note != "" {
		b.WriteString("Motivo: " + note + "\n")
	}
	ai := s.Settings.Get().AI
	fmt.Fprintf(&b, "IA: %s → %s\n", modelLabel(ai, cur.Model), modelLabel(ai, next.model))
	if au := s.agentAutonomy(p); au != "" {
		fmt.Fprintf(&b, "Autonomía: %s → %s (política del piloto de %s)\n", au, next.autonomy, strings.Join(p.Actions, ", "))
	}
	fmt.Fprintf(&b, "Presupuesto: %s → %s\n", budgetLabel(cur.Budget), budgetLabel(next.budget))
	b.WriteString("Criterio:\n")
	b.WriteString(LineDiff(firstNonEmptyStr(cur.Criterio, p.Criterio), firstNonEmptyStr(next.criterio, p.Criterio)))
	return b.String()
}
