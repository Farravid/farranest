# API

Code: `internal/httpapi`, `internal/caller`, `internal/audit`.

## One door

Every route is declared once in a **registry** (`internal/httpapi/registry.go`):
method, path, scopes (any of them suffices), tag, summary, body and response
schema. The mux, `GET /api/v1/openapi.json` (OpenAPI 3.1, public, with
`x-farranest-scopes`) and the tests come from it; a test fails if a served
route is undocumented or the reverse. Schemas are in
`internal/httpapi/openapi/components.json`. Other packages add routes with
`Server.AddRoutes` before `Handler()`.

**In-process calls.** `Server.Do(ctx, caller, method, path, body, headers)`
(`caller.Doer`) runs a route as a `caller.Caller` through the same guard as
HTTP: scopes, approval gate, remediation tracking, idempotency, audit actor. MCP,
runbooks, the chat, the AI agents and the autopilot act only through `Do`; it
refuses streaming routes (SSE, WebSocket, downloads, MCP). `caller.System(…)`
is Farranest acting on its own; `caller.Agent(id, …)` is an AI agent (actor
`agent:<id>`, audited as system).

## Conventions

- JSON. Errors: `{"error": "code", "message": "text"}`; 401 no session, 403
  missing scope with `required`, 409 `setup_required`, 429 `rate_limited` with
  `retryAfter`, 400 for validation.
- First run: with no users, every route except `/api/v1/bootstrap` and
  `/api/v1/setup/admin` answers `setup_required`. The first account is created
  once, in a transaction that checks the table is empty.
- Named timestamps (`statusSince`, `startedAt`, `at`…) are ISO 8601; chart and
  heartbeat `t` fields are epoch milliseconds. `uptime*` and `up` are 0–100
  percentages; latencies in milliseconds.
- `Idempotency-Key` is stored 24 h per key: same actor and route get the saved
  answer with `Idempotent-Replayed: true`; anything else is 422
  `idempotency_conflict`.
- `FARRANEST_READ_ONLY=1`: routes that act on the homelab are refused and
  `bootstrap.readOnly` tells the web to disable them. Changes to Farranest's own
  database (archiving, settings) still work.
- SSE events are hints to refetch (`monitor`, `heartbeat`, `incident`,
  `services`, `discovered`, `audit`, `settings`, `machine`, `container`, `unit`,
  `review`, `approval`, `runbook`, `device`, `scanner`, `update`, `chat`,
  `homelab`, `pilot`, `jobs`, `packages`, `tasks`, `repos`, `agent`, `proxmox`, `config-file`). Two carry
  the data itself: `chat-turn`, the step, and only to its person ([chat.md](chat.md)); and a
  `monitor` marked `same`, the monitor after a check that changed nothing ([web.md](web.md#real-time)). A page whose
  buffer is full is cut, so that it connects again and reads how things are. The session is looked
  at before each private event and every 25 s, and a closed one ends the connection.
- `GET /api/v1/push/{token}` (and `POST`) is public, for push monitors.

## Prometheus

`GET /api/v1/metrics` (`h_metrics.go`) writes the text exposition format by
hand; there is no client library. It answers 404 until `settings.metrics.enabled`
and needs `read`, so Prometheus scrapes with a read-only key as a bearer token.
One scrape calls `Engine.Views()` once and hands the views to
`fleet.Scrape`, which derives machine status, SMART state and backup runs
from them instead of calling `Machines()` (one `Views()` per machine).
Labels take values from closed sets or name what Farranest watches
(monitors, machines, disks, mounts, backup jobs); LAN devices are only
counted. Series grow with the monitors: a container's monitor carries the
container's name, and its series go when the retired monitor is archived.
Readings (metrics, containers, SMART) are published only while the raw state
is `up` and the machine's monitor isn't paused; SMART also drops disks
without a reading in `SmartStale`.

## Destructive actions requested by a key

When an **API key** calls a route that needs `destructive` (deleting services,
monitors or devices, `docker prune`…), it does not run: the API answers **202**
with a pending approval valid 24 h. A person decides in the web (session and
`admin`) or with the **ntfy action buttons**, each a single-use token for that
approval and button, stored as a hash, compared in constant time, deleted on
decision. Approval routes are public in the router and authenticate inside;
a key gets 403. On approval the stored request runs as the key that asked, as
the key is at that moment (it must still hold the scope), and the result is
stored. The same 202 mechanism covers other things only a person should
decide (risky updates, AI fixes, task deletion, agent profile changes).
Maintenance windows opened by a key are bounded instead (1 to 50 named
monitors, at most 4 hours, no recurrence): an empty list would mean every
monitor.

Pilot proposals by an AI agent get no ntfy buttons: the notice links to
`/#/?review=<id>`, which opens that card on Overview behind the usual session.
The link decides nothing.
