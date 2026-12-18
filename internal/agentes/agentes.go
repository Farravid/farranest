// Package agentes runs every call of Farranest's AI agents (ARCHITECTURE.md,
// «Agentes y perfiles»): it takes the agent's current prompt for the mode
// and its model from the profiles (internal/perfiles), calls the model
// through the AI gate (airgap and «Conexiones salientes») and writes the
// call in the agent's activity. The chat streams its own calls with the same
// prompt, model and activity.
//
// A mode with tools (perfiles.Mode.Tools) is a loop: the model reads through
// the MCP server as «agente:<id>», with only its profile's scopes and the
// mode's tools; its last step has no tools. An effect tool never runs here:
// the call's Act binds it to the call's object, and once the final answer
// is valid it goes to the pilot's gate, which applies the policy (the
// agent's autonomy), the per-target limit, the agent's brake, the journal
// and the verification («Herramientas de los agentes»).
package agentes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/ai"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/chat"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/settings"
)

// Tools is the MCP server, as the agents use it.
type Tools interface {
	Defs(c caller.Caller) []mcp.Def
	Invoke(ctx context.Context, c caller.Caller, name string, args map[string]any) (mcp.Result, error)
}

// Pilot applies an agent's action: decide with the policy and the limit,
// then apply it when the decision is Auto (pilot.Pilot.Submit).
type Pilot interface {
	Submit(ctx context.Context, r pilotgate.Request) pilotgate.Decision
}

