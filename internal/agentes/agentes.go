// Package agentes runs every call of Farranest's AI agents (ARCHITECTURE.md,
// "Agents and profiles"): it takes the agent's current prompt for the mode
// and its model from the profiles (internal/perfiles), calls the model
// through the AI gate (airgap and "Outbound connections") and writes the
// call in the agent's activity. The chat streams its own calls with the same
// prompt, model and activity.
//
// Every call runs on the loop the chat uses (internal/agentloop). A mode with
// tools (perfiles.Mode.Tools) reads through the MCP server as "agent:<id>",
// with only its profile's scopes and the mode's tools. An effect tool never
// runs here: the call's Act binds it to the call's object, and once the final
// answer is valid it goes to the pilot's gate, which applies the policy (the
// agent's autonomy), the per-target limit, the agent's brake, the journal
// and the verification ("Agent tools").
package agentes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/farravid/farranest/internal/agentloop"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/redact"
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
	Reveal func(field, sealed string) string
	// HTTP is the client for a call that may take up to timeout (the AI gate).
	HTTP func(timeout time.Duration) *http.Client
	Now  func() time.Time
	// Tools is the MCP server (nil: every mode is one call with the facts).
	Tools Tools
	// Pilot takes the agents' actions (nil: no effect tool is offered).
	Pilot Pilot
	// Provider makes the model's client (nil: llm.New).
	Provider func(c llm.Conn, hc *http.Client) (llm.Provider, error)

	spending sync.Map // agent → *atomic.Int64
}

