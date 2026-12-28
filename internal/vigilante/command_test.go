package vigilante

import (
	"context"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/pilotgate"
)

func TestBindCommand(t *testing.T) {
	v, _, _ := setup(t)
	d := &previewer{status: 200, body: `{"machine":"nas","sha256":"ab","seen":"s1","why":"the unit is stuck"}`}
	v.Doer = d
	ctx := context.Background()
	incs := []*incident{{ID: 1, MonitorID: 10, container: &ctr{ID: "2:app", MachineID: 2}}, {ID: 2, MonitorID: 11, container: &ctr{ID: "3:db", MachineID: 3}}}
	args := map[string]any{"machineId": 3.0, "command": "systemctl reset-failed db", "why": "the unit is stuck"}
	r, err := v.bindCommand(ctx, args, incs, nil)
	if err != nil || r.Action != pilotgate.CommandRun || r.Target != "incident:2" || d.path != "POST /api/v1/machines/3/command/preview" {
		t.Fatalf("%+v %v %s", r, err, d.path)
	}
	if strings.Contains(r.Title+r.Detail+r.Reason, "reset-failed") {
		t.Errorf("a notice would carry the command: %+v", r)
	}
	for _, want := range []string{`"incidentId":2`, `"machineId":3`, `"sha256":"ab"`, `"seen":"s1"`, `"command":"systemctl reset-failed db"`} {
		if !strings.Contains(string(r.Params), want) {
			t.Errorf("without %s: %s", want, r.Params)
		}
	}
	args["machineId"] = 9.0
	if _, err := v.bindCommand(ctx, args, incs, nil); err == nil {
		t.Error("on a machine that is not of these incidents")
	}
	args["machineId"] = 3.0
	d.status, d.body = 403, `{"message":"its agent does not allow commands"}`
	if _, err := v.bindCommand(ctx, args, incs, nil); err == nil || !strings.Contains(err.Error(), "does not allow commands") {
		t.Errorf("refused: %v", err)
	}
	d.status, d.body = 200, `{"machine":"nas","sha256":"ab","seen":"s1"}`
	// One for each incident; one that Farranest dropped does not count.
	for state, free := range map[string]bool{"skipped": true, "awaiting": false} {
		v.DB.Exec(`INSERT INTO pilot_actions(action,target,title,source,mode,state,params,created_at) VALUES('command.run','incident:2','x','agent:watchdog','ask',?,?,0)`, state, string(r.Params))
		if _, err := v.bindCommand(ctx, args, incs, nil); (err == nil) != free {
			t.Errorf("after one %s: %v", state, err)
		}
		v.DB.Exec(`DELETE FROM pilot_actions`)
	}
}

func TestCommandsOnlyWhereAllowed(t *testing.T) {
	v, _, _, paths := overSetup(t)
	paths["/api/v1/machines/2"] = `{"commands":"ready"}`
	paths["/api/v1/machines/3"] = `{"commands":"disabled"}`
	paths["/api/v1/machines/4"] = `{"commands":"offline"}`
	var incs []*incident
	for _, m := range []int64{2, 3, 4} {
		incs = append(incs, &incident{ID: m, container: &ctr{MachineID: m}})
	}
	can, off := v.commands(context.Background(), incs)
	if len(can) != 1 || !strings.Contains(can[0], "machine 2") {
		t.Errorf("%q", can)
	}
	if !strings.Contains(off, "machine 3,") || !strings.Contains(off, "commands: true") || !strings.Contains(off, "/etc/farranest/agent.yml") {
		t.Errorf("%q", off)
	}
}