// Runner implements perfiles.Runner.
type Runner struct {
	Store *perfiles.Store
	// AI is Settings › AI: the switch and the connections, keys sealed.
	AI     func() settings.AI
	Reveal func(sealed string) string
	// HTTP is the client for a call that may take up to timeout (the AI gate).
	HTTP func(timeout time.Duration) *http.Client
	Now  func() time.Time
	// Tools is the MCP server (nil: every mode is one call with the facts).
	Tools Tools
	// Pilot takes the agents' actions (nil: no effect tool is offered).
	Pilot Pilot
	// Provider makes the client of a loop (nil: chat.NewProvider).
	Provider func(cfg chat.Config, c *http.Client) chat.Provider
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Endpoint is what agent calls: the connection it chose or the default.
// Key sealed.
func (r *Runner) Endpoint(agent string) perfiles.Endpoint {
	return r.Store.Endpoint(agent, r.AI())
}

// Config is Endpoint as the client's config, key revealed.
func (r *Runner) Config(agent string) ai.Config {
	e := r.Endpoint(agent)
	return ai.Config{Enabled: e.Enabled, Provider: e.Provider, BaseURL: e.BaseURL, Model: e.Model, Key: r.Reveal(e.Key)}
}

// Run makes one call. With the AI off it asks nobody and returns
// perfiles.ErrOff; with a Fallback, the rules' verdict goes to the activity.
func (r *Runner) Run(ctx context.Context, c perfiles.Call) (perfiles.Reply, error) {
	p, ok := perfiles.Get(c.Agent)
	if !ok {
		return perfiles.Reply{}, perfiles.ErrUnknown
	}
	mode, ok := p.Mode(c.Mode)
	if !ok {
		return perfiles.Reply{}, errors.New("el agente " + c.Agent + " no tiene el modo " + c.Mode)
	}
	act := perfiles.Activity{Agent: c.Agent, Mode: c.Mode, At: r.now(), Subject: c.Subject, Link: c.Link, Ref: c.Ref}
	if c.Reused != "" {
		act.Model, act.Verdict = perfiles.Reused, perfiles.Reused
		if c.Outcome != nil {
			if v, err := c.Outcome(c.Reused); err == nil {
				act.Verdict = perfiles.Reused + ": " + v
			}
		}
		r.Store.Record(ctx, act)
		return perfiles.Reply{Text: c.Reused, Model: perfiles.Reused}, nil
	}
	cfg := r.Config(c.Agent)
	if !cfg.Enabled || cfg.Model == "" {
		if c.Fallback != nil {
			act.Model, act.Verdict = perfiles.ByRules, c.Fallback()
			r.Store.Record(ctx, act)
		}
		return perfiles.Reply{}, perfiles.ErrOff
	}
	act.Paid = Paid(cfg.Provider, cfg.BaseURL)
	budgetNote := ""
	if b := r.Store.Current(c.Agent).Budget; b > 0 && act.Paid {
		if spent := r.Store.Spent(ctx, c.Agent); spent >= b {
			// Over the month's budget: the default connection when the
			// agent chose another and the default is at home; else the rules.
			base := perfiles.Resolve(r.AI(), nil)
			if r.Endpoint(c.Agent).Conn != base.Conn && base.Enabled && base.Model != "" && !Paid(base.Provider, base.BaseURL) {
				cfg = ai.Config{Enabled: true, Provider: base.Provider, BaseURL: base.BaseURL, Model: base.Model, Key: r.Reveal(base.Key)}
				act.Paid, budgetNote = false, "presupuesto del mes agotado: usó la conexión predeterminada"
			} else {
				act.Model, act.Error = perfiles.ByRules, fmt.Sprintf("presupuesto del mes agotado (%d de %d tokens)", spent, b)
				if c.Fallback != nil {
					act.Verdict = c.Fallback()
				}
				r.Store.Record(ctx, act)
				return perfiles.Reply{}, fmt.Errorf("%w: %s", perfiles.ErrOff, act.Error)
			}
		}
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = mode.Timeout
	}
	max := c.MaxTokens
	if max <= 0 {
		max = mode.MaxTokens
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	system := r.Store.System(c.Agent, c.Mode)
	var out string
	var err error
	var lp *loop
	if r.Tools != nil && len(mode.Tools)+len(mode.Effects) > 0 {
		lp = r.newLoop(p, mode, c, cfg, act.Paid, timeout)
		out, err = lp.run(cctx, system, c.User, max)
		act.Tools, act.Tokens = lp.uses, lp.tokens
	} else if cfg.Provider == perfiles.ClaudeCode {
		// The CLI has no plain call: one answer without tools.
		var m chat.Msg
		m, err = r.provider(cfg, false, timeout).Stream(cctx, chat.Request{System: system, Messages: []chat.Msg{{Role: "user", Text: c.User}}, MaxTokens: max}, nil)
		out, act.Tokens = m.Text, m.InTokens+m.OutTokens
	} else {
		var u ai.Usage
		out, u, err = ai.ChatUsage(cctx, cfg, r.HTTP(timeout), system, c.User, max)
		act.Tokens = u.In + u.Out
	}
	act.Model, act.Duration = cfg.Model, r.now().Sub(act.At)
	switch {
	case err != nil:
	case c.Outcome != nil:
		act.Verdict, err = c.Outcome(out)
	default:
		act.Verdict = "respondió"
	}
	rep := perfiles.Reply{Text: out, Model: cfg.Model}
	if err != nil {
		act.Error = err.Error()
		if c.Fallback != nil {
			act.Verdict = c.Fallback()
		}
	} else if lp != nil && lp.pending != nil {
		// Only a valid answer acts: a call cut short or misunderstood leaves
		// the incident to the pilot's own rule.
		rep.Action, rep.ActionID, rep.Decision = r.submit(ctx, c, *lp.pending, out)
		act.Action, act.ActionID = rep.Action, rep.ActionID
	}
	act.Input, act.Output = c.User, out
	if lp != nil {
		act.Steps = lp.steps
	}
	if budgetNote != "" {
		act.Verdict = strings.TrimPrefix(act.Verdict+" · "+budgetNote, " · ")
	}
	r.Store.Record(ctx, act)
	return rep, err
}

// Paid: a model that costs money per token, so it counts towards the
// agent's budget: Anthropic's API, or any server outside home. Claude Code
// draws on the subscription's limits, not on money per token.
func Paid(provider, baseURL string) bool {
	switch provider {
	case perfiles.ClaudeCode:
		return false
	case "anthropic":
		return true
	}
	u, err := url.Parse(baseURL)
	return err != nil || !outbound.IsLocal(u.Hostname())
}

// submit hands the action to the pilot and says, in Farranest's words, what
// became of it.
func (r *Runner) submit(ctx context.Context, c perfiles.Call, req pilotgate.Request, answer string) (string, int64, pilotgate.Mode) {
	req.Source = "agente:" + c.Agent
	// The agent won't come back to it: at the limit a person decides.
	req.Escalate = true
	if c.Reason != nil {
		if why := strings.TrimSpace(c.Reason(answer)); why != "" {
			req.Reason = clip(why, 300)
		}
	}
	// The pilot's apply outlives the call's deadline (a restart is launched,
	// not awaited).
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	d := r.Pilot.Submit(sctx, req)
	switch d.Mode {
	case pilotgate.Auto:
		return req.Title + ": lo hace el piloto y comprueba si se arregla", d.ID, d.Mode
	case pilotgate.Ask:
		return req.Title + ": espera a una persona", d.ID, d.Mode
	}
	why := d.Note
	if why == "" {
		why = "el piloto no lo hace"
	}
	return req.Title + ": no (" + why + ")", 0, d.Mode
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// loop is one call with tools.
type loop struct {
	r       *Runner
	who     caller.Caller
	prov    chat.Provider
	reads   map[string]bool
	effects map[string]bool
	defs    []chat.ToolDef
	act     func(tool string, args map[string]any) (pilotgate.Request, error)
	check   func(answer string, toolsUsed []string) string
	uses    []perfiles.ToolUse
	steps   []perfiles.Step
	pending *pilotgate.Request
	tokens  int
}

func (r *Runner) newLoop(p perfiles.Profile, mode perfiles.Mode, c perfiles.Call, cfg ai.Config, paid bool, timeout time.Duration) *loop {
	l := &loop{r: r, who: caller.Agent(p.ID, p.Scopes...), reads: map[string]bool{}, effects: map[string]bool{}, act: c.Act, check: c.Check, prov: r.provider(cfg, paid, timeout)}
	for _, d := range r.Tools.Defs(l.who) {
		if slices.Contains(mode.Tools, d.Name) && !d.Effect {
			l.reads[d.Name] = true
			l.defs = append(l.defs, chat.ToolDef{Name: d.Name, Description: d.Description, Schema: schema(d.Schema)})
		}
	}
	if c.Act != nil && r.Pilot != nil && len(mode.Effects) > 0 {
		// Effect tools are only described to the model: the agent's own
		// identity can't run them, the pilot does.
		for _, d := range r.Tools.Defs(caller.System("read", "restart", "update", "admin")) {
			if slices.Contains(mode.Effects, d.Name) && d.Effect && !d.Destructive {
				l.effects[d.Name] = true
				l.defs = append(l.defs, chat.ToolDef{Name: d.Name, Description: d.Description, Schema: schema(d.Schema)})
			}
		}
	}
	return l
}

func (r *Runner) provider(cfg ai.Config, paid bool, timeout time.Duration) chat.Provider {
	newProv := r.Provider
	if newProv == nil {
		newProv = chat.NewProvider
	}
	return newProv(chat.Config{Provider: cfg.Provider, BaseURL: cfg.BaseURL, Model: cfg.Model, Key: cfg.Key, Usage: paid}, r.HTTP(timeout))
}

// schema drops what Farranest fills in itself: the idempotency key and the
// incident (the call's own).
func schema(in map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range in {
		out[k] = v
	}
	if props, ok := in["properties"].(map[string]any); ok {
		p := map[string]any{}
		for k, v := range props {
			if k != "idempotencyKey" && k != "incidentId" {
				p[k] = v
			}
		}
		out["properties"] = p
	}
	if req, ok := in["required"].([]string); ok {
		out["required"] = slices.DeleteFunc(slices.Clone(req), func(k string) bool { return k == "incidentId" })
	}
	return out
}

func (l *loop) run(ctx context.Context, system, user string, max int) (string, error) {
	msgs := []chat.Msg{{Role: "user", Text: user}}
	checked := false
	for step := 0; step < perfiles.MaxSteps; step++ {
		req := chat.Request{System: system, Messages: msgs, Tools: l.defs, MaxTokens: max}
		if step == perfiles.MaxSteps-1 {
			req.Tools = nil // the last step must give the answer
		}
		out, err := l.prov.Stream(ctx, req, nil)
		l.tokens += out.InTokens + out.OutTokens
		if err != nil {
			return out.Text, err
		}
		if len(out.Calls) == 0 && l.check != nil && !checked && step < perfiles.MaxSteps-2 {
			// One more step is left to act on it, and the last has no tools.
			checked = true
			var used []string
			for _, u := range l.uses {
				used = append(used, u.Tool)
			}
			if again := l.check(out.Text, used); again != "" {
				l.use("comprobación", "pidió mirar antes de contestar")
				msgs = append(msgs, out, chat.Msg{Role: "user", Text: again})
				continue
			}
		}
		if len(out.Calls) == 0 || req.Tools == nil {
			return out.Text, nil
		}
		msgs = append(msgs, out)
		for _, tc := range out.Calls {
			res := l.call(ctx, tc)
			l.steps = append(l.steps, perfiles.Step{Tool: tc.Name, Args: string(tc.Args), Result: res})
			msgs = append(msgs, chat.Msg{Role: "tool", CallID: tc.ID, Name: tc.Name, Text: res})
		}
	}
	return "", errors.New("la IA no llegó a contestar")
}

// call runs one tool and returns what the model reads.
func (l *loop) call(ctx context.Context, tc chat.ToolCall) string {
	var args map[string]any
	if len(tc.Args) > 0 && json.Unmarshal(tc.Args, &args) != nil {
		l.use(tc.Name, "error: argumentos que no son JSON")
		return "Error: los argumentos no son JSON válido."
	}
	switch {
	case l.reads[tc.Name]:
		res, err := l.r.Tools.Invoke(ctx, l.who, tc.Name, args)
		switch {
		case err != nil:
			l.use(tc.Name, "error: "+err.Error())
			return "Error: " + err.Error()
		case res.IsError:
			l.use(tc.Name, "error: "+res.Text)
			return res.Text
		}
		l.use(tc.Name, "")
		return chat.Wrap(tc.Name, res.Text)
	case l.effects[tc.Name]:
		if l.pending != nil {
			l.use(tc.Name, "rechazada: solo una acción por llamada")
			return "No: ya pediste una acción («" + l.pending.Title + "»). Solo hay una por llamada."
		}
		delete(args, "idempotencyKey")
		delete(args, "incidentId")
		req, err := l.act(tc.Name, args)
		if err != nil {
			l.use(tc.Name, "rechazada: "+err.Error())
			return "No: " + err.Error() + ". No se ha hecho nada."
		}
		l.pending = &req
		l.use(tc.Name, "")
		return "Anotado: «" + req.Title + "». No se hace todavía: cuando contestes, Farranest lo pasa al piloto, que lo hace, lo propone a una persona o lo descarta según su política. Ahora da tu respuesta final."
	}
	l.use(tc.Name, "no existe en esta llamada")
	return "Error: esa herramienta no existe en esta llamada."
}

func (l *loop) use(tool, note string) {
	l.uses = append(l.uses, perfiles.ToolUse{Tool: tool, Note: note})
}

// Correct implements perfiles.Runner.
func (r *Runner) Correct(ctx context.Context, c perfiles.Correction) { r.Store.Correct(ctx, c) }
