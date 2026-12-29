# Backup jobs, system updates and tasks

Code: `internal/agent/jobs.go`, `internal/agent/tasks.go`, `internal/fleet/jobs.go`, `internal/fleet/tasks.go`, `internal/fleet/updreview.go`.

## What the agent reads

Every 5 min (`jobs` message), with no new privileges:

| Source | A job is | Runs |
|---|---|---|
| systemd timers | a `.timer` whose service names or describes backup tools (restic, borg, vzdump, kopia, rclone…) or system updates; `jobs.backup`, `jobs.update`, `jobs.ignore` in `agent.yml` adjust it | journal of the last 90 days grouped by `INVOCATION_ID` |
| Proxmox VE | `vzdump:<vmid>` from `/etc/pve/jobs.cfg` | the PVE task log |
| Proxmox Backup Server | garbage collection, prune and verify jobs per datastore | the PBS task log |

restic summaries are parsed from the run's own output; the failure reason is the
systemd result plus the last line that looks like an error (untrusted data).
PBS datastores report usage, last GC and backup groups.

Packages (`packages` message, hourly and when dpkg changes): `apt-get -s
dist-upgrade` without root (pending, security origin), running versus newest
kernel and `/run/reboot-required`, and apt history.

Farranest **reads** backups and system updates; the machine's own timers and
scripts decide what they do. Changing backup scripts to report to Farranest
would make them depend on it, and the journal already records every run.

## Monitors for jobs

One `job` monitor per job (system, child of its machine, every 5 min):
**down** if the last finished run failed or none started within its period
plus a margin (`max(period/2, 2 h)`, the period being the median between
recent starts: a backup that never starts is what OK/fail notifications cannot
show); **degraded** with warnings, running more than three times the usual or,
for a backup, a run under 10 % of the usual duration; inconclusive while the
machine is silent. The time a job was switched off does not count as late. The
hub adds the reported runs to the ones it knows, because a journal may only go
back a few days. Jobs that run more often than every 30 min go down only after 3
failures in a row. A Proxmox or PBS job may come without its schedule; its
runs about two hours or less apart then count as one, unless they went on for
a day, so that a backup started by hand several times does not set the period.
The autopilot never relaxes these or restarts anything for them.

**System update reviewer** (`fleet` review loop, every 5 min): before each
`update` job runs (about 3 h ahead, with pending packages and the sensitive
ones marked) and 30 min after each run ends (what apt installed and which
monitors fell from its start until then),
the updates agent gives a verdict (`ok`, `review`, `problem`); without AI,
equivalent rules. A job that runs more often than every 6 h gets no review
before. A run that finished well without a message, with no package changed,
no apt error and no monitor fallen, is `ok` without asking and is left out of
the audit log.
A verdict other than `ok` degrades the job's monitor. The reviewer never acts.

## Tasks

Farranest-managed tasks are bash scripts systemd runs as root on a schedule.
With `tasks.enabled` in `agent.yml` (`install.sh --tasks`), `tasks.apply` makes
the machine have exactly the set the hub sends: the agent validates each
definition, writes `/etc/farranest/tasks/<name>.sh`, a JSON definition and
units `farranest-task-<name>.service` plus a `.timer` or `.path`, links them
over D-Bus and removes `farranest-task-*` units no longer in the set.
Farranest has no scheduler of its own.

| Schedule | Unit |
|---|---|
| systemd calendar | `.timer` with `OnCalendar` |
| `every <duration>` / `after <duration>` | `.timer` with `OnUnitActiveSec` / `OnUnitInactiveSec` |
| `boot` | the service with `WantedBy=multi-user.target`, enabled but not started (a boot timer started after boot would fire at once) |
| `path <dir>` | `.path` with `DirectoryNotEmpty` |
| `manual` | only the service |

`requires` is written as `After=` + `Wants=`, not `Requires=`, so restarting a
required unit (e.g. Docker upgraded by apt) does not kill the task mid-dpkg.
`requiresMounts` becomes `RequiresMountsFor=`. The hub refuses new schedule
kinds on agents that did not announce `tasks.triggers`.

**Trust**: polkit's `manage-unit-files` covers all units, so with
`tasks.enabled` the `units.restartable` and `jobs.runnable` lists stop
limiting. **Whoever controls Farranest is root on machines with
`tasks.enabled`.** It needs `polkitd`.

Hand-made timers, `.path` units and boot oneshots under `/etc/systemd/system`
show as jobs with their runs and monitor. A oneshot's run ends when systemd logs
that it finished, because with `RemainAfterExit=yes` it stays active. `tasks.inspect` turns one into a
proposed task (schedule, timeout, dependencies, mounts, script from
`ExecStart`); saving it with `replaces` stops the old unit in the same step.

Every save is a version (`task_versions`) that can be restored. Two saves
that overlap on the hub give one `409 task_changed` instead of a version
whose history says something else (the client doesn't send the version it
edited, so a save made over an older read still wins).
With an API key, creating and changing tasks is direct (every version is
restorable); deleting a task, or a backup plan whose `forget` could delete
snapshots (`planLosesBackups`), waits for a person, who sees the script diff.
A deleted task keeps its versions in its audit entry, and «Undo» there brings
it back to the hub and the agent. The hub sends a machine its task set one
sync at a time; a sync that never reached the agent (not connected, timeout)
is not a refusal, so the next jobs report sends it again.
