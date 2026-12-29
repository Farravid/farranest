# Autopilot

Code: `internal/pilot`, `internal/pilotgate`, `internal/handsoff`, `internal/own`, `internal/review`.

Farranest maintains itself; the person gets a digest and approves the
irreversible. `internal/pilot`, with the shared gate in `internal/pilotgate`.

Each action has a mode: `auto` (do it and log it), `ask` (propose it as an
approval) or `never`. A new install starts **paused with every action on
`ask`**: Farranest changes nothing alone until a person turns it on.

| Action | Does | Undo |
|---|---|---|
| `services.accept` | incorporate detected services with sensible checks | remove service and monitors |
| `services.classify` | set icon and group where missing | restore previous |
| `devices.name` | name devices from mDNS/NetBIOS/DNS and vendor | clear the name |
| `thresholds.tune` | relax thresholds and retries that gave false alarms | restore; undone if it happens again in 24 h |
| `updates.patch` | patch and digest updates with the update pipeline | the update's own revert |
| `runbooks.on_alert` | restart the container (with those using its network) or unit when an alert opens | restarting is reversible |
| `guests.start` | start a stopped Proxmox guest that must always run (only the watchdog asks for it) | no |
| `updates.revert` | go back from the update that broke the app (only the watchdog) | no; the run restores the container if going back fails |
| `monitors.fix` | accept the login the app answers (only the watchdog) | restore the statuses; automatic if it does not pass |
| `config.edit` | change a file of the container that fails (`internal/appedit`), prepared by the vigilante; `Locked`, a person always approves it | put back through the audit log, by the pilot too; a pull request is not |
| `command.run` | run a command on the machine that fails, proposed by the vigilante or the house review; `Locked`, a person always approves it | none |
| `monitors.archive` | archive services and checks of what no longer exists (a removed container or a vanished proxy route, after 2 min, `GoneAfter`); a container whose service is still in its compose file is stopped, not gone, and stays. What the pilot archived is deleted after 30 days (`ArchivedKeep`; what a person archived, or nobody knows who, stays, and so does a service holding an active check or one someone else archived), only with this action on `auto` and the pilot running, at most 10 per hour apart from the main cap | unarchive; also automatic if it returns |

The actions on an incident (`pilotgate.OnIncident`) are verified by `holds` (`hands.go`): it runs the
incident's monitor and asks for 3 checks in a row passed over 2 min at least, with the
incident closed. The app has 5 min to answer and 15 to keep answering,
counted from when Farranest can see it (`watched`): not while the hub was off or without network, in a maintenance
window, or while the monitor it depends on was down. Two incidents never have an
action running on the same resource, and the pause also stops an action between its decision and its
application (it becomes a proposal).

An action on an incident lives as long as it (`life.go`): `ready` looks once more before applying, whoever
decided. With the incident closed it ends as `skipped`; inside a maintenance window an automatic one goes
back to `awaiting` and `resume` takes it up at the end, if `weighLocked`, the checks of `Decide`, still lets it act
alone. `settle` drops the proposals of closed incidents, at start too; one that several incidents cite passes to the
next one still open. `Vigilante.sweep` runs every 30 seconds: an open incident it took always has a diagnosis under way
or with a retry, a live action, or an end written for it, and is asked again three times at most. `pilotgate.Refused` keeps what a person undid or rejected from being offered or
applied again: within the incident for a restart or a start, for that same change in any incident for
`updates.revert`, `monitors.fix` and `config.edit`.

Limits a person sets and the AI cannot change: nothing destructive or leaving
home exists as a pilot action (the one deletion is the 30-day purge of its own
archives, above); `maxPerHour` (default 10), after which the
pilot stops, alerts once and resumes the next hour (proposals are not piled
up); a global pause; `farranest.pilot=off` on a container; pilot settings are
person-only from the web.

**Loop**: observe (hub events, a pass every 10 min, and one at the inventory
agent's time when it works once a day) → propose (deterministic
rules; the AI only suggests names, icons, groups and the reasoning text, and
only if its server is local unless `allowExternalAI`) → apply if policy, pause
and cap allow (always through `caller.Doer` as system) → verify (pending
verifications live in the table and survive restarts) → log with the reasoning
→ undo and alert if verification fails. Policy, pause and cap are applied in
one place, `pilot.Decide`; flows that already acted alone (accepting services,
patch updates) ask through `pilotgate.Gate`. What a person rejected or undid is
not proposed again for the same target. An action from an AI agent that would
be deferred (cap, already tried, brake) waits for a person instead, and a
notice leads to it.

**Prepared approvals** (`internal/pilot/seen.go`): a proposal records what its
resource was like (`pilot_actions.seen`: image, state and start of a container;
state of a unit or a guest; version of a task). Approving reads it again: if it
changed, the action ends as `skipped` with `ErrChanged` and nothing is applied;
if it can't be read, the proposal stays `awaiting`. A container that keeps
restarting by itself has not changed. `monitors.fix` and `updates.revert`
compare for themselves when they apply.

**Hands off** (`internal/handsoff`, table `hands_off`): a person marks a
service, container, machine or monitor. `Touches` says what a request acts on
and `Marks.Touched` follows it to everything that change reaches (the containers
that need this one, those of a machine, the guests of a node). Three places ask
it: the route wrapper in `httpapi` (keys, agents, the assistant without a card),
`Judge` in `internal/mcp/class.go` (the card of the chat) and the pilot's gate
(`Pilot.weighLocked`: pilot, watchdog, automatic updates). A mutating route it
does not know touches every mark, so a new one asks until somebody maps it, and
`cmd/farranest/coverage_test.go` walks the route table and the tool catalog. A
unit, task, job or backup repository counts as its whole machine.

**Digest**: daily (default 08:00) and weekly by ntfy and webhook
(`pilot.digest`): homelab changes, what the pilot did, what awaits approval,
incidents. Nothing new, nothing sent. Translated with the Settings language.
