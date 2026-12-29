package pilotgate_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/store"
)

// A person's no lasts beyond the incident for what changes something, and is
// about that same change of that same thing.
func TestRefused(t *testing.T) {
	const fix = `{"incidentId":1,"monitorId":5,"fix":{"target":"x","from":"200","to":"200,401"}}`
	const back = `{"incidentId":1,"monitorId":5,"containerId":"1:app","runId":7,"back":{"from":"1.4.3@b","to":"1.4.2@a"}}`
	const edit = `{"incidentId":1,"monitorId":5,"containerId":"1:app","edit":{"path":"/srv/app/.env","old":"A=1","new":"A=2"}}`
	const restart = `{"incidentId":1,"monitorId":5,"containerId":"1:app","runbookId":"restart","target":"1:app"}`
	const guest = `{"incidentId":1,"monitorId":5,"guest":"qemu/101"}`
	const command = `{"incidentId":1,"monitorId":5,"machineId":2,"command":"systemctl reset-failed web"}`
	for _, c := range []struct {
		name, action, was, state, note, want string
		refused                              bool
	}{
		{"undone by a person", pilotgate.MonitorsFix, fix, "undone", "Undone by alex", `{"incidentId":9,"monitorId":5,"fix":{"target":"x","from":"200","to":"200,401"}}`, true},
		{"rejected", pilotgate.MonitorsFix, fix, "rejected", "", `{"incidentId":9,"monitorId":5,"fix":{"target":"x","from":"200","to":"200,401"}}`, true},
		{"put back by hand", pilotgate.MonitorsFix, fix, "done", "", `{"incidentId":9,"monitorId":5,"fix":{"target":"x","from":"200","to":"200,401"}}`, true},
		{"undone by the pilot", pilotgate.MonitorsFix, fix, "undone", pilotgate.UndoneByPilot, `{"incidentId":9,"monitorId":5,"fix":{"target":"x","from":"200","to":"200,401"}}`, false},
		{"nobody answered", pilotgate.MonitorsFix, fix, "skipped", "", `{"incidentId":9,"monitorId":5,"fix":{"target":"x","from":"200","to":"200,401"}}`, false},
		{"another change", pilotgate.MonitorsFix, fix, "undone", "Undone by alex", `{"incidentId":9,"monitorId":5,"fix":{"target":"x","from":"200","to":"200,204"}}`, false},
		{"another monitor", pilotgate.MonitorsFix, fix, "undone", "Undone by alex", `{"incidentId":9,"monitorId":6,"fix":{"target":"x","from":"200","to":"200,401"}}`, false},
		{"another address", pilotgate.MonitorsFix, fix, "undone", "Undone by alex", `{"incidentId":9,"monitorId":5,"fix":{"target":"y","from":"200","to":"200,401"}}`, false},
		{"the same update", pilotgate.UpdatesRevert, back, "rejected", "", `{"incidentId":9,"containerId":"1:app","runId":7}`, true},
		{"the same jump again", pilotgate.UpdatesRevert, back, "done", "", `{"incidentId":9,"containerId":"1:app","runId":12,"back":{"from":"1.4.3@b","to":"1.4.2@a"}}`, true},
		{"a later update", pilotgate.UpdatesRevert, back, "rejected", "", `{"incidentId":9,"containerId":"1:app","runId":12,"back":{"from":"1.4.4@c","to":"1.4.3@b"}}`, false},
		{"the same edit", pilotgate.ConfigEdit, edit, "rejected", "", `{"incidentId":9,"containerId":"1:app","edit":{"path":"/srv/app/.env","old":"A=1","new":"A=2"}}`, true},
		{"an edit that worked", pilotgate.ConfigEdit, edit, "done", "", `{"incidentId":9,"containerId":"1:app","edit":{"path":"/srv/app/.env","old":"A=1","new":"A=2"}}`, false},
		{"another edit", pilotgate.ConfigEdit, edit, "rejected", "", `{"incidentId":9,"containerId":"1:app","edit":{"path":"/srv/app/.env","old":"A=1","new":"A=3"}}`, false},
		{"a restart in its incident", pilotgate.RunbooksOnAlert, restart, "rejected", "", restart, true},
		{"a restart in another", pilotgate.RunbooksOnAlert, restart, "rejected", "", `{"incidentId":9,"containerId":"1:app"}`, false},
		{"a restart that worked", pilotgate.RunbooksOnAlert, restart, "done", "", restart, false},
		{"a start in its incident", pilotgate.GuestsStart, guest, "rejected", "", guest, true},
		{"the same command", pilotgate.CommandRun, command, "rejected", "", `{"incidentId":9,"monitorId":5,"machineId":2,"command":"systemctl reset-failed web"}`, true},
		{"that command elsewhere", pilotgate.CommandRun, command, "rejected", "", `{"incidentId":9,"monitorId":5,"machineId":3,"command":"systemctl reset-failed web"}`, false},
		{"another command", pilotgate.CommandRun, command, "rejected", "", `{"incidentId":9,"monitorId":5,"machineId":2,"command":"id"}`, false},
		{"a command that worked", pilotgate.CommandRun, command, "done", "", command, false},
		{"a start in another", pilotgate.GuestsStart, guest, "rejected", "", `{"incidentId":9,"guest":"qemu/101"}`, false},
	} {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.DB.Exec(`INSERT INTO pilot_actions(action,target,title,source,mode,state,note,params,created_at) VALUES(?,'incident:1','x','agent:watchdog','ask',?,?,?,0)`, c.action, c.state, c.note, c.was); err != nil {
			t.Fatal(err)
		}
		if got := pilotgate.Refused(context.Background(), st.DB, pilotgate.Request{Action: c.action, Params: json.RawMessage(c.want)}); got != c.refused {
			t.Errorf("%s: %v", c.name, got)
		}
		st.Close()
	}
}

