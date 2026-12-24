package vigilante

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/appedit"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/pilotgate"
)

type previewer struct {
	path   string
	status int
	body   string
}

func (p *previewer) Do(_ context.Context, c caller.Caller, method, path string, _ any, _ map[string]string) (int, json.RawMessage, error) {
	if !slices.Contains(c.Scopes, "admin") {
		return 403, json.RawMessage(`{"message":"the route asks for admin"}`), nil
	}
	p.path = method + " " + path
	return p.status, json.RawMessage(p.body), nil
}

func TestBindEdit(t *testing.T) {
	d := &previewer{status: 200, body: `{"free":true,"state":"s1","keys":["services.search.mem_limit"],"why":["bringing the app up also updates it"],"diff":[{"op":"-","text":"mem_limit: 24m"},{"op":"+","text":"mem_limit: 96m"}]}`}
	v := &Vigilante{Doer: d}
	inc := &incident{ID: 4, MonitorID: 20, MonitorName: "search"}
	ts := []target{{container: "2:search", name: "search", machineID: 2, incident: inc}, {unit: "a.service", machineID: 2, incident: inc}}
	args := map[string]any{"container": "2:search", "path": "/srv/compose.yaml", "old": "24m", "new": "96m", "version": "v"}
	r, err := v.bindEdit(context.Background(), args, ts, nil)
	if err != nil || r.Action != pilotgate.ConfigEdit || r.Target != "incident:4" || !strings.Contains(r.Detail, "+ mem_limit: 96m") || !strings.Contains(r.Title, "/srv/compose.yaml of search") {
		t.Fatalf("%+v %v", r, err)
	}
	if !strings.Contains(string(r.Params), `"containerId":"2:search"`) || !strings.Contains(string(r.Params), `"version":"v"`) || !strings.Contains(string(r.Params), `"incidentId":4`) || !strings.Contains(string(r.Params), `"state":"s1"`) {
		t.Errorf("%s", r.Params)
	}
	// All of it, however long: the engine decides where it can be approved.
	long := strings.Repeat(`{"op":"+","text":"# a line of explanation, nothing else"},`, 60)
	d.body = strings.Replace(d.body, `"diff":[`, `"diff":[`+long, 1)
	if r, err = v.bindEdit(context.Background(), args, ts, nil); err != nil || !strings.HasPrefix(r.Detail, "it changes services.search.mem_limit; bringing the app up also updates it\n") || !strings.Contains(r.Detail, "+ mem_limit: 96m") {
		t.Errorf("%q %v", r.Detail, err)
	}
	d.status, d.body = 409, `{"message":"read it again"}`
	if _, err := v.bindEdit(context.Background(), args, ts, nil); err == nil || !strings.Contains(err.Error(), "read it again") {
		t.Errorf("%v", err)
	}
	args["container"], d.path = "2:other", ""
	if _, err := v.bindEdit(context.Background(), args, ts, nil); err == nil || d.path != "" {
		t.Errorf("a container that did not fail: %v %s", err, d.path)
	}
}

// Another change of the same file is another attempt; the same one is not.
func TestSameEdit(t *testing.T) {
	edit := func(v string) runbookParams {
		return runbookParams{ContainerID: "2:search", Edit: &appedit.Input{Path: "/srv/compose.yaml", Old: "24m", New: v}}
	}
	if !edit("96m").same(edit("96m")) || edit("96m").same(edit("128m")) || edit("96m").same(runbookParams{ContainerID: "2:search"}) {
		t.Error("edits are told apart by what they change")
	}
}
