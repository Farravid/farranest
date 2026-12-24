package mcp

import (
	"encoding/json"
	"strings"

	"github.com/farravid/farranest/internal/agentproto"
)

var editTool = tool{Name: "edit_app_config", Title: "Change a configuration file", Scopes: admin, Class: Reversible, On: onContainer, Asks: editAsks, Says: editSays, Pins: editPins,
	Description: "Replaces one text with another in a file of a container's app (its compose, its .env or its own configuration), restarts the app and checks it: if it does not work, the file goes back as it was. Read the file first with read_app_file. Change as little as possible, in one call. A ‹hidden› value can't be changed, moved or copied: leave it where it is. Limits, restarts and healthcheck times of a compose file are changed at once; anything else waits for a person.",
	Params: []param{pContainer(),
		{Name: "path", Type: "string", Desc: "Path as list_app_files gives it.", Required: true, MaxLen: 4096},
		{Name: "old", Type: "string", Desc: "Text to replace, exactly as read_app_file shows it, with its indentation. It must be in the file only once: add lines around it if it is not.", Required: true, MaxLen: agentproto.MaxLookFile},
		{Name: "new", Type: "string", Desc: "Text that takes its place. Empty deletes it.", Required: true, Empty: true, MaxLen: agentproto.MaxLookFile},
		{Name: "version", Type: "string", Desc: "version that read_app_file gave.", Required: true},
		{Name: "state", Type: "string", Internal: true}},
	Untrusted: []string{"$.path", "$.service", "$.diff", "$.message"},
	Build: func(a args) call {
		return call{Method: "POST", Path: ofContainer("/files/content")(a), Body: editBody(a)}
	}}

func editBody(a args) map[string]any {
	return map[string]any{"path": a.str("path"), "old": a.str("old"), "new": a.str("new"), "version": a.str("version"), "state": a.str("state")}
}

// editPreview is what the machine says the change would do.
type editPreview struct {
	OK bool `json:"-"`
	agentproto.EditPreview
}

func (w *world) edit(a args) *editPreview {
	if w.edits != nil {
		return w.edits
	}
	w.edits = &editPreview{}
	st, body, err := w.doer.Do(w.ctx, w.c, "POST", ofContainer("/files/preview")(a), editBody(a), nil)
	w.edits.OK = err == nil && st == 200 && json.Unmarshal(body, w.edits) == nil
	return w.edits
}

// editAsks: a change that can't be made has nothing to approve. The call says
// why, and the route has the last word.
func editAsks(w *world, a args) bool {
	p := w.edit(a)
	return p.OK && !p.Free
}

func editSays(w *world, a args) string {
	p := w.edit(a)
	if !p.OK {
		return ""
	}
	return strings.TrimRight(strings.Join(p.Says(), "; ")+"\n"+agentproto.DiffText(p.Diff), "\n")
}

// editPins ties what a person says yes to to what they saw.
func editPins(w *world, a args) map[string]any {
	if p := w.edit(a); p.OK {
		return map[string]any{"state": p.State}
	}
	return nil
}
