package mcp

import (
	"encoding/json"

	"github.com/farravid/farranest/internal/agentproto"
)

var commandTool = tool{Name: "run_command", Title: "Run a command", Scopes: admin, PersonOnly: true, Class: Ask, On: onMachine, Refuses: commandRefuses, Pins: commandPins,
	Description: "Runs one shell command as root on a machine, only after a person approves that exact text on a card. For what no other tool does: look with the reading tools first, and prefer restart_unit, restart_container or edit_app_config when one of them is enough. Its machine must allow it (its field commands is ready). It has no terminal and no input, it is stopped after 5 minutes, and its output is cut at 64 KiB. Write one plain command, without passwords or other secrets.",
	Params: []param{pMachine(true),
		{Name: "command", Type: "string", Desc: "The command, for sh. A person has to read it whole: keep it short.", Required: true, MaxLen: agentproto.CommandMax},
		{Name: "why", Type: "string", Desc: "What it is for and what it changes, in one or two sentences, for the person who decides.", Required: true, MaxLen: agentproto.CommandWhyMax},
		{Name: "sha256", Type: "string", Internal: true}, {Name: "seen", Type: "string", Internal: true}},
	Untrusted: []string{"$.output", "$.machine"},
	Build: func(a args) call {
		return call{Method: "POST", Path: "/api/v1/machines/" + id(a, "machineId") + "/command", Body: commandBody(a)}
	}}

func commandBody(a args) map[string]any {
	return map[string]any{"command": a.str("command"), "why": a.str("why"), "sha256": a.str("sha256"), "seen": a.str("seen")}
}

// HideCommand is what is kept of a call whose command no card shows. It may be
// one refused for carrying a password, and more people read an agent's activity
// than may approve a command.
func HideCommand(raw json.RawMessage) json.RawMessage {
	const hidden = "(not kept: only an administrator reads it, in its proposal)"
	var in struct {
		MachineID json.Number `json:"machineId"`
	}
	json.Unmarshal(raw, &in)
	out := map[string]any{"command": hidden, "why": hidden}
	if in.MachineID != "" {
		out["machineId"] = in.MachineID
	}
	b, _ := json.Marshal(out)
	return b
}

// CommandCard is what Farranest itself knows of a command, for the person who decides.
type CommandCard struct {
	Machine string `json:"machine"`
	// Hostname is what the machine says of itself; Fingerprint, the start of its key's.
	Hostname    string `json:"hostname"`
	Fingerprint string `json:"fingerprint"`
	User        string `json:"user"`
	// Shown is the command with what can't be seen written out. Odd: there was some.
	Shown  string `json:"shown"`
	Odd    bool   `json:"odd"`
	SHA256 string `json:"sha256"`
	// HandsOff are the names of what is marked on that machine.
	HandsOff []string `json:"handsOff"`
	// Minutes is how long it may take.
	Minutes int `json:"minutes"`
}

type commandPreview struct {
	card *CommandCard
	// why is the model's reason, cleaned; seen, what the card says of the machine.
	why, seen string
	refused   string
}

func (w *world) command(a args) *commandPreview {
	if w.commands != nil {
		return w.commands
	}
	w.commands = &commandPreview{refused: "The machine that would run the command could not be checked"}
	st, body, err := w.doer.Do(w.ctx, w.c, "POST", "/api/v1/machines/"+id(a, "machineId")+"/command/preview", commandBody(a), nil)
	if err != nil {
		return w.commands
	}
	if st != 200 {
		var out struct{ Message string }
		if json.Unmarshal(body, &out) == nil && out.Message != "" {
			w.commands.refused = out.Message
		}
		return w.commands
	}
	var p struct {
		CommandCard
		Why  string `json:"why"`
		Seen string `json:"seen"`
	}
	if json.Unmarshal(body, &p) == nil && p.SHA256 != "" && p.Shown != "" && p.Seen != "" {
		w.commands = &commandPreview{card: &p.CommandCard, why: p.Why, seen: p.Seen}
	}
	return w.commands
}

// commandRefuses: what can't be shown whole to a person is not asked.
func commandRefuses(w *world, a args) string { return w.command(a).refused }

// commandPins ties the approval to that text on that machine, as the card shows it.
func commandPins(w *world, a args) map[string]any {
	if c := w.command(a); c.card != nil {
		return map[string]any{"sha256": c.card.SHA256, "seen": c.seen, "why": c.why}
	}
	return nil
}
