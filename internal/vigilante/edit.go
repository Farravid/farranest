package vigilante

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/appedit"
	"github.com/farravid/farranest/internal/pilotgate"
)

// bindEdit is bind for a change of configuration: only of a container of this
// run, and with what it does already worked out, for the person who decides.
func (v *Vigilante) bindEdit(ctx context.Context, args map[string]any, targets []target, failed *runbookParams) (pilotgate.Request, error) {
	str := func(k string) string { s, _ := args[k].(string); return s }
	r, err := bind("run_runbook", map[string]any{"runbookId": "restart", "target": str("container")}, targets, nil)
	if err != nil {
		return pilotgate.Request{}, err
	}
	var p struct {
		runbookParams
		Edit appedit.Input `json:"edit"`
	}
	json.Unmarshal(r.Params, &p)
	p.RunbookID, p.Target = "", ""
	p.Edit = appedit.Input{Path: str("path"), Old: str("old"), New: str("new"), Version: str("version")}
	// Looking at a change takes the permission to make one. It is Farranest that
	// looks, to propose it: applying it is the pilot's, once a person says so.
	who := v.who()
	who.Scopes = append(slices.Clone(who.Scopes), "admin")
	st, raw, err := v.Doer.Do(ctx, who, "POST", "/api/v1/containers/"+url.PathEscape(p.ContainerID)+"/files/preview", p.Edit, nil)
	if err != nil {
		return pilotgate.Request{}, err
	}
	var out struct {
		Message string
		appedit.Preview
	}
	json.Unmarshal(raw, &out)
	if st != 200 {
		return pilotgate.Request{}, fmt.Errorf("the change was not prepared: %s", out.Message)
	}
	first, followUp := actionTargets(p.IncidentID)
	if r.Target = first; failed != nil {
		r.Target = followUp
	}
	_, name, _ := strings.Cut(p.ContainerID, ":")
	r.Action = pilotgate.ConfigEdit
	r.Title = fmt.Sprintf("Change %s of %s", p.Edit.Path, name)
	r.Detail = strings.Join(out.Says(), "; ") + "\n" + agentproto.DiffText(out.Diff)
	p.Edit.State = out.State
	r.Params, _ = json.Marshal(p)
	return r, nil
}