// underWay is what the agent's calls that have not ended have spent, which the
// activity does not have yet.
func (r *Runner) underWay(agent string) *atomic.Int64 {
	n, _ := r.spending.LoadOrStore(agent, new(atomic.Int64))
	return n.(*atomic.Int64)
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

// conn is e as the client's connection, key revealed.
func (r *Runner) conn(e perfiles.Endpoint) llm.Conn {
	return llm.Conn{Provider: e.Provider, BaseURL: e.BaseURL, Model: e.Model, Key: r.Reveal(settings.FieldAIKey, e.Key)}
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
		return perfiles.Reply{}, errors.New("agent " + c.Agent + " has no mode " + c.Mode)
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
	e := r.Endpoint(c.Agent)
	if !e.Enabled || e.Model == "" {
		if c.Fallback != nil {
			act.Model, act.Verdict = perfiles.ByRules, c.Fallback()
			r.Store.Record(ctx, act)
		}
		return perfiles.Reply{}, perfiles.ErrOff
	}
	cfg := r.conn(e)
	act.Paid = Paid(cfg.Provider, cfg.BaseURL)
	budgetNote := ""
	b := r.Store.Current(c.Agent).Budget
	if b > 0 && act.Paid {
		if spent := r.Store.Spent(ctx, c.Agent) + int(r.underWay(c.Agent).Load()); spent >= b {
			// Over the month's budget: the default connection when the
			// agent chose another and the default is at home; else the rules.
			base := perfiles.Resolve(r.AI(), nil)
			if e.Conn != base.Conn && base.Enabled && base.Model != "" && !Paid(base.Provider, base.BaseURL) {
				cfg = r.conn(base)
				act.Paid, budgetNote = false, "monthly budget used up: used the default connection"
			} else {
				act.Model, act.Error = perfiles.ByRules, fmt.Sprintf("monthly budget used up (%d of %d tokens)", spent, b)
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
	reasoning := r.Store.Reasoning(c.Agent)
	timeout = perfiles.TimeToReason(timeout, reasoning)
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	system := r.Store.System(c.Agent, c.Mode)
	var out string
	lp := r.newLoop(p, mode, c)
	imagesNote, notRun := "", false
	cfg.Usage = act.Paid
	prov, err := r.provider(cfg, timeout)
	if err != nil {
		err = &agentloop.Failure{Why: agentloop.Server, Err: err}
	} else {
		// An agent decides (is this update safe, what to restart): the same facts
		// must get the same answer.
		req := llm.Request{System: system, Messages: []llm.Msg{{Role: "user", Text: c.User, Images: c.Images}}, Tools: lp.defs,
			MaxTokens: max, Temperature: llm.Zero(), Reasoning: reasoning}
		l := agentloop.Loop{Provider: prov, Host: lp, Schema: mode.Schema, Once: c.Once,
			// There is one action per call: once it is asked for, no other counts.
			Acts: func(tool string) bool { return lp.pending == nil && lp.effects[tool] }}
		if b > 0 && act.Paid {
			under := r.underWay(c.Agent)
			lp.under = under
			defer func() { under.Add(-int64(lp.tokens)) }() // the activity has them by then
			l.Spent = func() bool { return r.Store.Spent(ctx, c.Agent)+int(under.Load()) >= b }
		}
		if c.Outcome != nil {
			l.Valid = func(answer string) (err error) {
				act.Verdict, err = c.Outcome(answer)
				return err
			}
		}
		if c.Check != nil {
			l.Check = lp.checked(c.Check)
		}
		out, _, err = l.Run(cctx, req)
		if errors.Is(err, llm.ErrNoImages) {
			imagesNote = "images not supported: reviewed without them"
			req.Messages[0].Images = nil
			out, _, err = l.Run(cctx, req)
		}
		if c.Outcome != nil && errors.Is(err, agentloop.ErrNotRun) {
			// The answer is valid, and whoever asked is told what it lacks.
			notRun, err = lp.pending == nil, nil
		}
		act.Tools, act.Tokens = lp.uses, lp.tokens
	}
	act.Model, act.Duration = cfg.Model, r.now().Sub(act.At)
	act.Output = out
	if f := (*agentloop.Failure)(nil); err != nil && (!errors.As(err, &f) || f.Why != agentloop.Answer) {
		out = "" // half an answer is none: only the activity shows it
	}
	if err != nil {
		act.Verdict = ""
	} else if c.Outcome == nil {
		act.Verdict = "Answered"
	}
	rep := perfiles.Reply{Steps: lp.steps, Text: out, NotRun: notRun, Model: cfg.Model, Tokens: act.Tokens}
	if err != nil {
		act.Error = err.Error()
		if c.Fallback != nil {
			act.Verdict = c.Fallback()
		}
	} else if lp.pending != nil {
		// Only a valid answer acts: a call cut short or misunderstood leaves
		// the incident to the pilot's own rule.
		rep.Action, rep.ActionID, rep.Decision = r.submit(ctx, c, *lp.pending, out)
		act.Action, act.ActionID = rep.Action, rep.ActionID
	}
	act.Input = c.User
	if n := len(c.Images); n > 0 {
		act.Input += fmt.Sprintf(" (+%d images)", n)
	}
	if imagesNote != "" {
		act.Verdict = strings.TrimPrefix(act.Verdict+" · "+imagesNote, " · ")
	}
	act.Steps = lp.steps
	if notRun {
		act.Verdict += " · " + agentloop.ErrNotRun.Error()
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
	req.Source = "agent:" + c.Agent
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
		return fmt.Sprintf("%s: the pilot does it and checks whether it gets fixed", req.Title), d.ID, d.Mode
	case pilotgate.Ask:
		return fmt.Sprintf("%s: waits for a person", req.Title), d.ID, d.Mode
	}
	why := d.Note
	if why == "" {
		why = "the pilot does not do it"
	}
	// An ID here is the action under way for another incident: this one waits for it.
	return fmt.Sprintf("%s: not done (%s)", req.Title, why), d.ID, d.Mode
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// loop is what one call reads and asks for (agentloop.Host): it reads as the
// agent, and keeps the action it asks for until the answer is valid.
type loop struct {
	r       *Runner
	who     caller.Caller
	reads   map[string]bool
	effects map[string]bool
	defs    []llm.ToolDef
	act     func(tool string, args map[string]any) (pilotgate.Request, error)
	uses    []perfiles.ToolUse
	steps   []perfiles.Step
	pending *pilotgate.Request
	tokens  int
	under   *atomic.Int64 // counts them too, with a budget
}

func (r *Runner) newLoop(p perfiles.Profile, mode perfiles.Mode, c perfiles.Call) *loop {
	l := &loop{r: r, who: caller.Agent(p.ID, p.Scopes...), reads: map[string]bool{}, effects: map[string]bool{}, act: c.Act}
	if r.Tools == nil {
		return l
	}
	for _, d := range r.Tools.Defs(l.who) {
		if (slices.Contains(mode.Tools, d.Name) || len(mode.Tools) > 0 && mcp.Outside(d.Name)) && !d.Effect {
			l.reads[d.Name] = true
			l.defs = append(l.defs, llm.ToolDef{Name: d.Name, Description: d.Description, Schema: d.Schema})
		}
	}
	if c.Act != nil && r.Pilot != nil && len(mode.Effects) > 0 {
		// Effect tools are only described to the model: the agent's own
		// identity can't run them, the pilot does.
		who := caller.System("read", "restart", "update", "admin")
		who.Kind = "user" // run_command is only in a person's list: here it is a proposal for one
		for _, d := range r.Tools.Defs(who) {
			if slices.Contains(mode.Effects, d.Name) && d.Effect && !d.Destructive {
				l.effects[d.Name] = true
				l.defs = append(l.defs, llm.ToolDef{Name: d.Name, Description: d.Description, Schema: schema(d.Schema)})
			}
		}
	}
	return l
}

func (r *Runner) provider(c llm.Conn, timeout time.Duration) (llm.Provider, error) {
	if r.Provider != nil {
		return r.Provider(c, r.HTTP(timeout))
	}
	return llm.New(c, r.HTTP(timeout))
}

// schema drops from an effect tool what Farranest fills in itself: the
// idempotency key and the incident (the call's own).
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

// SentBack changes nothing: the pilot decides on every action.
func (l *loop) SentBack() {}

func (l *loop) Begin(context.Context) (func(string), error) { return nil, nil }

func (l *loop) End(_ context.Context, m llm.Msg, _ error) {
	l.tokens += m.InTokens + m.OutTokens
	if l.under != nil {
		l.under.Add(int64(m.InTokens + m.OutTokens))
	}
}

// keptArgs is what the activity keeps of a call's arguments: anyone who may read
// logs reads it.
func keptArgs(tool string, raw json.RawMessage) string {
	if tool == "run_command" {
		return string(mcp.HideCommand(raw))
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil {
		return redact.Text(string(raw))
	}
	hid := false
	v = hideSecrets(v, &hid)
	if !hid {
		return string(raw)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func hideSecrets(v any, hid *bool) any {
	switch x := v.(type) {
	case string:
		s := redact.Text(x)
		*hid = *hid || s != x
		return s
	case []any:
		for i := range x {
			x[i] = hideSecrets(x[i], hid)
		}
	case map[string]any:
		for k := range x {
			x[k] = hideSecrets(x[k], hid)
		}
	}
	return v
}

func (l *loop) Do(ctx context.Context, calls []llm.ToolCall) (results []llm.Msg, wait bool) {
	for _, tc := range calls {
		res := l.call(ctx, &tc)
		l.steps = append(l.steps, perfiles.Step{Tool: tc.Name, Args: keptArgs(tc.Name, tc.Args), Result: res})
		results = append(results, llm.Msg{Role: "tool", CallID: tc.ID, Name: tc.Name, Text: res, Kept: l.effects[tc.Name], Failed: l.uses[len(l.uses)-1].Note != ""})
	}
	return results, false
}

// checked gives the call's Check the tools used so far, and notes in the
// activity that it sent the model back.
func (l *loop) checked(check func(answer string, toolsUsed []string) string) func(string) string {
	return func(answer string) string {
		var used []string
		for _, u := range l.uses {
			used = append(used, u.Tool)
		}
		again := check(answer, used)
		if again != "" {
			l.use("Check", "asked to look before answering")
		}
		return again
	}
}

// call runs one tool and returns what the model reads.
func (l *loop) call(ctx context.Context, tc *llm.ToolCall) string {
	var args map[string]any
	if len(tc.Args) > 0 && json.Unmarshal(tc.Args, &args) != nil {
		l.use(tc.Name, "error: arguments are not JSON")
		return "Error: the arguments are not valid JSON."
	}
	switch {
	case l.reads[tc.Name]:
		res, err := l.r.Tools.Invoke(ctx, l.who, tc.Name, args)
		if res.Sent != nil {
			tc.Args = res.Sent // the activity shows what went out
		}
		switch {
		case err != nil:
			l.use(tc.Name, fmt.Sprintf("error: %s", err))
			return llm.Wrap(tc.Name, "Error: "+err.Error())
		case res.IsError:
			// An error may repeat outside text (Docker, an agent, a forge).
			l.use(tc.Name, fmt.Sprintf("error: %s", res.Text))
			return llm.Wrap(tc.Name, res.Text)
		}
		l.use(tc.Name, "")
		return res.ForModel(tc.Name)
	case l.effects[tc.Name]:
		if l.pending != nil {
			l.use(tc.Name, "rejected: only one action per call")
			return "No: you already asked for an action (\"" + l.pending.Title + "\"). There is only one per call."
		}
		delete(args, "idempotencyKey")
		delete(args, "incidentId")
		req, err := l.act(tc.Name, args)
		if err != nil {
			l.use(tc.Name, fmt.Sprintf("rejected: %s", err))
			return "No: " + err.Error() + ". Nothing was done."
		}
		l.pending = &req
		l.use(tc.Name, "")
		return "Noted: \"" + req.Title + "\". It is not done yet: when you answer, Farranest hands it to the pilot, which does it, proposes it to a person or discards it according to its policy. Now give your final answer."
	}
	l.use(tc.Name, "does not exist in this call")
	var names []string
	for _, d := range l.defs {
		names = append(names, d.Name)
	}
	return "Error: that tool does not exist in this call." + mcp.Closest(tc.Name, names)
}

func (l *loop) use(tool, note string) {
	l.uses = append(l.uses, perfiles.ToolUse{Tool: tool, Note: note})
}

// Correct implements perfiles.Runner.
func (r *Runner) Correct(ctx context.Context, c perfiles.Correction) { r.Store.Correct(ctx, c) }
