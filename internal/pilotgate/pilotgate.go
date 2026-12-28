// Package pilotgate is the contract between the autopilot (internal/pilot)
// and the flows that already act on their own (incorporating detected
// services, patch updates). Before acting, a flow asks the gate; the pilot
// applies the policy, the pause switch and the hourly limit (ARCHITECTURE.md,
// phase 8, the autopilot).
package pilotgate

import (
	"context"
	"encoding/json"
	"errors"
)

// ErrSkipped, wrapped in the error given to Done, says the action ended
// without changing anything and without anything being wrong (an update whose
// tag moved to another image): the pilot records it as skipped, with no
// failure notice, and it doesn't count towards the hourly limit.
var ErrSkipped = errors.New("not applied")

// Action ids: one policy each.
const (
	ServicesAccept   = "services.accept"   // add detected services with their checks
	ServicesClassify = "services.classify" // icon and group
	DevicesName      = "devices.name"      // name LAN devices from mDNS/NetBIOS/DNS and vendor
	ThresholdsTune   = "thresholds.tune"   // relax thresholds and retries that give false alarms
	UpdatesPatch     = "updates.patch"     // patch and digest updates, with revert
	RunbooksOnAlert  = "runbooks.on_alert" // run the container's/unit's runbook when an alert opens
	GuestsStart      = "guests.start"      // start a stopped Proxmox guest that must always run
	UpdatesRevert    = "updates.revert"    // go back from an update that broke the app
	MonitorsFix      = "monitors.fix"      // accept the answer a healthy app gives now
	ConfigEdit       = "config.edit"       // change a file of the app that fails, always with a person's approval
	CommandRun       = "command.run"       // run a command on the machine that fails, always with a person's approval
	MonitorsArchive  = "monitors.archive"  // archive (never delete) checks of services that are gone
)

// OnIncident: the watchdog's hands. They act on an incident, need Farranest to be
// allowed to change things, and end verified by the incident's own monitor.
func OnIncident(action string) bool {
	switch action {
	case RunbooksOnAlert, GuestsStart, UpdatesRevert, MonitorsFix, ConfigEdit, CommandRun:
		return true
	}
	return false
}

// AlwaysAsks are the actions that wait for a person whatever their policy says.
func AlwaysAsks(action string) bool { return action == ConfigEdit || action == CommandRun }

type Mode string

const (
	Auto  Mode = "auto"
	Ask   Mode = "ask"
	Never Mode = "never"
)

// Request is an action a flow wants to take on its own.
type Request struct {
	Action string `json:"action"`
	Target string `json:"target"` // "discovered:12", "update:1:sonarr", "monitor:40"…
	Title  string `json:"title"`  // what will happen, in plain words
	Reason string `json:"reason"` // why: the rule or the AI's reasoning
	// Detail is what the person who decides has to see, as lines of text.
	Detail string `json:"detail,omitempty"`
	Source string `json:"source"` // rule | ai | agent:<id>
	// Params let the pilot apply it later when a person approves (Ask).
	Params json.RawMessage `json:"params,omitempty"`
	// Escalate: the caller won't ask again (an agent's diagnosis runs once).
	// Where the pilot would not act on its own and would leave it for later
	// or for good (its hourly backstop, the action already tried on that
	// target, the agent's brake after failing in a row), the action waits
	// for a person instead. A person's "no" (rejected or undone before) is
	// still Never.
	Escalate bool `json:"escalate,omitempty"`
}

// Decision: Auto → the caller acts now and reports with Done. Ask → the
// pilot has queued an approval and will apply Params itself if a person
// approves; the caller must not act. Never → the caller leaves it for a
// person to do by hand.
type Decision struct {
	Mode Mode   `json:"mode"`
	ID   int64  `json:"id"`   // the pilot's action id (0 for Never)
	Note string `json:"note"` // why it isn't Auto: "pilot paused", "limit of 10 actions per hour"…
}

// Holder is a Gate that can still stop an Auto action between its decision and
// its first change: the pilot was paused meanwhile, and it waits for a person.
type Holder interface {
	Held(ctx context.Context, id int64) bool
}

type Gate interface {
	Decide(ctx context.Context, r Request) Decision
	// Done reports how an Auto action ended (err nil: applied and verified).
	Done(ctx context.Context, id int64, err error)
}
