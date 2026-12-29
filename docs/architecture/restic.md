# restic repositories and backup plans

Code: `internal/fleet/plans.go`, `internal/fleet/copies.go`.

Farranest reads restic repositories through the agent of the machine that
holds the password: snapshots, size and compression, "Doctor" (`unlock` of
stale locks and `restic check`), browsing and restoring. Farranest stores only
how to open the repository (URL, password file path, `-o` options from a closed
list, a lock); **the password never leaves the machine**. restic runs as root in
a transient unit with root's cache and rclone config; read-only operations use
`--no-lock`. Restores always go to a new folder under `/var/restores`, never
over the originals. The hub caches the last reading and refreshes it daily,
never between 02:00 and 07:00. An agent sends at most `agentproto.ResticLsMax`
entries of a folder, as a plain list; the hub marks one that long as
`truncated`, so an older agent needs no change.

`restic.init` creates a repository only when `restic cat config` exits with 10
(no repository). 0 or 12 (another password) mean there is one, and any other
status creates nothing. It needs restic 0.17: older versions exit with 1 for
everything, and their `init` writes over a repository that lost its config
file. rclone before 1.68 reports every failed read as "not found", which gives a
false 10; restic's `init` covers it, because it lists the keys first and stops
if there are any or if the list fails. The hub adds the repository only after
the agent has created it and opened it again. It refuses a URL it already has
(on that machine, or from any machine over SFTP) before asking the agent. If the
agent disconnects or times out, the error and the audit say that the repository
may have been created.

A backup can be defined by a **plan** (`agentproto.BackupPlan`: what to copy
and exclude, SQLite databases in use, files that must be present, repository
and tag, retention, which day to read all data, a lock to wait for). The hub
writes the script from the plan (`fleet.PlanScript`); the agent treats it as
any task. One engine for all: wait for locks, back up SQLite with its backup API
and `integrity_check`, stop if the repository cannot be opened, `backup --tag`, verify the required
files are in the new snapshot, `forget --prune`, `check` (with `--read-data`
on the chosen day). A repository used by plans cannot be removed.

A plan never runs `restic init`: it cannot tell a missing repository from an
unmounted disk or a failed read. Scripts saved before that rule still had it, and
the agents run the saved script, so `dropPlanInit` rewrites them when the hub
starts. No edit is lost: a task with a plan always has the script written from it.
What a person wrote, their own script or the plan's `before`, stays; if it has the
pattern, the task gets `Task.createsRepo` and a warning in the UI.

A plan can save to **several repositories** (`copyTo`, `internal/fleet/copies.go`).
Each extra one is a task of its own on the agent, `copy-<repo>-<hash of the
plan's name>`, with a manual trigger; the hub derives it from the plan and never
stores it as a task. The backup starts them once it has ended well (after its check,
unless a copy in progress put that off), without waiting, so
a copy can neither fail nor delay the backup that started it. A copy never runs
`restic init`, reads the plan's repository with `--no-lock`, and refuses two
paths to the same repository (same id). `restic copy` exits with 0 even when it
finds nothing to copy, so the script looks for the source's newest snapshot in
the destination. It runs `check` before `forget`: a damaged repository keeps
its older snapshots. Two plans of a machine cannot share a tag in a repository
that gets copies, because each would apply its retention to the other's.

restic's `check`, `forget` and `prune` need a repository without other locks, and
0.14 cannot wait for one, so `/run/lock/farranest-repo-<id>.lock` orders what
writes to a repository that gets copies. `restic copy` and the `backup` of a plan
that saves there hold it shared; the maintenance of both takes it exclusive. A
plan waits 30 min for that and otherwise leaves its maintenance for the next run
without failing. A copy takes the repository's own lock only for its maintenance,
and both locks at once or neither: a plan holds its lock while it waits for the
shared one, so waiting with one in hand would deadlock. It never takes the lock
of the plan's repository. Both scripts run `restic unlock` before they write and
before their maintenance, because a killed restic leaves a lock that `check`
stops at; `unlock` keeps those of live processes.
Agents run the saved script, so saving a plan with copies writes again the plans
of that machine that share a repository or a lock with them (`syncCopyLocks`).

The script prints the date of the snapshot it has seen in the destination
(`agentproto.CopiedLine`), and the agent reports it as `JobRun.Copied`. The hub
compares it with the plan's runs; the copy's own times prove nothing, because it
can start before a backup ends and take the previous one. The monitor of a copy
fails when its run fails and also when the newest good backup has not arrived two
hours after it ended (`copyObservation`). A good copy without that date, from an
older agent, is degraded, never up.
