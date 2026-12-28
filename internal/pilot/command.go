package pilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/pilotgate"
)

// Commands an agent proposed with nobody there. The pilot only carries them:
// whether one runs is for the machine's endpoint, which looks for the person's
// approval in the hub's records.

// commandParams is the command and the card of when it was proposed.
type commandParams struct {
	runbookParams
	Command string `json:"command"`
	SHA256  string `json:"sha256"`
	Seen    string `json:"seen"`
	Why     string `json:"why"`
}

func (in commandParams) path() string {
	return fmt.Sprintf("/api/v1/machines/%d/command", in.MachineID)
}

func (in commandParams) body() map[string]string {
	return map[string]string{"command": in.Command, "sha256": in.SHA256, "seen": in.Seen, "why": in.Why}
}

// ranMemo is what the verification needs of a command that ran.
type ranMemo struct {
	runbookParams
	Exit *int `json:"exit,omitempty"`
}

// NotNow is why an approval could not be carried out and goes on waiting.
type NotNow struct{ Msg, Code string }

func (e NotNow) Error() string { return e.Msg }

type cardKey struct{}

type shownCard struct{ sha256, seen string }

// WithCard says which card the person who approves had in view. Without the one
// of its proposal, no command is approved.
func WithCard(ctx context.Context, sha256, seen string) context.Context {
	return context.WithValue(ctx, cardKey{}, shownCard{sha256, seen})
}

func sawCard(ctx context.Context, a *Action) bool {
	var in commandParams
	got, ok := ctx.Value(cardKey{}).(shownCard)
	return ok && a.param(&in) == nil && in.SHA256 != "" && in.Seen != "" && got == shownCard{in.SHA256, in.Seen}
}

func applyCommand(ctx context.Context, p *Pilot, a *Action) (any, string, error) {
	var in commandParams
	if a.param(&in) != nil || in.Command == "" || in.MachineID == 0 {
		return nil, "", errors.New("the command is missing")
	}
	h := in.headers(a)
	delete(h, "Idempotency-Key")
	h["X-Farranest-Pilot-Action"] = strconv.FormatInt(a.ID, 10)
	var ran agentproto.CommandEnd
	if err := p.call(ctx, []string{"admin"}, "POST", in.path(), in.body(), h, &ran); err != nil {
		// These answers come before anything is sent to the machine.
		var refused *apiError
		if errors.As(err, &refused) && (refused.Code == "busy" || refused.Code == "read_only" || refused.Code == "commands_off") {
			return nil, "", NotNow{refused.Msg, refused.Code}
		}
		return nil, "", err
	}
	p.ends.keep(a.ID, ran)
	switch ran.State {
	case "timeout":
		return nil, "", errors.New("the command took too long and was stopped: what it had already done stays done")
	case "stopped":
		return nil, "", errors.New("a person stopped the command: what it had already done stays done")
	}
	return ranMemo{runbookParams: in.runbookParams, Exit: ran.ExitCode}, "", nil
}

// commandEnds are the outputs of the last commands approved.
type commandEnds struct {
	mu   sync.Mutex
	ids  []int64
	byID map[int64]agentproto.CommandEnd
}

const keptEnds = 20

func (e *commandEnds) keep(id int64, end agentproto.CommandEnd) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.byID == nil {
		e.byID = map[int64]agentproto.CommandEnd{}
	}
	e.byID[id] = end
	if e.ids = append(e.ids, id); len(e.ids) > keptEnds {
		delete(e.byID, e.ids[0])
		e.ids = e.ids[1:]
	}
}

// commandEnd is nil while the command runs, and when it never did.
func (p *Pilot) commandEnd(ctx context.Context, a *Action) *agentproto.CommandEnd {
	p.ends.mu.Lock()
	end, ok := p.ends.byID[a.ID]
	p.ends.mu.Unlock()
	if ok {
		return &end
	}
	var from, to int64
	if p.DB.QueryRowContext(ctx, `SELECT state, exit_code, started_at, COALESCE(ended_at, started_at) FROM commands WHERE approval=? AND state<>'failed'`,
		fmt.Sprintf("pilot:%d", a.ID)).Scan(&end.State, &end.ExitCode, &from, &to) != nil {
		return nil
	}
	if end.State == "running" {
		if a.State == "applying" {
			return nil
		}
		end.State = "unknown" // Farranest restarted meanwhile
	}
	end.Seconds = int((to - from + 500) / 1000)
	return &end
}

// verifyCommand looks at the problem, not at the exit code, and says both.
func verifyCommand(ctx context.Context, p *Pilot, a *Action) (bool, string, error) {
	again, note, err := verifyRunbook(ctx, p, a)
	var m ranMemo
	if again || !a.memo(&m) || m.Exit == nil {
		return again, note, err
	}
	if err != nil {
		return false, note, fmt.Errorf("the command ended with exit code %d, but %w", *m.Exit, err)
	}
	if note != "" {
		note = fmt.Sprintf("The command ended with exit code %d. %s", *m.Exit, note)
	}
	return false, note, nil
}

