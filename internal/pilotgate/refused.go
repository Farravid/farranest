package pilotgate

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// UndoneByPilot is the note of an action the pilot undid by itself because its
// verification failed, which is not a person's no.
const UndoneByPilot = "Undone by the pilot, because the verification failed"

// Step is a change of version, From → To, as "tag@digest".
type Step struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// change is what of an action's params says which change it is.
type change struct {
	IncidentID  int64  `json:"incidentId"`
	FindingID   int64  `json:"findingId"`
	MonitorID   int64  `json:"monitorId"`
	ContainerID string `json:"containerId"`
	MachineID   int64  `json:"machineId"`
	Unit        string `json:"unit"`
	TaskID      int64  `json:"taskId"`
	Guest       string `json:"guest"`
	RunID       int64  `json:"runId"`
	Back        *Step  `json:"back"`
	Fix         *struct {
		Target string `json:"target"`
		Step
	} `json:"fix"`
	Edit *struct {
		Path string `json:"path"`
		Old  string `json:"old"`
		New  string `json:"new"`
	} `json:"edit"`
	Command string `json:"command"`
}

// Refused says whether a person already said no to the change r asks for on
// what it touches, in this incident or finding or in any other: they rejected it or undid
// it. A correction or a way back that stayed done and is wanted again was put
// back by hand, which is the same no; an edit always asks, so for it only what
// they said counts. Restarting, starting and running a remedy leave nothing
// changed, so a no to them is for their incident
// or finding only.
func Refused(ctx context.Context, db *sql.DB, r Request) bool {
	var want change
	if !OnIncident(r.Action) || json.Unmarshal(r.Params, &want) != nil {
		return false
	}
	rows, err := db.QueryContext(ctx, `SELECT state, params FROM pilot_actions WHERE action=? AND json_valid(params)
		AND (state IN ('done','rejected') OR state='undone' AND coalesce(note,'')<>?)`, r.Action, UndoneByPilot)
	if err != nil {
		return true // not known: better not to act
	}
	defer rows.Close()
	for rows.Next() {
		var state, params string
		var was change
		if rows.Scan(&state, &params) != nil || json.Unmarshal([]byte(params), &was) != nil {
			continue
		}
		switch r.Action {
		case MonitorsFix:
			if want.Fix != nil && was.Fix != nil && was.MonitorID == want.MonitorID && *was.Fix == *want.Fix {
				return true
			}
		case UpdatesRevert:
			if was.ContainerID == want.ContainerID && (was.RunID == want.RunID || was.Back != nil && want.Back != nil && *was.Back == *want.Back) {
				return true
			}
		case ConfigEdit:
			if state != "done" && want.Edit != nil && was.Edit != nil && was.ContainerID == want.ContainerID && *was.Edit == *want.Edit {
				return true
			}
		case CommandRun:
			if state != "done" && want.Command != "" && was.MachineID == want.MachineID && was.Command == want.Command {
				return true
			}
		default:
			if state != "done" && was.IncidentID == want.IncidentID && was.FindingID == want.FindingID && was.ContainerID == want.ContainerID && was.MachineID == want.MachineID &&
				was.Unit == want.Unit && was.TaskID == want.TaskID && was.Guest == want.Guest {
				return true
			}
		}
	}
	return rows.Err() != nil
}

// undidFor is how long a change of configuration that did not work is not
// made again.
const undidFor = 7 * 24 * time.Hour

// Undid says whether r is a change of configuration that Farranest already made
// in that app, in any incident, and put back in the last week because the app
// did not work with it.
func Undid(ctx context.Context, db *sql.DB, r Request, now time.Time) bool {
	var want change
	if r.Action != ConfigEdit || json.Unmarshal(r.Params, &want) != nil || want.Edit == nil {
		return false
	}
	// A failed one was put back at once, by the check that follows the change:
	// its result says so (internal/appedit).
	var n int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM pilot_actions WHERE action=? AND json_valid(params)
		AND params->>'$.containerId'=? AND params->>'$.edit.path'=? AND params->>'$.edit.old'=? AND params->>'$.edit.new'=?
		AND (state='undone' AND note=? OR state='failed' AND instr(result,'The file is back as it was'))
		AND coalesce(verified_at,applied_at,created_at)>?`,
		ConfigEdit, want.ContainerID, want.Edit.Path, want.Edit.Old, want.Edit.New, UndoneByPilot, now.Add(-undidFor).UnixMilli()).Scan(&n)
	return n > 0 || err != nil // not known: better not to act
}
