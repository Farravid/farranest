# Homelab facts and map diagrams

Code: `internal/homelab`, `internal/diagrams`, `internal/archify`, `cmd/farranest-archify`.

## Homelab facts

The **fact model** (`internal/homelab`) is behind the MCP tools
`get_homelab_map`, `get_homelab_node` (with the blast radius) and
`homelab_changes`, used by the updates and watchdog agents, and behind the
diagrams in [Homelab map diagrams](#homelab-map-diagrams).

The graph goes from outside in: internet and router → networks (LAN, Docker
networks, tailnet, VPN containers) → machines → containers and units → proxy
routes → LAN devices. Every node and edge records its `sources`
(`scan`, `agent`, `docker`, proxy, `uptime`, Home, `rule`). An environment
variable whose host exactly matches another container is a fact
(`references`); variables are filtered on the machine (secret-looking keys
never leave, values reduced to `scheme://host:port`). Rule-based deductions
are `inferred: true` with `confidence` and `why`, never presented as facts.

It is rebuilt on relevant events (debounced 2 s) and every minute; every
difference is stored as a change for 30 days. Fact dependencies (`depends_on`,
`network_mode: container:`, references) between monitored nodes become Uptime
`parentIds` when a monitor has none, as a review item that can be undone.

Ids: `internet`, `router`, `lan:<cidr>`, `tailnet`, `net:<machine>:<net>`,
`machine:<id>`, `ctr:<machine>:<name>`, `unit:<machine>:<unit>`,
`route:<host>`, `dev:<mac>`, `svc:<id>`.

## Homelab map diagrams

*Infrastructure › Map* shows archify diagrams of the homelab, built only from
the fact graph and the machines' scheduled jobs (backups, tasks, backup
stores; `Service.Jobs`, wired from the fleet in `cmd/farranest/map.go`).

| Where | What |
|---|---|
| `internal/diagrams` | `facts.go` reduces the graph to the facts the diagrams draw (no statuses, metrics or times; texts cleaned) and a fingerprint; `build.go` builds the rule-based specs (an overview and one diagram per machine with apps, at most 10, positions computed in code); `agent.go`, `validate.go` and `coverage.go` run and check the AI path; `affected.go` says which diagrams a change touches; `service.go` is the loop and the regeneration; `store.go` persists. |
| `internal/archify` | Wire contract and client for the renderer container. |
| `cmd/farranest-archify` | The container's server: `finalize`, captures, story page, reference, health, over a Unix socket. |
| `internal/httpapi/h_map.go` | `GET /map`, `POST /map/regenerate` (`admin`), `POST /map/token`, and `GET /map/t/{token}/{file}`, which serves the pages. |
| `internal/perfiles/diagrams*.md` | The agent's criteria and the contracts of its modes `regenerate`, `repair` and `review`. |
| `cmd/farranest/map.go` | Wires the service into the hub. |

**Flow.** The service reads the fact graph every minute. A change in the
fingerprint that has been stable for 10 minutes (30 s in demo mode; each new
change starts the wait again, up to an hour, `maxSettle`) makes it redraw the
affected diagrams. Without a model, `build.go` produces the
specs; the renderer finalizes them (archify validates, delivers and checks
them in a browser) and they are stored with `by = rules`. With a model, the
agent receives the specs and the diagrams in force and returns IR. The hub then
runs finalize, up to two repairs from archify's diagnostics, a review of
light and dark screenshots (images when the provider accepts them, archify's
text signals otherwise), one placement round kept only if it adds no
crossings, and the coverage check: every app of the facts visible in a node's
`label`, `sublabel` or `tag`, with one more pass using the exact list. A result
that fails any step is dropped and the diagrams in force stay (with none yet,
the rules draw them and the AI still owes its first generation). AI passes run
automatically at most every 6 hours, counting any in which the model answered;
after one with no answer the wait is 20 times what the run took, up to those
6 hours (`aiWait`). When the agent works once a day (its default, 06:00), the
changes wait for that pass, which has scope `all`; the first map never waits.
Without a model, a diagram that archify refuses is left out in the same way as
one of the AI's (`State.Failed`, changes still owed) and the rules wait those
same 20 times (`NextRules`); a topic diagram that a change affects is listed
there too (`noAi`), but owes nothing.
With the budget spent (`ErrOff`) the AI's diagrams and the changes owed stay.
"Regenerate now" bypasses all that, is stopped after 2 hours (`Limit`), and takes a
scope (changed, one, all) and instructions of up to 1500 characters.

**Analysis.** A run with scope `all`, the first generation, and a weekly pass
(`AnalyzeEvery`, 7 days, only with the AI on and only when nothing else is
due) are analyses: the message says so, gives the room left under
`MaxDiagrams` and adds the `sequence` and `dataflow` references and archify's
story authoring guide, and the agent may add topic diagrams (`flow-*`:
access, app chains, copies) from the facts that cross machines: `via`/`vpn`,
`dependsOn`, `uses` (env variables that name another container), routes with
`protected`, `jobs` and `stores`. The same checks apply. A change in jobs or
stores touches no rules diagram; it makes editable the agent's diagrams that
name a job or store of that machine.

**Answers that are not JSON.** When a mode's answer is not the JSON its
contract asks for (a paragraph saying nothing needs to change), `ask` makes one
more call with the same message and that answer, asking for the JSON alone.
A second miss fails the run.

**Validation.** The IR is checked before it reaches the renderer: type, names,
ids, placement, size, references and links only to existing diagrams, and only
the diagrams the call made editable may change. Names and labels are untrusted:
cleaned in `facts.go`, wrapped by `llm.Wrap` in the prompt, escaped by archify.

**Container.** `farranest-archify` (compose profile `map`, Dockerfile target
`archify`) carries Node, Chromium and archify pinned by version and sha256
(`scripts/update-archify.sh`). It has no network, no capabilities, a read-only
root and uid 65532, and listens on `FARRANEST_ARCHIFY_SOCKET` in a volume shared
with the hub. The hub image has no Node. Without the container, `GET /map`
reports it unavailable and the page explains how to start it.

**Pages.** Served at `/api/v1/map/t/<token>/<name>.html` with a CSP of
`sandbox allow-scripts allow-downloads` (no `allow-same-origin`),
`default-src 'none'`, `connect-src 'none'` and `frame-ancestors 'self'`. The
token is `auth.ScopedToken`: HMAC, 4 hours, bound to the session.

**Storage.** Table `map_diagrams` (migration `0003_map_diagrams.sql`): per
diagram its name, type, title, IR, page, story, stage, generation time, `by`
(`rules` or `ai`), model and position. The facts of the last good generation
and the last run (including tokens) are in `kv` under `map.state`.
