# Host compose: updating third-party apps

Code: `internal/hostcompose`, `internal/updates/compose.go`, `internal/updates/backup.go`, `internal/updates/settle.go`, `internal/agent/snapshot.go`.

The hub never touches the host's disk; it asks the agent with closed commands.
The agent accepts only paths that, after resolving links, stay inside
`compose.roots` of its `agent.yml`; with the list empty (default) it refuses
everything. A linked `compose.yml` works when what it links to is inside a root.
Containers write in those folders, so the file is opened through `os.Root` and
refused if, once open, it is not at the path that was checked (a file or a
folder of the path swapped for a link meanwhile); outside the roots, a missing
path and an existing one get the same answer. `compose.up` runs only `docker compose -p <project>
--project-directory <dir> --env-file <files> -f <files> pull|up -d --no-deps <service>` and, to
revert, `docker image tag <image>@<digest> <image>:<tag>`. Running Docker
needs the `docker` group, which is root-equivalent on that machine.

An app started with `--env-file` says so in its container's
`com.docker.compose.project.environment_file` label. Without those files Compose
would leave its variables empty and still start it, so `hostLocate` puts them in
`HostLocation.EnvFiles`, and every `compose.up` (update, revert, fix) carries
them. If one is outside `compose.roots` or not readable, or the agent does not
announce `compose.env` (an older one would ignore the field), the compose file
counts as one Farranest cannot change: nothing is written and the update says
why. An app without the label is started as always.

`compose.write` writes only if every file still has the sha256 it was read
with, saves the previous content under the agent's state directory and writes
in place (owner, mode and ACL unchanged). `compose.restore` does not overwrite a
file someone changed afterwards. The hub records the edit id before writing, so
a lost answer is followed by a restore.

**A failed update that changed version does not go back by itself unless there
is a data snapshot**: the new version may have migrated its data, and the old
image on migrated data can break the app for good. Without a snapshot it stays
on the new version, alerts with high priority and, with AI on, asks for a
forward fix. It goes back only if `docker compose` never brought the new
version up, or the tag did not change (digest only; without a snapshot, on the data as the new image left them).

**Data snapshot before a version change** (`internal/updates/backup.go`,
`internal/agent/snapshot.go`): for every update through the host's compose
file, a patch or a new digest of the same tag included, because either can
migrate a database, the agent stops the service and what it needs through `depends_on` (never the rest of the project,
never a container that lends its network unless it is the service itself),
copies the folders they mount inside `compose.roots` and their named volumes
as root in a transient unit, and starts again what was running (network
providers first). A container that keeps running may write in those folders
too, so root runs the agent's own `app-data` command (`appdata_linux.go`), not
`cp`: it holds every folder open, reaches each entry from it and never follows
a link, neither to read nor to write. The copy records the real folder that
holds each path and the mount point it is under, and the restore changes
nothing if either is another one now: a copy made while a disk was not mounted
holds the empty folder under it. It also returns the writable mounts it left
out, and no message says that the data are back as they were unless that list
is empty. The hub drops from that list what belongs to the machine's system
(`/etc/localtime`, `/sys`…, `systemMount`). Copies from agents that did not record them
skip that check, but an empty one is not put back over a folder with data. A folder is emptied and filled again, not replaced, because it
may be a mount point; first the restore makes and removes a folder there with
the owner and attributes it will need, so a filesystem that refuses them is
found before anything is deleted. Before stopping anything the agent refuses a copy that would not hold
the data or could not be put back: a path that is itself a link, a folder with
something else mounted inside, a file that is a mount point, a folder root
can't change (read-only, a read-only btrfs subvolume, immutable), or a volume
Docker mounts from elsewhere (NFS), which is empty while its app is stopped. The
restore checks the same again. It also refuses more than 20 GB or when free
space is short. With a snapshot, a failed verification restores the compose
file and the data and brings the previous version back. Without one, a **major
does not start**, also when all its data is outside `compose.roots`, or an older
agent does not say so; only an app without data goes on. Anything smaller goes on, and the step says why there is no
copy. The update agent is told before the update that a copy will be tried,
how it went in the container's last update, and what a failure costs with it
and without it. The snapshot is deleted when
restored, when the 24 h review accepts the update, or when a later update of
the container that has its own succeeds; not if that review found the app
broken or a person undid the update, here or by hand, which leaves the data
migrated. The agent deletes any older than 7 days, once a day.

Before stopping anything the agent writes the container ids to
`<id>.stopped` in the copies folder of its state directory (`internal/agent/snapshot.go`), and deletes the file once they
run again. If it dies in between, its next start stops the orphaned copy, starts
those containers, waiting for Docker as long as it takes, and deletes the half
copy (`StartStopped`). If they do not
start again after a copy, or the agent stops answering during one, the update
ends there with the version unchanged, and alerts: `up --no-deps` would leave
the services it needs stopped.

**Which version ran** (`internal/updates/settle.go`). A snapshot is deleted or
put back only when it is known which version ran; otherwise the run ends as
`revert_failed`, touches nothing else, keeps the snapshot and tells a person.
After a hub restart, or a `docker compose up` that failed or whose answer was
lost, the run waits for the agent and for a container list newer than its answer
(`waitAgent`), up to the deploy timeout, and compares the container with both
versions (`ran`). The old one ran: the snapshot goes and the compose file goes
back. The new one ran: it is a failed update. No new list, or another version:
a person.

If the restart came before the compose file was edited, the run ends as failed
before changing anything. If it came in the middle of the way back, the way back
is finished, and `DataBack` says whether the data already was, so a second
restore does not undo what the old version wrote. If the new version was
deployed more than twice the verification window ago, a failed verification does
not restore: the app stays on the new version and the snapshot is kept, because
the app has been writing since. A hub that is stopping (its context ended)
decides nothing: the next start does.
