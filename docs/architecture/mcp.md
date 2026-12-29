# MCP

Code: `internal/mcp`, `internal/search`.

`internal/mcp`: streamable HTTP (protocol 2025-06-18) at `/api/v1/mcp`. `POST`
with JSON-RPC (`initialize`, `ping`, `tools/list`, `tools/call`, batches);
`GET` is 405 (no server-initiated messages). `Mcp-Session-Id` after
`initialize`; sessions are bound to the key that opened them. Auth is the same
Bearer key. `Origin` is checked against the public URL (or absent) against DNS
rebinding.

- Every tool is one API route run through `Do` as the calling key, so MCP has
  exactly the REST permissions, audit, idempotency and approvals, and no other
  way to act. The table is `mcp.Tools`.
- `tools/list` returns only the tools the key can use; calling a hidden tool
  answers as if it did not exist. Annotations (`readOnlyHint`,
  `destructiveHint`, `idempotentHint`) come from the route. Destructive tools
  return the pending approval.
- Results mark outside fields (logs, names, check messages, release notes) in
  `_meta.untrusted` with their JSON paths, in both `$[*]…` and `$.items[*]…`
  forms (lists are wrapped as `{items}` in `structuredContent`).
- `GET /api/v1/mcp/tools` lists in REST the tools the caller sees.
- MCP output is not translated: it stays English.
- An argument that takes several paths (`include`, `requiresMounts`) has one per
  line (`Paths` in its `param`), because a path may have a comma. A comma
  followed by a path in the same line is an error that says so.

## Action classes

Each tool in `mcp.Tools` declares how freely an assistant may use it, and nothing
else decides it (`internal/mcp/class.go`):

| Class | In the chat | Tools |
|---|---|---|
| `look` | runs | everything that only reads, `check_monitor`, and `check_from_machine` to a literal private IPv4 or loopback address (tcp, ping, or the root of a web address) |
| `reversible` | done and told, with an undo if there is one | start and restart a container, restart a unit, `run_runbook` with `restart`, open and close maintenance, `revert_update` of the last update, `check_updates`, `refresh_repo`, `propose_update_fix`, `create_monitor`, `edit_monitor`, `set_monitor_state`, `create_service`, `edit_service`, `set_service_state`, `decide_discovered`, `scan_services`, `stop_ignoring`, `edit_machine` when it only says whether it is always on, `set_thresholds`, `mark_guest_power`, `mute_incident`, `edit_app_config` when the agent says it needs nobody ([app-files.md](app-files.md)), `undo_change` when nothing changed later in the target or in what moves with it (below), and it loses nothing, is no setting and is not an edit of a machine |
| `ask` | a card the person confirms | everything else, and every [outside tool](outside-tools.md) that does not declare that it only reads |

- The class may depend on the arguments (`ClassOf`) or on what Farranest knows of the
  target (`Asks`: `revert_update` asks unless the run is the container's last, is not itself
  a revert and its version is still the one running). A tool that declares
  nothing is `ask`, and a test fails.
- A target that would stop Farranest is always `ask`: containers with the
  `farranest.self` label, every one their network goes through, `farranest*` units, and the
  Docker, containerd or Podman unit of their machine.
- `On` gives the call's **targets**, spelled the same whichever tool names them
  (`container:1:jellyfin`). `Server.Judge` tells whether they are all **in the
  case**: named in the person's messages, the page they have open, or a container with a
  known (not inferred) direct dependency on one of those. Naming a service covers its containers
  and monitors; naming a container covers it and the monitors that watch nothing else; a
  monitor, named or open, covers the containers it watches (`watches`: its own or, for the web
  check of a service, the ones in its `parentIds`, or the service's only one). A name on several machines needs the machine too, and everyday words
  (`web`, `docker.service`) never count as a name. Only the person's messages that the model still
  receives count, without what they quote (`ownWords`: code blocks, `>` lines, log lines, phrases
  between quotes; a name alone between quotes counts). Accents may be left out, but two names that
  differ only in them need a card, and a name does not go across a line break or a hyphen
  between spaces unless it is written so. It reads Farranest's data as the caller and never the model's text.
- `Verdict.Names` names what the arguments point at (`argNamings`). Each argument only lists what it can
  be; `labels.of` chooses the shortest text that nothing else in the list could show, comparing what is
  shown, already clean and cut, without accents or signs: the name, then with its machine or type, then with its id.
  What is read alone always has the id. A test fails for an argument without its twins.
- `Verdict.Exact` gives a container named alone its machine, and the call is made with it: the API takes a
  name alone as one of Farranest's own machine.
- What has no name the person could have said is in the case by something else: a new monitor
  or card, or a new address in one, when a person's message contains the address whole;
  something discovered or ignored, when it was named and nothing else on its list has that name.
  Between an archived one and one in use with the same name, the name means the one in use.
- An open incident is in the case when its monitor is, or when a message says its number
  ("incident 12") and nothing is called that, and a Proxmox guest when a message has its
  name and no other guest shares it.
- `mark_guest_power` never starts or stops a guest: it only says whether it should always be on.
- `undo_change` asks when the audit log has a later entry of something the change also writes to, or
  that writes to its target (`undoAsks`, `movesWith`): a service and its monitors; a machine and its
  own monitors (thresholds, disks, jobs and units included) or the ones checked from it, both ways;
  the ignored list for a threshold, a service or a dismissal; another incident of the same monitor,
  which inherits the marks. When it can't tell, it asks: a deleted monitor no longer says
  whose it was, so any later deletion counts.
- `scan_network` asks because it sends traffic to every address of the network and has no undo;
  `undo_pilot_action` because the audit log cannot undo it; `skip_update` and `discard_update_fix`
  because they turn down a version or a proposal, which the person decides (the audit log undoes
  both, and `undo_change` of either asks too);
  `restore_task_version` because the script runs on a machine; `restore_agent_version` because it
  applies at once.
- `mark_device_known` asks because the device chooses its own name. `check_repo` asks because it locks the repository, and `propose_agent_change` because
  a person's proposal applies at once.
- API keys do not go by classes: their permissions and the approvals decide, as in
  REST. The autopilot's agents keep the effects of their profile.

**Coverage.** `TestEveryOperationHasATool` (`cmd/farranest/coverage_test.go`) walks the
registered routes, calls every tool to see which ones it reaches, and fails if one has neither a tool nor
a reason in its list `noTool`. A new route needs one of the two. The parts outside `httpapi` add theirs
in `partRoutes` (`cmd/farranest/routes.go`), which `run()` and the test share.
`TestToolsMarkTheSameDataAlike` fails if two tools return the same type of response and only one
marks its outside fields in `Untrusted`. Families live in their own file (`monitors.go`,
`services.go`, `audit.go`, `effects.go`,
`machine.go`) and `Tools` joins them.

An empty list from `list_monitors`, `list_services` or `list_discovered` says where else it is:
"1 archived monitor (list_monitors state=archived)". The `Empty` field of the tool writes it. A list
with results says it too when some of what matches is archived (`More`). Searching ignores accents,
case and separators (`internal/search`): "homeassistant" finds "Home Assistant".