// checkAgain runs the monitor of a command's incident now, so that a problem
// that ended by itself is known before anything runs. A monitor that can't be
// run by hand leaves it to its incident.
func (p *Pilot) checkAgain(ctx context.Context, a *Action) {
	var in runbookParams
	if a.param(&in) == nil && in.MonitorID != 0 && in.FindingID == 0 {
		p.call(ctx, []string{"read"}, "POST", fmt.Sprintf("/api/v1/monitors/%d/check", in.MonitorID), nil, nil, nil)
	}
}

// commandCard is what Farranest knows of a proposed command now, and what
// changed since it was proposed: nil if nothing did.
func (p *Pilot) commandCard(ctx context.Context, a *Action) (card json.RawMessage, changed, err error) {
	var in commandParams
	if a.param(&in) != nil || in.Command == "" {
		return nil, nil, errors.New("the command is missing")
	}
	if err := p.call(ctx, []string{"admin"}, "POST", in.path()+"/preview", in.body(), nil, &card); err != nil {
		var refused *apiError
		if errors.As(err, &refused) {
			return nil, nil, NotNow{refused.Msg, refused.Code}
		}
		return nil, nil, err
	}
	var now struct{ SHA256, Seen string }
	if err := json.Unmarshal(card, &now); err != nil {
		return nil, nil, err
	}
	switch {
	case now.SHA256 != in.SHA256:
		return card, errors.New("This is no longer the machine the command was proposed for, so it was not run"), nil
	case now.Seen != in.Seen:
		return card, p.cardChange(ctx, a, in.MachineID), nil
	}
	return card, nil, nil
}

// cardChange says which part of the card is not as it was.
func (p *Pilot) cardChange(ctx context.Context, a *Action, machine int64) error {
	marks, _ := p.HandsOff.OnMachine(ctx, machine)
	for _, m := range marks {
		if m.At.After(a.CreatedAt) {
			return fmt.Errorf("%s was marked as hands off after the command was proposed, so it was not run", m.Name)
		}
	}
	return errors.New("The machine's name, its hostname or what is marked as hands off on it changed after the command was proposed, so it was not run")
}

// expire ends a waiting proposal whose resource is no longer as it was told.
func (p *Pilot) expire(ctx context.Context, a *Action, why error) {
	res, err := p.DB.ExecContext(ctx, `UPDATE pilot_actions SET state='skipped' WHERE id=? AND state='awaiting'`, a.ID)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n == 1 {
		p.skipped(ctx, a, why)
		p.withdraw(ctx, a)
	}
}

// CommandProposal is a proposed command as the person who decides sees it.
type CommandProposal struct {
	ID    int64  `json:"id"`
	State string `json:"state"`
	// Result is why it no longer waits.
	Result    *string `json:"result"`
	MachineID int64   `json:"machineId"`
	Why       string  `json:"why"`
	Command   string  `json:"command"`
	// Card is the CommandPreview of now. Nil when it can't be run: Refused says why.
	Card    json.RawMessage `json:"card"`
	Refused string          `json:"refused"`
	// RefusedCode is the error code of that answer.
	RefusedCode string `json:"refusedCode"`
	// End is set once it ran.
	End *agentproto.CommandEnd `json:"end"`
}

// hCommand is a POST because opening a proposal looks at the problem again, and
// ends the proposal if it is no longer needed.
func (p *Pilot) hCommand(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	l10n.Keys(r, "result", "refused")
	ctx := r.Context()
	id, ok := handsoff.ID(r.PathValue("id"))
	if !ok {
		writeErr(w, 400, "bad_id", "")
		return
	}
	a, ok := p.get(ctx, id)
	if !ok || a.Action != pilotgate.CommandRun {
		writeErr(w, 404, "not_found", "That action does not exist")
		return
	}
	var in commandParams
	a.param(&in)
	shown, _ := agentproto.ShownCommand(in.Command)
	out := CommandProposal{ID: id, MachineID: in.MachineID, Why: in.Why, Command: shown}
	if a.State == "awaiting" {
		p.checkAgain(ctx, a)
		p.settle(ctx)
		card, changed, err := p.commandCard(ctx, a)
		switch {
		case err != nil:
			out.Refused = err.Error()
			if n := new(NotNow); errors.As(err, n) {
				out.RefusedCode = n.Code
			}
		case changed != nil:
			p.expire(ctx, a, changed)
		default:
			out.Card = card
		}
		if a, ok = p.get(ctx, id); !ok {
			writeErr(w, 404, "not_found", "That action does not exist")
			return
		}
	}
	out.State, out.Result = a.State, a.Result
	if a.State != "awaiting" {
		out.Card, out.Refused, out.RefusedCode = nil, "", ""
		out.End = p.commandEnd(ctx, a)
	}
	writeJSON(w, 200, out)
}