func TestUndid(t *testing.T) {
	const edit = `{"incidentId":1,"containerId":"1:app","edit":{"path":"/srv/app/.env","old":"A=1","new":"A=2"}}`
	const again = `{"incidentId":9,"containerId":"1:app","edit":{"path":"/srv/app/.env","old":"A=1","new":"A=2","version":"x"}}`
	const back = "the API answered 409: exit code 1. The file is back as it was and the app runs with it"
	now := time.Now()
	for _, c := range []struct {
		name, action, state, note, result, want string
		ago                                     time.Duration
		undid                                   bool
	}{
		{"undone after the later check", pilotgate.ConfigEdit, "undone", pilotgate.UndoneByPilot, "", again, 6 * 24 * time.Hour, true},
		{"put back at once", pilotgate.ConfigEdit, "failed", "", back, again, time.Hour, true},
		{"more than a week ago", pilotgate.ConfigEdit, "undone", pilotgate.UndoneByPilot, "", again, 8 * 24 * time.Hour, false},
		{"never made", pilotgate.ConfigEdit, "failed", "", "the API answered 409: another change is under way", again, time.Hour, false},
		{"another value", pilotgate.ConfigEdit, "undone", pilotgate.UndoneByPilot, "", `{"containerId":"1:app","edit":{"path":"/srv/app/.env","old":"A=1","new":"A=3"}}`, time.Hour, false},
		{"another app", pilotgate.ConfigEdit, "undone", pilotgate.UndoneByPilot, "", `{"containerId":"1:db","edit":{"path":"/srv/app/.env","old":"A=1","new":"A=2"}}`, time.Hour, false},
		{"a restart", pilotgate.RunbooksOnAlert, "failed", "", back, again, time.Hour, false},
	} {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.DB.Exec(`INSERT INTO pilot_actions(action,target,title,source,mode,state,note,result,params,created_at,verified_at) VALUES(?,'incident:1','x','agent:watchdog','ask',?,?,?,?,0,?)`,
			c.action, c.state, c.note, c.result, edit, now.Add(-c.ago).UnixMilli()); err != nil {
			t.Fatal(err)
		}
		if got := pilotgate.Undid(context.Background(), st.DB, pilotgate.Request{Action: c.action, Params: json.RawMessage(c.want)}, now); got != c.undid {
			t.Errorf("%s: %v", c.name, got)
		}
		st.Close()
	}
}
