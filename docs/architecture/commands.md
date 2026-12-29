# Commands a person approves

Code: `internal/fleet/command.go`, `internal/agent/command.go`, `internal/pilot/command.go`.

`run_command` runs a command line, as root, on a Linux machine whose owner set
`allow.commands`. Every run needs the approval of a person, with no exception for
commands that look harmless.

1. **Card.** `POST /machines/{id}/command/preview` checks the text
   (`agentproto.CheckCommand`: length, control characters, something that looks like a
   secret), that the machine allows it, and returns what the card shows: the text with its invisible
   and direction characters written out, the machine (its name, the hostname it reports and
   the start of its fingerprint), the user, the hands-off marks of
   the machine, and `CommandDigest`, a SHA-256 of the machine's fingerprint and the command. `seen`
   is another SHA-256, of the name, the hostname and the marks. The
   card keeps what the agent said (`why`, without secrets or hidden characters) apart from this.
2. **Approval.** `POST /machines/{id}/command` does not trust its caller: it looks in the
   database for a chat card that this same person confirmed in the last 15 minutes, with
   the same machine, command, digest and `seen`. If the machine no longer gives that `seen`, the
   answer is `machine_changed` and it takes a new card. An API key, an agent, the assistant by itself and a direct
   request from the web have none, so they get `approval_required`. The table `commands` has one row
   per approval (`UNIQUE`), so a second use fails, and allows one running command per
   machine.

   With nobody there, the watchdog or the house review leaves it as a `command.run` action of the pilot
   (`internal/pilot/command.go`), `Locked` to *ask*, with the command only in its params. When a person approves it, the pilot
   calls the same endpoint with the header `X-Farranest-Pilot-Action`. The endpoint believes only the database
   (`approvedProposal`): that action in state `applying`, decided by a person in the last 15 minutes, with
   the same machine, command, digest and `seen`. The proposal ends with its incident or finding, or when `seen`
   changes; with the permission off it goes on waiting (`not_now`). Afterwards the pilot checks the problem, not
   the exit code. There is no undo, and `internal/memory` does not keep a command as a fix to repeat.
3. **The agent decides again** (`internal/agent/command.go`): its own `allow.commands`, its own
   fingerprint, the digest, the expiry, and that the identifier was not used before. It writes the
   identifier to disk before running, so a restart does not make it valid again; if it cannot write, nothing runs.
4. **Run** (`command_linux.go`). A transient systemd unit started over D-Bus, `/bin/sh -c`, with
   5 minutes. Stopping it, or the end of its time, stops its whole cgroup. Without systemd, in a
   container as root, its own process group, which a process started with `setsid` leaves. When it is not
   sure whether the unit started, the result is unknown, never "it did not run". The output is cut to 64 KiB, start and end, and
   goes through `internal/redact` before it leaves the machine.
5. **End.** Audit entries `command.run`, `command.ended` and `command.stop`, which the card's
   **Stop** button sends. The table `commands` does not keep the output. If the
   connection is lost, the result is unknown and nothing is retried.
