package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/caller"
)

// editDoer is the lab, whose machine also answers what a change would do.
type editDoer struct {
	labDoer
	status  int
	preview string
	asked   int
}

func (d *editDoer) Do(ctx context.Context, c caller.Caller, method, path string, body any, h map[string]string) (int, json.RawMessage, error) {
	if method != "POST" {
		return d.labDoer.Do(ctx, c, method, path, body, h)
	}
	if path != "/api/v1/containers/1:jellyfin/files/preview" && path != "/api/v1/containers/1:grafana/files/preview" {
		d.t.Errorf("judging did POST %s", path)
	}
	d.asked++
	return d.status, json.RawMessage(d.preview), nil
}

func TestEditAsksUnlessHarmless(t *testing.T) {
	admin := caller.Caller{Kind: "user", Name: "sam", Scopes: []string{"read", "logs", "admin"}}
	const free = `{"free":true,"why":[],"diff":[{"op":"-","text":"mem_limit: 24m"},{"op":"+","text":"mem_limit: 96m"}]}`
	for _, c := range []struct {
		what, container string
		status          int
		preview         string
		class           Class
		in              bool
		says            string
	}{
		{"harmless, of the case", "1:jellyfin", 200, free, Reversible, true, "+ mem_limit: 96m"},
		{"harmless, of another app", "1:grafana", 200, free, Reversible, false, "+ mem_limit: 96m"},
		{"it needs a person", "1:jellyfin", 200, `{"free":false,"why":["it changes services.jellyfin.ports"],"diff":[]}`, Ask, false, "ports"},
		{"an answer that says nothing", "1:jellyfin", 200, `{}`, Ask, false, ""},
		{"it can't be made: the call says why", "1:jellyfin", 409, `{"error":"refused"}`, Reversible, true, ""},
	} {
		d := &editDoer{labDoer: labDoer{t}, status: c.status, preview: c.preview}
		v := (&Server{Doer: d}).Judge(context.Background(), admin, "edit_app_config",
			map[string]any{"container": c.container, "path": "/srv/compose.yaml", "old": "24m", "new": "96m", "version": "v"}, Case{Said: []string{"jellyfin fails"}})
		if v.Class != c.class || v.InCase != c.in || !strings.Contains(v.Says, c.says) || d.asked != 1 {
			t.Errorf("%s: %+v, asked %d times", c.what, v, d.asked)
		}
	}
}

func TestEditMayDelete(t *testing.T) {
	raw := map[string]any{"container": "1:jellyfin", "path": "/srv/compose.yaml", "old": "    mem_limit: 24m\n", "new": "", "version": "v"}
	if _, err := editTool.validate(raw); err != nil {
		t.Errorf("empty new: %v", err)
	}
	raw["old"] = ""
	if _, err := editTool.validate(raw); err == nil {
		t.Error("an empty old text was taken")
	}
}

// The person's yes goes with the state of what they saw, whatever the model wrote.
func TestEditTiedToWhatWasSeen(t *testing.T) {
	admin := caller.Caller{Kind: "user", Name: "sam", Scopes: []string{"read", "logs", "admin"}}
	d := &editDoer{labDoer: labDoer{t}, status: 200, preview: `{"free":false,"keys":["services.jellyfin.ports"],"why":["it changes more"],"state":"s1","diff":[]}`}
	raw := map[string]any{"container": "1:jellyfin", "path": "/srv/compose.yaml", "old": "24m", "new": "96m", "version": "v", "state": "of the model"}
	v := (&Server{Doer: d}).Judge(context.Background(), admin, "edit_app_config", raw, Case{})
	if v.Pins["state"] != "s1" || !strings.Contains(v.Says, "it changes services.jellyfin.ports") {
		t.Errorf("%+v", v)
	}
	raw["state"] = v.Pins["state"]
	a, err := editTool.validate(raw)
	if err != nil {
		t.Fatal(err)
	}
	if b := editBody(a); b["state"] != "s1" {
		t.Errorf("%v", b)
	}
	if props := editTool.schema()["properties"].(map[string]any); props["state"] != nil {
		t.Error("the model is told about it")
	}
}
