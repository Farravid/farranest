# Changing an app's files

Code: `internal/appedit`, `internal/maskedit`, `internal/agent/edit.go`.

`edit_app_config` changes a compose file, an `.env` or a configuration file of a
container's app. The hub sends the container, the path, the old text and the new one;
the agent does everything that needs the real file (`internal/agent/edit.go`) and the
hub keeps where each change stands (`internal/appedit`, table `app_edits`).

1. **Work out** (`edit.preview`). The agent finds the app's files from Docker's own answer,
   as for reading them, and only takes one inside `compose.roots`. `internal/maskedit` applies the change to the
   text **with its secrets hidden** and then to the real one. A line with a hidden value has to stay
   as it is, in its place and under the same name, and what results may not show, copy or write a
   secret: otherwise the change is refused. The version of the file it was read with has to be the current one.
2. **Decide.** For a compose file, `docker compose config` reads the project as it is and as it
   would be, with the new text on its standard input, and both results are compared key by key, so
   an anchor, an `extends`, an `include` or a second file hides nothing. The raw YAML is compared too,
   for what Compose leaves out. Before that, `edit_refs.go` checks every file that the text newly names,
   since Compose follows them, addresses included. `freeKeys` lists what needs nobody, each with its usual values: limits,
   restart and healthcheck times of that service. Any other key or value needs a person, and so does an
   unknown one, a new value with a variable, a change already waiting in the files, another image under the same tag, and every
   change of an `.env` or of the app's own files. The hub asks again when it applies: the
   model's word is not used. A change that reaches another service of the file is refused, since only this one is brought up. The preview has a `state`, a keyed summary of all it was worked out from:
   it is kept with the card or the approval, and the change is refused if it is another one when applied.
   The settings that it names come from `docker compose config --no-interpolate`: whoever proposes a change learns nothing of
   what a variable holds. The values are read last (`fill`), only for the summary. If there is a variable or a profile, and the change
   needs a person, that is cut after 4 seconds and the answer comes at 5, so that its time says nothing either. The hub does not keep the turn meanwhile.
   Once approved, the agent takes its normal time, and also accepts the summary of a preview that was cut.
3. **Apply.** In git, a pull request (always with a card). If not, `edit.apply` keeps a copy
   under the agent's state directory and replaces the file with `rename`, so that there is a whole file at any
   moment. The new one has the owner, mode, ACL and attributes of the old one, or it is not put. Then
   `edit.up` runs `docker compose up -d --no-deps --no-build --pull never` for that service and those that use its
   network, or restarts the container when the file is the app's own.
4. **Check.** The container runs without restarting, its healthcheck passes and so do its monitors.
   If not, `edit.restore` puts the file back, the
   app is brought up again and that is checked too. The monitors are recorded, and the restarts forgotten, only
   when it holds: nothing says "recovered" halfway. A file that is back while the app still fails is `reverted`, with
   a message that says so; `revert_failed` is only a file that could not be put back. Of a change by the pilot
   (actor `system`), the pilot sends the notice, except when the machine stopped answering while the file was being
   written: how that ends is only known later, and `appedit` tells it.
5. **Undo** from the audit log or the chat, unless someone changed the file later. `edit.end`, repeated until
   the machine answers and when the hub starts, tells the agent that a change has ended, and it keeps the copy for 30 days more.

Changes and updates of one compose project take turns: `updates.Manager.Hold` gives `appedit` the same turn that a run takes.
A container that lends its network takes the turn of its whole machine, and of no other.

The status is saved before each step. A hub that stops halfway goes on from there when it starts: what was
being written is put back, what was being checked is checked. If the machine doesn't answer, it keeps trying.

With nobody there, the vigilante's proposal is a `config.edit` action of the pilot, always waiting for a person.
The change's own check decides first: the pilot's later one (`verifyEdit`) waits while it goes on, and if the file went
back or could not, the action ends with that. If the alert is still open at the later check, `undoEdit` puts the file
back through the audit log's undo; if another undo is under way, it waits to know how that one ends.
