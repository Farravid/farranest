# Knowledge and memory

Code: `internal/knowledge`, `internal/memory`, `docs.go`.

## Knowledge

`internal/knowledge` holds what an assistant can look up, from three origins:

| `origin` | What | Where |
|---|---|---|
| `docs` | the website's pages | `website/src/content/docs/*.md`, embedded by `docs.go` |
| `builtin` | the skills that come with Farranest | `internal/knowledge/skills/<name>/SKILL.md`, embedded |
| `own` | the person's skills | `<data dir>/skills/<name>/SKILL.md`, read at each use |

- A **skill** is a `SKILL.md`: a YAML header with `name` (the folder's) and `description`, and
  a body. One of the person's replaces the built-in of the same name; a file with an error is
  listed with it, is not used, and replaces nothing. The names turned off are in
  `settings.Skills.Off`; a name leaves it when the person's file is deleted, and undoing that
  puts it back. A file that can't be read whole (`whole: false`) leaves no undo when it is
  deleted or replaced.
- **Catalog**: the name and description of every skill in use go in the description of
  `read_knowledge`, so the chat, the watchdog and MCP clients have them without their loops
  knowing. It has 1,400 characters: when they don't fit, descriptions are shortened and then
  names left out, the person's last. The docs are not in it; they are searched.
- **Search**: one FTS5 table in memory, rebuilt when a skill changes, with one row per skill
  and per section of the docs. The tokenizer removes accents, and only the beginning of a long
  word has to match, because the docs are in English and people ask in other languages.
- **Trust**: a skill is followed as the person's words. So only a person's session writes one
  (`.person()` routes), and no tool does: `undo_change` refuses the entries of a skill. It guides and never authorizes: the class of each
  tool ([action classes](mcp.md#action-classes)) decides, whatever a skill says.
- Every tool a built-in skill names must exist (`internal/mcp/knowledge_test.go`).

## Memory

`internal/memory` keeps notes of what fixed each problem (`notes`), for the next
diagnosis. The resource of a note is the incident's monitor.

- **Who writes what**: the pilot calls `Learn` when it verifies an action by code. Code
  writes the symptom (`symptomOf`), the fix and the check. The watchdog's profile in
  mode `note` gives only the cause, a log quote, and which existing note is the same
  problem. A quote that is not in what was read is dropped, and so is a cause when
  nothing was read. Without AI, the cause is the one of the saved diagnosis. The
  incident must be closed. The model answers without the lock, so the update of an
  existing note only applies if nobody changed it meanwhile.
- **Which note**: same monitor, symptom and fix, and the same cause. Another cause is
  another note.
- **Outside text**: `material` hides the secrets line by line before the model and the
  search of the quote see it. `clean` and `quoted` keep a quote, a cause or a name from
  closing its field or opening another. The cause is shown as the agent's guess.
  Without the `logs` scope, `/notes`, `/notes/brief` and `/diagnose` leave the quote out.
- **Fixed by a person**: `Sweep` finds closed incidents with an audited action of a
  person in their last 30 minutes, which ended well if it was a runbook or an update,
  and leaves a `proposed` note. A discarded one stays as a hidden row, so the
  incident is not proposed again.
- **In doubt**: `note_uses` says which notes the diagnosis of an incident carried.
  When an action fails, `Failed` marks as `doubtful` those with the same `fix_key` and
  `symptom_key`, except the ones a person corrected.
  A later verified fix puts the note back in use.
- **Learned skills**: `Skills` groups the notes in use by symptom and kind of fix. `thing`
  is what was fixed: a unit, a guest, or a container if it is the monitor's own. Three
  different ones make a proposal; a restarted dependency (gluetun) has no `thing` and
  does not count. The text is all code: no cause, quote or name of a note.
  An approved one is an own skill named `learned-*`.
- **Trust**: routes that write are `.person()`, and no tool writes notes. The pilot
  never reads them, so a note cannot change the class or the policy of an action.
- `Sweep` deletes the notes of a monitor 30 days after it finds the monitor deleted.
