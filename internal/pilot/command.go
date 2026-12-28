package pilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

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
type NotNow struct{ Msg string }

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
	var ran struct {
		State    string `json:"state"`
		ExitCode *int   `json:"exitCode"`
	}
	if err := p.call(ctx, []string{"admin"}, "POST", in.path(), in.body(), h, &ran); err != nil {
		// These answers come before anything is sent to the machine.
		var refused *apiError
		if errors.As(err, &refused) && (refused.Code == "busy" || refused.Code == "read_only" || refused.Code == "commands_off") {
			return nil, "", NotNow{refused.Msg}
		}
		return nil, "", err
	}
	switch ran.State {
	case "timeout":
		return nil, "", errors.New("the command took too long and was stopped: what it had already done stays done")
	case "stopped":
		return nil, "", errors.New("a person stopped the command: what it had already done stays done")
	}
	return ranMemo{runbookParams: in.runbookParams, Exit: ran.ExitCode}, "", nil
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

// commandCard is what Farranest knows of a proposed command now, and whether it
// is still what was proposed.
func (p *Pilot) commandCard(ctx context.Context, a *Action) (card json.RawMessage, same bool, err error) {
	var in commandParams
	if a.param(&in) != nil || in.Command == "" {
		return nil, false, errors.New("the command is missing")
	}
	if err := p.call(ctx, []string{"admin"}, "POST", in.path()+"/preview", in.body(), nil, &card); err != nil {
		var refused *apiError
		if errors.As(err, &refused) {
			return nil, false, NotNow{refused.Msg}
		}
		return nil, false, err
	}
	var now struct{ SHA256, Seen string }
	if err := json.Unmarshal(card, &now); err != nil {
		return nil, false, err
	}
	return card, now.SHA256 == in.SHA256 && now.Seen == in.Seen, nil
}

// expire ends a waiting proposal whose resource is no longer as it was told.
func (p *Pilot) expire(ctx context.Context, a *Action) {
	res, err := p.DB.ExecContext(ctx, `UPDATE pilot_actions SET state='skipped' WHERE id=? AND state='awaiting'`, a.ID)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n == 1 {
		p.skipped(ctx, a, ErrChanged)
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
	out := CommandProposal{ID: id, MachineID: in.MachineID, Why: in.Why, Command: in.Command}
	if a.State == "awaiting" {
		p.checkAgain(ctx, a)
		p.settle(ctx)
		card, same, err := p.commandCard(ctx, a)
		switch {
		case err != nil:
			out.Refused = err.Error()
		case !same:
			p.expire(ctx, a)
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
		out.Card, out.Refused = nil, ""
	}
	writeJSON(w, 200, out)
}
