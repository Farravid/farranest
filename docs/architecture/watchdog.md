# Watchdog, house review and diagnose

Code: `internal/vigilante`, `internal/housereview`, `internal/diagnose`.

## Watchdog

`internal/vigilante` diagnoses incidents and decides the autopilot's actions on them
(`pilotgate.OnIncident`) while AI is on:

1. On a recent incident (under 15 min, not suppressed) it inserts a pending
   row in `incident_diagnoses` (one per incident). While the row exists, the
   pilot's own rule defers (`Pilot.Defer`).
2. It waits 1 min and diagnoses together all incidents that opened in that
   time, in one call, at most 6 calls per hour.
3. It gathers facts as `agent:watchdog`: each incident with log lines, its
   container or unit and what it depends on, and per kind the extra facts
   (container state and exit code; a job's last runs; a metric's 24 h summary
   and top memory users). For the first three it adds the report of [`diagnose`](#diagnose). Recent diagnoses of the same monitor go along. If the
   same monitor had a real diagnosis under 6 h ago that asked for nothing and
   nothing changed on its machine since, the model is not called and the
   diagnosis is reused.
4. Targets are the incidents' containers or units and their direct
   dependencies, without those that work; it may also run a **remedy** (`remedy-*` manual task of the
   incident's machine), judged by its own run's exit code. The action goes to
   the autopilot as `runbooks.on_alert`, once per incident. `hands.go` adds the other
   three, each only when Farranest's own data allow it: the incident's Proxmox guest, the
   last update of its container (Farranest's own, a patch with its notes judged that moves no data), and its
   monitor's accepted statuses (only the last edit changed them and the app gives an answer
   accepted before).
5. The diagnosis is stored on every incident of the group and shown in the
   API, MCP, escalated notices and the web.
6. If the action fails verification, the pilot undoes it when it can. If the monitor is still
   down (in this incident or in the next one it opened), one follow-up call explains why
   and may ask for one different action, so the watchdog makes at most 2 attempts per incident. The limit of 3
   in `place` also counts what the rule and people tried. `pilotgate.Undid` refuses a change of
   configuration that Farranest put back in that app in the last 7 days.
7. If nothing fixed it, the incident keeps the written case: what it read (Farranest's own
   record), what it ruled out and what it would try, with a button to copy it. Farranest sends it nowhere.
8. A failure of the AI itself (`agentloop.Failure`) does not use up the diagnosis: `Retry` asks again
   after 2, 5, 15, 30 and 60 min while the incident is open (`tries` and `retry_at` in
   `incident_diagnoses`), one call for each group that started together. Meanwhile the pilot's rule acts. When it fails
   twice in a row, `Notify` tells people once that the case is theirs; a model that runs out of tokens
   while still reasoning is not asked a third time. The mark of having told them (`forPerson`) outlives a restart.
   An alert that closed meanwhile is nobody's case, and is asked about again if it reopens. A diagnosis cut by the
   stop of the hub stays `pending`, and `Start` has it asked again.

With AI off, over the hourly cap or on error, the pilot's rule acts as before.
`internal/exam/README.md` explains how to run cases against a real model.

## House review

`internal/housereview` looks once a day (`schedule.Daily`, 02:00 by default) for what is not an incident yet, and only
with a model for the agent `review`:

1. **Checks in code** (`checks.go`, `logs.go`) over what Farranest holds, four machines at a time. Each check returns
   a `reading` for everything it looked at: found, gone, or unknown with its reason. The zero value is unknown, and so is
   an open finding no check answered about (`absent`). `settle` ends only what is gone, and everything unknown goes to
   `Run.Unread`, which the page shows and the model gets. New log errors are lines of the last day whose whole pattern was
   not in the week before; a search cut short that finds nothing is unknown. A disk's pace must hold without its biggest
   rise. `healthcheck.go` leaves out, also of what the model quotes, the 4xx that a container's own healthcheck gets and
   passes with: the path comes from its command, and the times of its last checks must match lines of the log.
2. A finding is **kind + resource + pattern**; the pattern tells apart the errors of one log and is empty for the rest.
   `house_findings` has one open row for each, whatever its text says. It is stored before the model is asked, so nothing
   is lost when the model fails. A log has at most 3 open rows nobody knows about. Ended rows are deleted after 90 days.
3. **The agent judges in parts** of at most 12,000 characters: `tell` or aside, with the reason. A part that fails leaves its
   findings unjudged and the rest go on. What it adds of its own (`also`) needs a quote from a container's log, which
   Farranest looks for again; without it, it is discarded and counted.
4. **One notice** (`review.house`) with what is new. A row is told once, and again only if its level rises. A known row is
   neither told nor sent to the model.
5. Its actions go to the pilot as the watchdog's, with `findingId` instead of `incidentId`: a proposal ends with its
   finding, and the check is that the app's monitor keeps passing. `own.MayStop`, which the MCP tools use too, refuses what
   Farranest runs on.

## Diagnose

`internal/diagnose` answers `GET /diagnose` and the MCP tool `diagnose`, for the
chat, the watchdog and outside agents. It calls no model.

- It reads Farranest's own API through `caller.Doer` **as whoever asks**, so it
  shows nothing that caller could not read route by route. What they may not
  read is said in `unread`.
- The moment of the failure is the incident's start, or when the container
  stopped. Logs are read around it, and the changes before it.
- It carries up to three notes of `internal/memory`: two of the monitor and one of another
  with the same symptom, with their date and marked as notes, not orders.
- The list of containers can be a minute old, so when something fails the state
  of what it depends on is read again from its machine.
- It never says what it did not check. What could not be read, a stretch of the
  log included, goes in `unread` with its reason, so an empty `abnormal` with
  something in `unread` does not mean healthy. Without a known moment of the
  failure, nothing is called "before" it.
- `match` in `collect.go` says which container and monitor go together, both
  ways: its own monitor, then the same service, then one that depends on it. Of
  several that match as much, `watched` takes the one that is wrong, and `about`
  names the others.
- Every container, the subject or not, goes through `signs` in `signs.go`, which
  says what is wrong with it. `suspect` then decides if that goes in `abnormal`,
  by what it has to do with the subject and how close to the failure it was.
- `story` reads Docker's events once, in order, and gives each death its reason:
  someone asked for it, the kernel killed it for lack of memory, or it died on
  its own. A request or an `oom` explains one death at most. What explains none
  is told as a fact with its time, without calling it a cause.
- `bad` is the only way into `abnormal`. In the diagnosis of an incident that is
  over, it marks what is so today.
- `day` in `day.go` runs only when the subject works. It groups the errors and
  warnings of the last 24 h of its log by what they say, without dates and
  numbers, and tells five at most in `errorsLast24h`, never in `abnormal`: they
  are for the person to know. The machine does the search, one for `err` and one
  for `warn`, so a log that writes a lot is not sent whole. The limits are those
  of any log search, 50,000 lines read and 2,000 sent, and the report says when
  one was reached.
- `sameProject` is apart from `dependsOn`: sharing a compose project is not
  depending on each other.
- Docker keeps 256 events of the whole machine. The agent sends the time of the
  oldest one (`eventsSince`), and the report says from when it knows them. With
  an older agent it says that it does not know.
- Limits: 10 s per read and 25 s in all; 12 reads at once, 2 per machine, for
  all the diagnoses together, and 2 diagnoses at once per caller. The state and
  the log of the subject are read first. A machine that is offline is not asked.
- A report fits in 6,000 characters. Each line has a priority: what is healthy
  is dropped first and what is abnormal last. It keeps at most 12 abnormal
  lines, those of the subject first, and counts in `omitted` all it dropped.
- Every text goes through `internal/redact` again and is marked untrusted, in
  `_meta.untrusted` for MCP and with `llm.Wrap` for the watchdog.

`TestDiagnose` in `internal/bench` breaks each homelab of the bench and checks
that the report has the proof of the cause where it belongs, and that a healthy
one gives nothing abnormal.
