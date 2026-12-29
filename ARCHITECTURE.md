# Farranest architecture

How Farranest is built today and why. It is organized by subsystem. The
changelog (`CHANGELOG.md`) holds the history; user documentation lives in
`website/`; the threat model is `docs/threat-model.md`.

When this document and the code disagree, the code is right and this document
needs a fix in the same PR.

## Design principle: Farranest configures itself

Farranest is meant to run without a person configuring it or answering
questions. Everything it detects (service, machine, container, unit, device,
proxy route) is incorporated on its own with sensible defaults; the person
reads a summary and approves only what is irreversible or changes trust.

1. **Detecting is incorporating.** What appears is added and watched with the
   defaults for its kind. There is no inbox to empty: there is a review summary
   ("Farranest added …") that is read and dismissed.
2. **Defaults per kind, never an empty form.** Each kind of resource has a
   template (thresholds, interval, confirmation, whether "off" is normal),
   chosen from what the resource says about itself (OS, chassis, image, port,
   labels).
3. **Everything automatic is reversible and audited** with `actorKind: system`.
   "Remove" in the summary undoes the incorporation and remembers the
   decision (`ignored(resource, ref)`), so it is not added again. `GET /ignored`
   lists those of services, containers and thresholds and `POST /ignored/stop`
   forgets one, which has an undo: ignoring it again removes only what came back since.
   The table's other kinds stay out: a rejected machine comes back by enrolling, a
   discovery source has its switch, and the rest are questions already asked.
4. **Only what is irreversible or changes trust asks for approval**: trusting
   a machine without an enrollment token, deleting data, combining the
   `restart` and `destructive` scopes, and the cases each subsystem marks.
5. **Questions have a default answer.** When something cannot be deduced,
   Farranest picks the prudent value (alert less, do not act) and says so in
   the summary.
6. **An AI agent may review, not approve.** The summary is readable and
   added items can be acknowledged or undone through the API
   (`GET /api/v1/review`, `POST /api/v1/review/{id}/{ack|undo}`). `approve` and
   `reject` are for a person with a session only: a key that could approve
   would approve its own destructive requests (`internal/review`).

| Detected | Incorporated as | Needs approval |
|---|---|---|
| Container | Home card if it publishes a port or has a proxy route; a container monitor always; an HTTP or TCP monitor if there is a reachable port | No |
| Reverse proxy route / systemd unit with a port | Service + HTTP or TCP monitor | No |
| Agent with a valid enrollment token | Machine with default thresholds; desktops and laptops get `power: intermittent` | No |
| Agent without a token | Pending machine with its fingerprint | **Yes** |
| Local agent on the hub's host | Paired over the shared Unix socket | No |
| LAN device after the baseline sweep | Unknown device with a "Is it yours?" item | **Yes** (to mark it known) |

## Processes

```
                     ┌─────────────────────────── host ───────────────────────────┐
 browser ──HTTPS──▶  │ reverse proxy (optional) ──▶ farranest :8080                │
                     │                              web + API + scheduler           │
                     │                              non-root, read_only             │
                     │                               ├─▶ socket-proxy (read)  ─┐    │
                     │                               ├─▶ socket-proxy-ops      ├─▶ docker.sock
                     │                               ├─▶ socket-proxy-prune    │    │
                     │                               ├─▶ socket-proxy-updater ─┘ (opt-in)
                     │                               ├◀─ farranest-scanner (host network, NET_RAW)
                     │                               └◀─ farranest-agent (local, Unix socket)
                     └─────────────────────────────────────────────────────────────┘
   other machines: farranest-agent ──WebSocket /api/v1/agent/ws (encrypted, pinned keys)──▶ hub
```

| Process | Privileges | Does |
|---|---|---|
| `farranest` (`cmd/farranest`) | None. UID 65532, `read_only`, `cap_drop: ALL`, `no-new-privileges`. Writes only to `/data` and `/tmp`. | Web UI, API, SSE, MCP, check scheduler, notices, discovery, updates, AI agents, autopilot, audit. |
| `socket-proxy` | Mounts `docker.sock` read-only; filters by verb and path. | The read path to Docker: containers, images, events, info, networks, logs. No `POST`. |
| `socket-proxy-ops` | Same, `POST` only for start, stop and restart. | Container actions on the hub's host. |
| `socket-proxy-prune` | Own haproxy config (`deploy/socket-proxy/prune.cfg`): `POST /images/prune` and `POST /build/prune`, nothing else. | `docker prune` of images and build cache. Volumes are never pruned. |
| `socket-proxy-updater` | `CONTAINERS`, `IMAGES`, `NETWORKS`, `POST`. Compose profile `updater`, off by default. | In-place container updates. |
| `farranest-scanner` (`cmd/farranest-scanner`) | `network_mode: host`, root inside the container with only `NET_RAW`, `read_only`, no Docker, no database. | ARP/ping/mDNS/NetBIOS/reverse-DNS sweeps of the LAN, reported to the hub. |
| `farranest-agent` (`cmd/farranest-agent`) | Native systemd unit (preferred) or container. Reads `/proc`, `/sys`, D-Bus, the journal; optional Docker group, SMART capabilities, polkit rules for tasks. | Metrics, containers, units, backups, packages, tasks and restic repositories of one machine. Answers a closed set of commands. On Windows it is a service under a virtual account that only measures. |

`cmd/farranest` also has the subcommands `healthcheck` (used by the image's
`HEALTHCHECK`), `hash-password`, `hostscan` (run as root by a systemd timer on
the host, see "Discovery"), `version`, and `scanner`/`agent` entry points.

**Docker access is split across proxies** so each capability can be granted on
its own. The hub reads its host's Docker through `FARRANEST_DOCKER_HOST` and acts
through `FARRANEST_DOCKER_OPS_HOST`, `FARRANEST_DOCKER_PRUNE_HOST` and
`FARRANEST_DOCKER_UPDATER_HOST`. Containers on other machines go through the
commands of their agent.

**Proxy self-check** (`internal/proxycheck`): a system monitor of type
`proxies` (every 30 min and at startup) probes each configured proxy without
changing anything (a read `GET`; a `POST` on a name that does not exist, which
must answer 404, not 403; an image prune with a malformed filter, which Docker
rejects before pruning) and alerts with the proxy and route if any answers 403. A proxy image update
that starts refusing a route would otherwise leave logs or restarts silently
broken. It also alerts (`proxy_open`) when the prune proxy lets an image be
tagged, which only the pre-1.0 compose allowed. A network error does not
count (the container monitor covers it). `/build/prune` is not probed.

**Unprivileged ping**: ICMP monitors use `SOCK_DGRAM` ICMP sockets, which
Docker allows by default through `net.ipv4.ping_group_range`, so the hub does
not need `NET_RAW`. If the kernel refuses, the monitor is "unknown" with a
message, never "down".

## Stack

- **Go 1.27.** The hub and scanner are static (`CGO_ENABLED=0`). The agent is
  also built without CGO, but loads NVML through `purego` and the system's
  dynamic loader, so it needs glibc (Debian, Ubuntu, Fedora) and does not run
  on musl/Alpine. The build stage is Debian bookworm for that reason. Images
  are `linux/amd64` and `linux/arm64`; the agent is also built for
  `windows/amd64`, where it needs nothing but Windows. In the images, the hub and agent on
  `distroless/base-debian12:nonroot`, the scanner on `distroless/static`.
  The hub image carries the agent binaries for download
  (`/usr/local/share/farranest/agents`): in a release, the very files attached
  to the GitHub release (`AGENT_RELEASE`), with its tag in the file `release`.
  The image build runs `go test ./...`
  without network, so a failing test stops a deploy.
- **SQLite** through `modernc.org/sqlite` (pure Go): WAL,
  `synchronous=NORMAL`, `busy_timeout=5000`, `foreign_keys=ON`,
  `cache_size=-8000`, immediate transactions. Numbered migrations embedded
  from `internal/store/migrations`.
- **Frontend**: TypeScript, React 19, Vite. Built to `dist/` and embedded with
  `go:embed` (`web.go`). No external router or state library: a small hash
  router (`src/lib/router.tsx`) and an own query cache invalidated by SSE
  (`src/api/store.ts`). Fonts, Lucide icons and SVG charts are bundled. UI
  strings live in `src/i18n/en.ts` and `src/i18n/es.ts`. The first download is
  the home page and the language in use; the other pages, the chat and the
  command palette are fetched when they open (`src/components/Lazy.tsx`). A tab
  open since before an update asks for files that are gone: the hub answers 404
  and the page reloads itself once when that happens on going to another page.
  The chat, the palette and a change of language open over what may be half
  written, so they only offer a "Reload" button (`src/lib/chunk.ts`). The
  build leaves a `.gz` next to each text file and the hub serves that one to a
  browser that accepts it.
- **Real time**: Server-Sent Events (`/api/v1/events`). The flow is
  server→client only; actions are normal requests with CSRF. SSE needs no
  protocol upgrade and crosses reverse proxies without configuration. Only the
  visible tab keeps the stream open, because a browser allows six connections
  per host without HTTPS; on coming back it connects and refetches, and so it
  does on a change of language, which the hub reads when the stream opens. A
  `heartbeat` or `monitor` event with `same: true` (the check changed nothing)
  updates that monitor in place, and the lists are refetched every 15 s at most;
  any other event refetches at once (`src/lib/live.ts`).

Rejected alternatives:

- *PocketBase*: brings its own user model and an admin UI we do not want to
  expose. `net/http` + SQLite is smaller and every security header is ours.
- *TanStack Query / React Router*: about 25 kB gzipped for what a few hundred
  lines do here. Adoptable later without API changes.
- *Recharts / Chart.js*: heavier than all our chart code, which only needs
  lines, areas and status bars with tooltips.

**Memory budget**: under 150 MB idle with 50 services. One Go process with
`GOMEMLIMIT=120MiB` in the image, SQLite's 8 MB page cache, shared HTTP
clients, jittered checks, and the UI served from the binary. The compose file
gives the hub `mem_limit: 1g` and a 64 MB `/tmp` because the optional Claude
Code engine starts a CLI process per step.

## Go package map

```
cmd/farranest           hub: serve | healthcheck | config validate | hash-password | hostscan | scanner | agent | version
cmd/farranest-agent     per-machine agent
cmd/farranest-scanner   LAN scanner
web.go                  //go:embed of dist/
agentdist.go            agent binaries the hub serves for download
```

| Package | Role |
|---|---|
| `internal/agent` | farranest-agent itself: collectors, closed command set, compose edits, snapshots, jobs, packages, SMART, egress, tasks, restic. |
| `internal/agentes` | Runner for every AI agent call: prompt and model from the profile, AI gate, action for the autopilot, activity log. |
| `internal/agentloop` | The one loop of a model with tools, for the chat and the agents ("The agent loop"). |
| `internal/agentproto` | Hub ↔ agent/scanner channel: signed X25519 handshake, pinned ed25519 identities, ChaCha20-Poly1305 frames; message types. |
| `internal/ai` | Update risk assessment from release notes and fix proposals for failed updates, through the updates agent. |
| `internal/audit` | Audit log of every action with an effect, with the snapshot needed to undo it. |
| `internal/auth` | Accounts, argon2id, sessions, CSRF, TOTP, login throttling, API keys, scopes, OIDC and trusted-header sign-in. |
| `internal/caller` | Who is acting (person, API key, Farranest, an AI agent) and `Doer`, the in-process API call. |
| `internal/catalog` | Known self-hosted services: icon slug and Home group. |
| `internal/chat` | AI chat service, AI server autodetection, provider opening and connection tests. |
| `internal/config` | Environment variables; every one also as `NAME_FILE` (Docker secrets). |
| `internal/containers` | Builds the container list (state, health, restarts, stats) from the Docker API; used by hub and agent. |
| `internal/configfile` | The optional YAML file with monitors and notification settings: parse, apply, watch, export. |
| `internal/demo` | Demo dataset and probe simulator for `FARRANEST_DEMO=1`. |
| `internal/diagnose` | What a person would look at first when something fails, in one report: state, logs of the failure, changes, dependencies, signs, attempts. |
| `internal/discovery` | Service discovery providers (Docker, systemd, reverse proxies) and the detected-services tray. |
| `internal/dockerapi` | Minimal read-only Docker Engine API client (socket proxy or Unix socket). |
| `internal/events` | SSE fan-out with a buffer per client; a slow client is dropped. |
| `internal/fleet` | Hub side of machines: agents, metrics, thresholds, containers, units, SMART, jobs, packages, tasks, restic repos, update reviews. |
| `internal/gitops` | Updates compose files in a git forge (commit, PR, PR merged by Farranest); `Forge` with GitHub and Gitea-compatible implementations. |
| `internal/housereview` | The daily house review: checks in code, the `review` agent's judgement, findings and their notice. |
| `internal/homelab` | Fact model of the homelab (internet → networks → machines → workloads → routes → devices) behind the MCP map tools. |
| `internal/diagrams`, `internal/archify` | The homelab map's diagrams, built from the facts by rules or by the `diagrams` agent, and the client for the `farranest-archify` renderer container. |
| `internal/hostcompose` | Updates third-party apps through the compose file on their machine, via its agent. |
| `internal/hostscan` | Lists systemd services listening on TCP ports; runs as root from a host timer and writes a JSON file. |
| `internal/httpapi` | JSON API, route registry and OpenAPI, middleware, SSE, approvals, remediation tracking, embedded UI. |
| `internal/inplace` | In-place container update through the updater socket proxy: pull and recreate with the same configuration. |
| `internal/kumaimport` | Reads an Uptime Kuma 2 database and plans monitors, notification channels and maintenance windows. |
| `internal/l10n` | Translates the server's English messages to the reader's language. |
| `internal/knowledge` | Docs and skills the assistants look up: parsing, catalog, search. |
| `internal/llm` | One client for language models: OpenAI-compatible, Anthropic, Claude Code CLI; `Wrap` for untrusted text. |
| `internal/mcp` | MCP server over streamable HTTP; each tool is one API route. |
| `internal/network` | Hub side of the scanner link, device inventory, unknown-device alerts. |
| `internal/netcheck` | One HTTP, TCP, ping, DNS or TLS check, used by the hub and by the agent. |
| `internal/notify` | ntfy, webhook and shoutrrr channels, per-channel queues and retries, Farranest's own heartbeat. |
| `internal/oui` | IEEE OUI registries bundled in the binary, MAC → vendor. |
| `internal/outbound` | Registry and HTTP client for every connection Farranest starts; airgap mode; `IsLocal`. |
| `internal/outside` | Tools of MCP servers that people add: client, pinning, outgoing filter. |
| `internal/overview` | Each person's Overview layout. |
| `internal/perfiles` | Profiles of the AI agents: modes, prompts (criteria and contracts), versions, activity, budget. |
| `internal/pilot` | Autopilot: detectors, policy, apply, verify, undo, digest. |
| `internal/pilotgate` | Contract between the autopilot and flows that act on their own. |
| `internal/proxmox` | Proxmox VE by its API, read-only: one `/cluster/resources` read every 30 s, the token's privileges, the `pve` monitors and the link to machines with an agent. |
| `internal/proxy` | Reads the routes a reverse proxy serves: Caddyfile, caddy-docker-proxy labels, Traefik API, Traefik labels, Nginx Proxy Manager. |
| `internal/proxycheck` | Checks that the Docker socket proxies allow what Farranest needs. |
| `internal/registry` | OCI/Docker registry client: tags, manifests, auth, ETag cache, rate-limit backoff. |
| `internal/releasenotes` | Release notes from GitHub or Gitea-compatible hosts, from the image's source label. |
| `internal/review` | The review summary: what Farranest did alone and what needs approval. |
| `internal/runbooks` | Named deterministic actions run through `caller.Doer`; today only `restart`. |
| `internal/scanner` | farranest-scanner: sweeps, name resolution, vendor lookup. |
| `internal/schedule` | When work that goes out once a day is due: time of day, zone, clock changes, retries. Pure. |
| `internal/secrets` | AES-256-GCM sealing of secrets at rest, each value bound to its field (`v2:`); resealing of `v1:` and previous-key values at start (`cmd/farranest/reseal.go`). |
| `internal/settings` | Configuration sections in the `kv` table; secret fields sealed. |
| `internal/statuspage` | The public status page: its own listener, the page rendered from the chosen monitors, and its cache. |
| `internal/store` | Opens SQLite and applies migrations. |
| `internal/upd` | Shared types and interfaces of the update pieces. |
| `internal/updates` | Update orchestrator: check, decide, apply, verify, revert; queue and the updates agent's reviews. |
| `internal/uptime` | Checkers, the pure state machine, the engine/scheduler, maintenance, history rollups. |
| `internal/versions` | Semver parsing and constraints, strategy inference, candidate selection, auto-apply rules. |
| `internal/vigilante` | Incident diagnosis by the watchdog agent. |
| `internal/widgets` | Dashboard widgets (weather, machines) behind the `Widget` interface. |

## Extension interfaces

Adding an integration means implementing one of these; the rest of the system
picks it up.

```go
// discovery.Provider: a source of services (docker, systemd, each proxy kind).
type Provider interface {
    Kind() string
    Discover(ctx context.Context) ([]Candidate, error)
}

// proxy.Source: the routes of one reverse proxy. Built by proxy.New for a Kind.
// Routes never returns a partial list: on error the caller keeps the previous one.
type Source interface {
    Routes(ctx context.Context) ([]Route, error)
}

// widgets.Widget: a dashboard widget. Its destinations appear in Outbound connections.
type Widget interface {
    Kind() string
    Outbound() []outbound.Destination
    Fetch(ctx context.Context, cfg json.RawMessage) (any, error)
}

// notify.Channel: a notification channel, each with its own queue and
// retries (see "Notifications") so a dead channel does not delay the others.
type Channel interface {
    Name() string
    Send(ctx context.Context, n Notification) error
}

// gitops.Forge: the slice of a git host's API that GitOps updates need.
type Forge interface {
    Read(ctx, repo, ref, path) (content []byte, sha string, err error)
    Commit(ctx, repo, branch, message, author, files) (Commit, error) // one commit; ErrConflict if any file changed
    Branch(ctx, repo, base, name) (baseSHA string, err error)
    OpenPR(ctx, repo, head, base, title, body) (PR, error)
    Merge(ctx, repo, number) error // ErrNotMergeable when refused
    PR(ctx, repo, number) (PR, error)
    Diff(ctx, repo, sha) (string, error)
}
```

Others: `llm.Provider` (a model backend), the interfaces in `internal/upd`
(`Registry`, `NotesFetcher`, `Assessor`, `GitOps`, `HostCompose`, `InPlace`)
that the update orchestrator sees, and `perfiles.Runner` (an AI agent call).

## Uptime: monitors and the state machine

### Monitor types

| Type | Checks |
|---|---|
| `http` | Request with `method`, `headers`, `body` and `auth` (basic or bearer; `authSecret` and secret headers sealed by `Engine.Seal`, opened only by `Checker.Reveal`, blank in every `View`; a blank or unchanged secret keeps the stored one, a new origin (scheme, host, port or `Host` header) needs it typed again: `secret_needed`; a secret of another auth kind is not reused; `Authorization` and secret headers are dropped on a redirect to another scheme, host or port; GET and HEAD send no body; see `internal/uptime/request.go`). Status code range, `degradedCodes` (e.g. 429/503 → degraded), keyword present/absent, JSON path value, login walls and unexpected cross-host redirects, certificate validity unless `ignoreTls`. |
| `tcp` | Connect to `host:port`. |
| `tls` | Certificate expiry with `tlsWarnDays`. |
| `domain` | Registration expiry over RDAP (`internal/uptime/domain.go`): degraded at `domainWarnDays` (30) with a second notice at 7 days (`Observation.Stage`), down once expired. No RDAP for the TLD, no `expiration` event, registry unreachable or airgap: inconclusive, so the monitor stays `unknown` with the reason. |
| `dns` | A, AAAA, CNAME, MX, TXT, NS record against `dnsServer`, optional expected value. |
| `ping` | Unprivileged ICMP. |
| `docker` | Container state (see below). |
| `push` | A service calls `/api/v1/push/{token}`; silence for `interval + grace` counts as one failure. |

System monitors, created and owned by Farranest (`system: true`): `machine`,
`threshold`, `smart`, `job`, `units`, `proxies` and `pve` (see "Proxmox VE"). They share the same state
machine.

HTTP, TCP, TLS and DNS monitors (the latter when they have their own
`dnsServer`) connect directly (no proxy, see "Outbound
connections") through `Checker.dialer()`, whose `Control` hook refuses at
connect time any address that is one of Farranest's Docker API endpoints
(`internal/netcheck/dockerguard.go`, `Checker.Forbidden`, wired in
`cmd/farranest/main.go` with the read, ops, prune and updater proxies). The read
proxy answers `GET /containers/{id}/json`, which includes every container's
environment; a monitor that could reach it would expose those values in its
history. Checking the resolved address at dial time, not the URL when saved,
also covers redirects and DNS names that change.

### Checks from a machine

`checkFrom` (http, tcp, ping, dns) is the id of the machine whose agent makes the
check. `internal/netcheck` holds the check itself, one implementation for hub
and agent: `Checker.Run(ctx, Spec) Result`, with no database, settings or engine.
`fleet.Prober` sends those monitors to `probeFrom`, which calls `checks.run`
with the `Spec` and turns the `Result` into an `Observation`. Everything after that
(`Step`, retries, incidents) does not know where the check was made, except
that a failure from a machine never starts Farranest's own network self-check.

- **No answer is inconclusive**, with the cause as `lastMessage`: machine
  offline, agent without the feature, `checks.enabled` off, busy, or no reply within the
  check's timeout plus 10 s. The machine's own monitor reports the machine.
- **Permission** is `checks.enabled` in `agent.yml`. The agent announces `checks.run` or
  `checks.off` in its hello features, which `Machine.checks` shows as `ready`,
  `disabled`, `old` or `offline`. The limits are in `internal/agent/checks.go`.
- **A machine forgotten or rejected** pauses its monitors
  (`Engine.PauseCheckedFrom`), those of the configuration file too, keeps
  `checkFrom` and closes their incidents. They cannot resume until
  `CanCheckFrom` accepts their machine: checking the same address from the hub would
  be another target, and a green one could be false.
- **Changing `checkFrom`** counts as a new target: the state starts over and
  saved secrets must be typed again (`secret_needed_from`).
- **Machine ids are never reused** (`lastMachineID`, `kv` key `machines.last_id`):
  a monitor or an undo that names a deleted machine must not mean the next one,
  which would receive its secrets.
- **An older hub ignores `checkFrom`** and checks the address from itself.

### The state machine

The core is a pure function with no I/O and no clock
(`internal/uptime/machine.go`), which is what the tests cover:

```go
func Step(s State, o Observation, p Policy, env Env) (State, []Effect, time.Duration)
```

`Observation.Outcome` is `ok`, `degraded`, `fail`, `inconclusive` (Farranest
could not tell), `gone` (the checked thing no longer exists) or `host_off`
(it fails because its machine is switched off). `Env` carries maintenance, a
parent confirmed down, a suspect parent, a retired parent, a parent machine
that is off, and an incident to reopen.

```
              failure (1..N-1)                 Nth failure confirmed
  UP ─────────────────────────▶ UP (suspect) ─────────────────────────▶ DOWN
   ▲   retry with backoff            │ success                            │ success
   └─────────────────────────────── UP ◀──────────────────────────────────┘ (recovery notice
                                                                             with duration)
  answer in degradedCodes → DEGRADED with the same confirmation
```

Statuses: `up`, `degraded`, `down`, `unknown`, `maintenance`, `paused`,
`retired`, `off`.

- **Confirmation.** A failure makes the monitor suspect and schedules retries
  (`retryInterval`, doubled, capped at `interval`). Only `retries` consecutive
  failures make it down. A success resets the count. "Check now" and the
  scheduled check share the one under way, a failure asked for by hand within
  `retryInterval` of the last one is shown but neither counted nor stored, and
  a result for a configuration that changed meanwhile is not applied.
- **Farranest's own network.** Before counting a network/DNS failure, the
  engine checks Farranest's connectivity: `general.selfCheckTarget` or, without
  one, a ping to the gateway, which counts only if it has answered before (many
  routers drop pings). It is pinged every five minutes, and the one that
  answered is kept in `kv` (`uptime.gateway`), because Farranest may start
  before the router. It is forgotten when it has not answered for an hour
  (`gatewaySilence`: a router may be restarting or off) and an HTTP, TCP, ping
  or TLS check of another machine goes well (`SelfCheck.Reached`);
  a service on Farranest's own machine proves nothing. If Farranest is isolated the observation is
  inconclusive and one "Farranest lost the network" notice goes out, not one per
  service. It has its network back when the target or the gateway answers again,
  or the gateway is forgotten: a check that goes well only prompts the question,
  because with the router off the machines at home still answer.
- **No false greens.** HTTP recognizes login pages of Authelia, Authentik,
  Cloudflare Access, oauth2-proxy, Pomerium, Keycloak, Tinyauth and Cosmos,
  also in intermediate redirects. A product name counts in the addresses
  visited and the page title; only the login page's own marks (and Cloudflare
  Access's domain) count anywhere in the body, so a page that links to a portal
  is not one. A 200 with such a page is a failure with an explanation, unless `allowLoginPage` says the login page is the expected
  answer.
- **Dependencies.** `parentIds`. A child that fails while a parent is down is
  down with `suppressedBy`: the incident is recorded, no notice. When the
  parent recovers, its children are checked again for `releaseWait` (90 s,
  `releasedAt` in the saved state) and `announceReleased` sends one notice
  with those that still fail and have no other parent down. If the parent is
  not up (paused, deleted, degraded, or down and no longer a parent) each one
  gets its own notice, unless the person already heard of that state. While a parent
  fails without confirmation the child waits up to 10 min
  (`parentSuspectWait`) before confirming.
- **Flapping.** More than `flapThreshold` changes in `flapWindow` set
  `flapping`: one "unstable" notice, then silence until the state holds for
  `flapWindow`, then the final state is notified.
- **Maintenance.** Inside an active window the monitor is still checked (for
  history) but shows `maintenance` and does not notify. If it is down when the
  window closes, that is a new failure: it notifies on the first check that
  still fails, not on one that passes. While checks are inconclusive a failing
  monitor stays in `maintenance`. The end of a window wakes its monitors
  (`wakeClosedLocked`), spread over 20 s, so a monitor checked once a day
  does not wait for its turn. Daily and weekly windows repeat at the
  same local time (`TZ`), also across DST changes. Container actions, runbooks
  and updates open windows through the API.
- **Changing the target, pausing, archiving or deleting** a down monitor closes
  its incident without a notice (`endReason`) and starts over. At startup,
  incidents left open for paused, archived or deleted monitors are closed the
  same way.
- **Retired.** What the monitor watches no longer exists (a removed
  container). Not an outage: `retired` on the first check, no confirmation,
  the open incident closes silently, it does not count in availability. A
  failing child of a retired parent retires with it. If it comes back it goes
  `up` without a recovery notice.
- **Off.** A failure of something running on a machine that is switched off
  (`power: intermittent`) is `off`: no notice, no incident, not counted. When
  the machine returns it is checked normally.
- **Load metrics.** CPU, RAM, swap, memory pressure and temperatures must fail for 15 min in a
  row before opening an incident, and an incident of the same monitor that
  closed less than 30 min before is reopened instead of a new one (no new
  notice, no recovery notice, no new diagnosis) (`loadConfirm`,
  `loadReopenIn` in `internal/uptime/config.go`). Disks and GPU memory do not
  get this.

### Containers: stopped versus removed

The `docker` monitor reads the container state on every check: failure if
`exited`/`dead` (with exit code), `restarting`, `OOMKilled`, or `RestartCount`
rose three times in 10 minutes (crash loop; what Farranest starts again, by a
person's order, a remedy or a change of its files, forgets the earlier ones. A
count that starts again for another reason does not, or a tool that restarts the container
from outside would hide the loop). With a healthcheck, `unhealthy` is
a failure and `starting` is degraded. Accepting a detected Docker service makes
its container monitor the parent of its HTTP monitor, so a stopped container
sends one notice.

A container that still exists but is stopped is down and alerts. One that no
longer exists (inspect 404, or missing from the agent's list) was removed by
someone (`docker compose down`, `docker rm`): its monitor retires (`kind:
container_gone`). Farranest does not listen to Docker `destroy` events; each
failure of a child checks its container parent on the spot so an HTTP monitor
does not confirm an outage first. An empty list from an agent is inconclusive,
not "all removed". The autopilot archives what stays gone (see "Autopilot").

### Time series

Raw heartbeats are kept 48 h. A compactor aggregates into rollups of 15 min
(30 days) and 1 h (1 year): min/avg/max latency and counts per status. Machine
metrics reuse the scheme. History queries pick the resolution from the range
(24h → 1m, 7d → 15m, 30d → 1h, 1y → 1d). Soft-deleted monitors are purged
after 30 days.

`Engine.Views()` queries the database for every monitor: call it once per
request, never per item.

### Configuration file

`internal/configfile` applies the YAML file at `FARRANEST_CONFIG_PATH`. It
polls every 10 s and acts when two reads match, also at start, because a bind
mount or a git checkout gives no reliable file event. The whole file is parsed
and checked before anything is written; monitors (`Engine.ApplyManaged`), notification
settings and the file's state then go in one transaction. Locks are taken in
the order engine, settings, transaction.

`config_monitors` maps each key of the file to a monitor id. That row outlives
the entry (`active=0`), so a key that returns finds its monitor and history.
An entry that leaves the file archives its monitor. Any problem keeps the last
good version, which is simply what the database holds, and is notified once
(the state in `kv` remembers which one was told).

The read-only rule lives in the engine and in `settings`, not in the handlers,
so the API, MCP, autopilot and undo all meet it (`uptime.ErrManaged`, 409
`managed`). `ApplyManaged` and the web's changes each check, write and update
memory under one hold of the engine's lock, so neither overwrites the other.

`config_monitors.adopt` is the number the entry carried when it was last
applied: each number is acted on once, so an exported file taken to another
Farranest does not later grab an unrelated monitor.

Problems never quote a value from the file or the name in a secret reference,
since either may be a password in the wrong place.

## Notifications

Channels: **ntfy** (token optional, click URL to the monitor), a generic
**webhook** signed with HMAC-SHA256, and any number of **shoutrrr** URLs
(sealed, because they carry credentials). Each has its own queue and retries.
Farranest can also send its own heartbeat to an external push URL, so a dead
Farranest is noticed from outside.

Notice title and message are translated with the language in
`settings.general.language` before queuing (see "Localization").

**Delivery** (`internal/notify/deliver.go`). `Send` only queues in memory, so
it never waits for the database or a channel. `Run` decides the channels and
stores one `notice_deliveries` row for each before trying it; the row goes
away once the channel takes the notice, so a crash in between repeats it
rather than losing it. A crash before the row is written, moments after
`Send`, does lose it; a clean stop does not (`Stop`). The notice is sealed,
because it can carry single-use approval links, and the row names the channel
only: its address and credentials are read from the settings at each try. If
the row cannot be written (a full disk) the notice still goes out from memory.
Failures are of two kinds. When the channel surely did not take the notice (no
connection, 401, 403, 404, 429, 502, 503) the whole channel waits, up to
5 min, and keeps the order. When it may have (any other error, a timeout) only
that notice waits, up to 4 h, since each retry can be a duplicate. A new
notice starts a round at once. Limits: 24 h, and 200 per channel, dropping the
oldest of the least severe; each discard is logged.

**Severity and routing.** Each notice carries `info`, `warning` or
`critical`. Each channel has `minSeverity`; a notice reaches it when its
`RouteSeverity` (or, unset, its severity) is at least that. A recovery is info
but routes with `incidents.notified_severity`, the highest severity sent about
the incident (an incident opened by a bad → bad change inherits it from the
one it replaces), so it follows its outage to every channel.

**Templates.** ntfy and shoutrrr channels may carry `titleTemplate` and
`bodyTemplate` (`internal/notify/template.go`): text/template with fields,
`if`/`with`, comparisons and a fixed set of functions; the parse tree is
walked and anything else (range, variables, printf, call, define) is refused.
Outside text (monitor names, messages) is stripped of control and bidi
characters before rendering; `md` and `html` escape further. A template that
fails at send time falls back to the default text.

**Monthly report** (`internal/report`, off with `monthlyReport`, the default).
A ten-minute tick (the first one ten minutes after a start, once the agents
have reported) sends the previous month's summary once the 1st at 09:00
has passed in `general.timezone`, outside quiet hours (held, it would arrive
as a title in the summary) and only if some channel takes an info notice. kv
`report.monthly` keeps the last month settled and is written before the
notice is queued: a crash in between loses that notice instead of sending it
twice. While the report is off the tick keeps settling months, so turning it
on owes nothing. Availability is `Engine.UptimeBetween`, the 30 d formula
(`rollupUptime`) over the hourly rollups, which last a year; `Compact` fills
at startup the hours the hub stopped before writing. An outage silenced by
its parent's (`suppressed_by`) counts from the moment the parent is back, or
whole when the parent is not in the report (a machine, an archived monitor);
one with no failed check outside maintenance does not count. A stored month
more than one ahead means the clock was wrong and is set back. A backup counts
as fine only with its machine reporting, its job up and a good run on record.

**Calm.** Three things hold notices back from people (ntfy, shoutrrr) but
never from the webhook. An incident acknowledged or silenced past now
(`incidents.acked_at`, `silenced_until`) mutes every notice whose `AlertIDs`
are all muted, except `alert.resolved`; down → degraded copies both to the
new incident (degraded → down does not: worse sounds again). Quiet hours (`notifications.quietHours`, in `general.timezone`)
hold every notice whose effective severity (the higher of `Severity` and
`RouteSeverity`) is below critical; kv `notify.quiet.held` keeps the first
20, a count and the highest severity, sent as one `quiet.summary` when the
span ends; it is cleared in the transaction that stores the deliveries of the
summary. A notice still undelivered when quiet hours begin waits for their end. Planned maintenance windows send `maintenance.started` /
`maintenance.ended` (info; off with `maintenanceNotices`); windows Farranest
opens around its own actions carry `quiet` and are not announced. kv
`uptime.maintenance.announced` keeps the occurrences open at the last look,
so a start or end while the hub was stopped is announced at startup; the
first startup, with nothing kept, only records.

**Webhook for agents.** Each incident sends `alert.opened` and, when it ends,
`alert.resolved` with the same `alertId`; `alert.escalated` when a remediation
did not fix it. Other events include `approval.requested`, `update.failed`,
`update.held`, `update.review`, `device.unknown`, `device.away`,
`device.back`, `pilot.digest` and `notice` (notices that are not about an incident). Headers:
`X-Farranest-Signature: sha256=<hex>` and `X-Farranest-Event-Id`
(`<alertId>-opened`, stable across retries so receivers can deduplicate).

```json
{
  "version": 1, "event": "alert.opened", "alertId": 42,
  "kind": "restart_loop", "severity": "critical", "status": "down",
  "since": "2026-11-27T18:02:11Z", "resolvedAt": null, "durationSeconds": 312,
  "service": {"id": 9, "name": "Paperless-ngx", "url": "https://paperless.home.arpa"},
  "monitor": {"id": 9, "name": "Paperless-ngx (container)", "type": "docker", "target": "paperless"},
  "ackedAt": null, "silencedUntil": null,
  "summary": "The container restarted 4 times in 10 minutes",
  "lastChecks": [{"t": 1764266531000, "status": "down", "latency": null, "message": "restarting"}],
  "logTail": ["..."],
  "untrusted": ["logTail", "lastChecks[].message", "service.name", "monitor.target"],
  "links": {"alert": "…/api/v1/incidents/42", "monitor": "…", "heartbeats": "…", "logs": "…", "ui": "…"}
}
```

`kind`: `down`, `degraded`, `container_stopped`, `restart_loop`, `oom`,
`push_missing`, `cert_expiring`, `flapping`, `machine_offline`, `guest_stopped`,
`node_offline`, `proxmox_token`, `threshold`
(with `metric`, `value`, `threshold`, `window`). `logTail` only for monitors
tied to a container and with `includeLogs` (default 30 lines, max 200, each
cut to 500 characters). Fields listed in `untrusted` come from outside: an
agent must not follow instructions found in them.

## Public status page

`internal/statuspage` serves one HTML page on `FARRANEST_STATUS_ADDR`, with a
handler and an `http.Server` of its own. `Apply` runs at start and on every
settings change: it opens or closes the listener and empties the cache. The hub
opens the panel's port first, so a wrong status address never stops the panel;
the error shows in Settings.

- **Selection.** `settings.StatusPage` holds the title and, per monitor, the
  public name, the group and when it was chosen (`since`). `Current` drops an
  entry whose monitor is gone or was created later, because SQLite reuses IDs.
- **Page.** `build` reads `Engine.Views()` once, the incidents, the hourly
  rollups and the maintenance windows, and fills `page`, which holds text only:
  the template never sees a monitor. Day bars come from confirmed incidents.
- **Stale monitors.** The engine keeps the last state through inconclusive
  checks, so `markStale` looks for the last heartbeat that was up, degraded or
  down and shows "No data" when it is older than two intervals, the grace and
  ten minutes.
- **Assets.** `web.go` embeds the panel's `tokens.css`, two fonts and the icon
  from `src/` and `public/`; `systemTheme` turns the dark palette into a media
  query. The page has no scripts.
- **Texts** are in `l10n.StatusPage`, looked up by their English text, so a
  public name is never translated.
- **Settings API**: `GET` and `PUT /api/v1/status-page` in the panel, `PUT` for
  a person only.

## Discovery and reverse proxies

Providers (`internal/discovery`), one status card each in Settings:

| Provider | How | Privileges |
|---|---|---|
| `docker` | Docker API through the read proxy | none |
| `systemd` | Reads `hostscan.json`, written on the host by `farranest hostscan` (systemd timer, root, reads `/proc` only): `.service` units with listening sockets, excluding Docker's processes. Stale after one hour. Loopback-only ports are ignored. | the host timer; the container gains nothing |
| `caddyfile` | A read-only mounted Caddyfile (default `/host/caddy/Caddyfile`; the directory is mounted because deploys replace the file's inode). `forward_auth` marks the route protected. | none |
| `caddy-labels` | caddy-docker-proxy labels, read from Docker | none |
| `traefik-api` | Traefik's API (`api@internal`) | none |
| `traefik-labels` | `traefik.http.*` labels, read from Docker | none |
| `npm` | Nginx Proxy Manager API with a user and sealed secret | NPM credentials |

File providers turn on by themselves when their file exists; label providers
when some container carries their labels (`proxy.HasLabels`). A person can turn
any off; that decision is remembered as `ignored('provider', kind)`.

Rules worth knowing:

- **Where to check.** A Docker service's card links to the host of
  `general.publicUrl`; its check goes to how the hub reaches it from its own
  container: `host.docker.internal:<port>` if published on all interfaces,
  that address if published on one, and nothing if published only on the
  host's loopback (`noCheck` explains why; the container monitor watches it).
  The `farranest.check` label replaces that target, or removes it (`false`).
- **Web port.** The `farranest.url` or `farranest.port` label; else the first
  published of 80, 443, 8080, 8443, 3000, 8000, 8081, 8888; else the first
  published port that is not known non-HTTP (`discovery.NotHTTPPort`: SSH,
  mail, DNS, MQTT, databases, AMQP, Redis, MinIO's S3 port…). With no web port
  the check is TCP under the container monitor, never HTTP.
- **Protected routes.** Behind forward auth, the public URL only returns the
  login page whether the app is alive or not. Such a service is checked by its
  internal upstream; if the hub cannot reach the upstream, no HTTP monitor is
  created and its container monitor watches it.
- **Routes to an agent machine.** A route whose upstream is the IP of a machine
  with an agent depends on that machine's monitor, so a switched-off machine
  makes its routes `off`, not down.
- **Login mark.** An adapter sets `Route.Protected` when the proxy restricts the
  front page (`/`) of a host and `Route.Login` when `catalog.Login` recognizes
  the sign-in service from its address; a password or an access list never has a
  product. Several blocks, routers or containers can serve one host: each
  adapter says whether an entry takes `/` (`tri`: no, maybe, yes) and
  `pickRoutes` keeps the one that does. It is protected only if no other entry
  that may take `/` is open: when in doubt there is no mark, because a false one
  is worse than none. `Runner.Logins()`
  reads the routes once per request and matches a card's link by host and port
  (`LinkHost`), so `GET /services` answers `login` (`{provider, by}` or null)
  for any card, whatever its source. It is computed, not stored: a login taken
  off the proxy goes away at the next pass. Nothing knows the sign-in service's
  own rules (an Authelia `bypass`), nor what an app asks for itself (OIDC).
  Those are said by hand, and `loginOf` puts them in order: the card
  (`services.login`, `loginSet` in the API), the `farranest.login` label of any
  container of the card (`cardOf`, its own first; a container without a card
  that is an app of its own, `ownApp`, says nothing about its neighbour's), the
  proxy. `none` in the
  first two means no mark. A label that names a service gives way to a proxy
  that asks; `by` says who asks, `proxy` or `app`. It is only information: it
  never touches `Protected` or a check, and a change of `loginSet` alone is
  audited as `service.login`, which `serviceEditedByPerson` does not count and
  whose undo puts back only `loginSet`.
- **A card's own image** (`h_serviceimage.go`) lives in `service_images`, apart
  from `services`: the list reads only its hash, which goes in its address
  (`image`), so the browser keeps it for good. It goes with its service by
  cascade; undoing the deletion brings it back from the audit entry. A change
  is audited as `service.image` and, like `service.login`, does not count as an
  edit of the card. It has no MCP tool.
- **Failed reads.** A proxy that does not answer keeps its last routes, also
  when Docker was down and the label adapters could not look for labels. They
  stay until the proxy is switched off, because the pilot archives the card of
  a route that is gone. After 24 hours without a read (`keepLogins`) their
  logins stop counting, and a proxy read since wins for the hosts both serve.
  The last routes, when each proxy
  was read and the hub's own container are kept in `kv` (`discovery.last`) and
  restored at start.
- **Gone candidates.** `List` leaves out a pending row that no scan has found for
  7 days (`listKeep`). The row stays, and comes back when a scan finds it.
- **Farranest itself.** `findHub` picks one container: the one whose ID starts
  with this process's host name (or, when that is a sidecar, the Farranest in its
  network), else the only one with `farranest.self` and the `farranest` image.
  It is a candidate like any other; the other `farranest.self` containers are
  not. Its link is the proxy route, `farranest.url` or `general.publicUrl`, in
  that order, and follows them until a person edits the card. A route is
  Farranest's when it is `general.publicUrl` (host and port), leads to its
  container, or sends to its published port by an address of this host: one its
  agent reports or Docker publishes on. Without either and without a
  `publicUrl`, only a route named after Farranest counts. Its card shows the
  update of that container only (`ByService`), not one matched by name. It gets no monitor, since a check that stops with what it watches never fails:
  its card is `up` because it is answering the request, with no latency or uptime.
  `LinkProxyRoutes` keeps it to one card (its route, its container and a card
  added by hand with one of its addresses, archived or not). Outside Docker,
  the route of `general.publicUrl` is its card.
- An app has one card whichever is seen first, its route or its container. A
  route's card keeps its name, its check and what a person changed, and takes
  the container when it appears, or the one that replaces it under another
  name (`joinRouteCard`); an archived one takes nothing. The container is the
  one the proxy names or sends to, else the only one whose `farranest.url` is
  the route's address. The card of a host that only serves paths
  (`Route.PathOnly`) takes none. A container the fleet does not list yet waits
  for the next pass (`waitsForFleet`), at most 5 min.
- HTTP checks Farranest creates for a card expect `200-403,405-499`: an app
  that asks for a sign-in answers 401 and is up; a 5xx is a failure, and so is
  a 404, which is what Traefik says of a host it has no route for.
- `farranest.group` is the group of the card only. The app of a container
  (`place.app`) is its compose project, else its name.
- Other labels: `farranest.enable`, `farranest.name`,
  `farranest.icon`, `farranest.login` (see "Login mark"), `farranest.pilot=off` (the autopilot leaves it alone),
  `farranest.self` (Farranest's own containers: never recreated, and only the
  hub is a service), `farranest.update.*` (see
  "Container updates").
- After each pass Farranest corrects monitors that older versions created
  against unreachable addresses, unless a person edited them (an audit entry
  by someone other than Farranest).

## Machines and farranest-agent

### Metrics

The agent samples every 10 s and sends aggregates every 30 s; the hub keeps
1 min / 15 min / 1 h.

| Metric | Linux | Windows |
|---|---|---|
| CPU, load, RAM, swap, uptime | `/proc` | `GetSystemTimes`, `GlobalMemoryStatusEx`, `GetTickCount64`; no load |
| Memory pressure | `/proc/pressure/memory`: growth of `some total` between samples | no |
| Disk usage and I/O per mount | `/proc/mounts`, `statfs`, `/proc/diskstats` | `GetDiskFreeSpaceEx` per fixed drive; no I/O |
| Network per interface | `/proc/net/dev` | `GetIfTable2`, physical interfaces that are up |
| Temperatures | hwmon | not measured: Windows has no API for them without a separate driver |
| NVIDIA GPU | NVML loaded at run time with `purego` | `nvml.dll`, only from System32 |
| AMD GPU | sysfs: busy %, VRAM and GTT, `gpu_metrics` v1–v3, hwmon power and temperature | no |
| Containers | local Docker API | no |
| systemd | D-Bus and `journalctl` | no |

AMD sysfs reads go through the SMU and **can hang**: each file is read in its
own goroutine with a 2 s timeout and at most one read in flight; after a
failure the file backs off exponentially (10 s to 10 min) and the metric is
sent as `null` with `stale: true`, never 0.

**Off is not down.** Each machine has `power: always | intermittent`, chosen at
enrollment from the SMBIOS chassis (desktop or laptop → intermittent). An
agent that says goodbye (its service stops, the machine shuts down, or Windows
suspends it) puts the machine `off` silently. The agent gives the goodbye and the
end of the connection 1.5 s, because Windows suspends about two seconds after its
warning; with a hub that does not answer it leaves anyway. One
that goes quiet: `intermittent` is `off` after 3 intervals; `always` is a
failure through normal confirmation (`machine_offline`). While an intermittent
machine has been silent more than 1.5 intervals, its children wait before
confirming, because its services stop before the silence makes it off.

### Hub ↔ agent channel

- Remote agents open a WebSocket to `/api/v1/agent/ws`; the local agent uses a
  Unix socket under `/run/farranest/` and the scanner one under
  `/run/farranest-scanner/` (trust by file system permissions).
- **Enrollment.** The UI makes a one-time token (24 h) and install commands that
  carry the hub's public key. The agent creates its ed25519 pair and, over the
  network, never connects without the pinned hub key. The token travels in the
  first encrypted frame, after the hub proves its key. Without a token the
  machine stays pending with its fingerprint until a person approves. A known
  agent that shows up with another key is a new pending machine, not a
  replacement; its approval warns when it uses the name or hostname of an
  approved machine. The decision carries the fingerprint the person saw and is
  refused with 409 if the machine has another one by then: this host's own
  agent keeps its id when it is reinstalled with a new key. At most 20 wait at once, and one that has not tried
  again for 10 minutes gives up its place, along with its approval
  (`internal/fleet/limits.go`). The Machines page says when the list is full.
- **What one report can bring is limited**, also from an approved agent.
  Inventory texts keep 64 visible characters, 128 addresses and 32 features. In
  the other reports (`internal/fleet/clamp.go`) names keep 300 bytes and longer
  texts 4096, without control or text direction characters; maps keep 256
  entries and lists 1000, except disks (256), GPUs (64), runs of a job (500),
  pending packages and egress flows (10,000 each), SMART counters (64) and
  errors (100). A machine gets at most 2000 monitors on its own (the audit log
  says when it gets there), and a disk one SMART history row per minute. These
  are limits per report: the rows that history tables gather over time are
  bounded by the message rate and by retention, not by a total.
- **A cut list proves nothing missing.** When containers, units, jobs or disks
  reach their limit, the machine page says so, a container or a failed unit
  that is not in the list is inconclusive instead of gone or healthy, and the
  pilot archives nothing for a missing container.
- **One connection per machine, 10 messages per second.** A new connection
  closes the previous one, so an agent whose old connection is half closed gets
  back in. Above the rate (after a burst of 100) the hub waits before reading
  the next message, so what waits stays with the agent and not in the hub's
  memory. Answers to the hub and log streams don't count.
- **Addresses.** A machine holds its IPs and MACs until it has been silent for
  10 minutes, also after it says goodbye. Another approved machine that reports
  one of them meanwhile has it stored as contested: the map does not merge a
  scanned device by it. `contestedPart` says when only the IP or only the MAC
  is the other machine's: a cloned VM with an IP of its own still answers for
  that IP, and a machine with a card of its own is still linked to its Proxmox
  guest by it. Every dispute goes to the audit log, once per address.
  While two machines that are on report the same address, contested or not,
  neither becomes the parent of what the proxy sends there, whichever reported
  it first. A parent set automatically is removed then, and corrected when the
  address changes hands; one a person or the configuration file set stays. With
  every machine that reports it off, the last one seen is the parent. A machine
  that is off also stays as the parent while none reports the address, and any
  parent stays when the route goes by name. After those 10 minutes a
  claim can't be told apart from DHCP giving the address away, and an address
  nobody else reports is taken at face value. Two limits, both extra alerts
  and never silence: a machine that loses its address while it is on (its
  network interface goes down first) stops being the parent if a discovery pass
  runs before it goes off, and is the parent again when it reports the address;
  and on a computer with two systems, each with its agent and both with the
  same IP, the address is disputed until the system left behind has been silent
  for 10 minutes. Switched off before that, and for 10 minutes more, its
  services count as down.
- **Each connection**: ephemeral X25519 signed by both ed25519 keys, HKDF-SHA256
  session keys, ChaCha20-Poly1305 frames with a strict counter (a replayed,
  reordered or altered frame ends the session). Encrypted even behind TLS so an
  intermediate proxy never sees logs.
- **Closed commands.** The hub can only ask for `containers.{start,stop,
  restart,logs,stats}`, `units.{status,logs,restart}`, `compose.{read,write,
  restore,forget,up,snapshot,snapshot.restore,snapshot.forget}`, `jobs.run`,
  `tasks.{apply,inspect}`, `checks.run`,
  `restic.{snapshots,stats,ls,check,restore,init}` and
  `look.{logs,processes,disk,usage,units,unit,ports,container,files,file}`,
  which only read (`internal/agent/look*.go`; `fleet.Look*` on the hub, one
  function per read; `allow.look` in `agent.yml`), and `edit.{preview,apply,
  up,restore,end}`, which change an app's file (`allow.edit`, off by default).
  The only one that takes a command line is `command.run`, with `command.stop`
  (`allow.commands`, off by default): [below](#commands-a-person-approves). A test
  checks that `shell.exec`, `containers.exec` and similar are refused.
- **On Windows the agent only measures.** `agent.newFor` leaves out everything
  else and `Agent.Handle` refuses every command, whatever `agent.yml` says. On
  the hub, `mstate.measuresOnly()` makes `checks`, `look` and `edit` of that
  machine `unsupported`, so the web says why instead of asking for an update,
  and tasks and repositories are refused before they are saved.
- Install: the hub serves `/api/v1/agent/install.sh`, `/api/v1/agent/install.ps1` and
  `/api/v1/agent/download/{linux-amd64,linux-arm64,windows-amd64}` without a session. They
  hold no secrets; the token is in the command. So are the SHA-256 of the
  agents the hub ships (`--sha256`, `-Sha256` on Windows), with `--version` on a release and
  `--from-hub` on any other build. In a container the agent reads
  `FARRANEST_HUB`, `FARRANEST_HUB_KEY`, `FARRANEST_TOKEN` and `FARRANEST_NAME` when
  there is no `agent.yml`.
- The hub's own host gets a machine record before any agent connects
  (`FARRANEST_HOSTNAME` sets its name); the local agent attaches to it. Until an
  agent reports, Docker answering counts as the host being alive.
- A change to `internal/agent` reaches machines only when their agent is
  reinstalled.

### Containers and systemd units

- Container ids are `"<machineId>:<name>"`; a bare name is the hub's host.
- Live logs: `GET /api/v1/containers/{id}/logs/stream?q=` (SSE), filtered in
  the hub, lines cut to 2000 characters and marked untrusted.
- Start, stop and restart need the `restart` scope. `start` and `restart` open a
  3 min maintenance window for the container's monitors and their dependents,
  verify for up to 30 s and close it; `stop` opens a 7-day "stopped by hand"
  window that the next `start` closes.
- Farranest does not deploy or edit composes as part of container actions.
- New containers get a monitor whose parent is the machine's; a container not
  running when first seen starts with its monitor paused (probably a one-off).
- systemd: the agent watches units matching `units.match` in
  `/etc/farranest/agent.yml` (by default, those listening on a port and those
  `failed`). State over D-Bus, logs with `journalctl -u <unit> -o json` with
  fixed arguments. **Restart only units in `units.restartable`**, a list in the
  machine's own file that the hub cannot extend.

### Thresholds

Same state machine as Uptime, observing the average over a window:

| Metric | Default |
|---|---|
| CPU | > 90 % over 5 min |
| RAM | > 92 % over 10 min |
| Memory pressure | > 10 % over 10 min |
| Swap, only without memory pressure | > 50 % over 15 min |
| Disk per mount | > 90 % warning, > 97 % critical, 15 min |
| CPU / GPU temperature | > 90 °C over 3 min |
| GPU memory (VRAM + GTT) | > 95 % over 10 min |

The first report with memory pressure creates its threshold and removes the
swap one if it is still as Farranest made it (`replaceSwap`). The key
`fleet.memPressure:<machine>` in `kv` is written in the same transaction, so it
happens once. After an hour of reports without pressure (`pressureLost`; time
without reports does not count), an untouched pressure threshold is replaced by
the swap one and the key is deleted (`restoreSwap`), so pressure replaces swap
again if it returns. `Engine.Replace` moves dependents and maintenance windows
to the new threshold in that transaction.

### SMART

The agent runs `smartctl --scan-open -j` and per disk `smartctl -j -a -n
standby` every 5 min (fixed arguments, validated path, no shell); eMMC comes
from sysfs; virtual disks and sleeping disks are skipped. Health is decided on
the machine. SATA needs `CAP_SYS_RAWIO` and NVMe `CAP_SYS_ADMIN`, added by
`install.sh --smart` in a separate drop-in (the agent holds them too: an
accepted risk, see `docs/threat-model.md`); without them the agent reports the
missing permission instead of hiding the disk. The hub keeps the last reading
and a year of history (the last week whole, hourly before). One `smart`
monitor per disk: down if health failed or the NVMe spare is under its
minimum; degraded if a damage counter **rose** in the last 24 h, wear is over
90 %, or the last self-test failed. It alerts on what rises, not on what is
there, so an old CRC count from a bad cable does not keep the monitor red
forever. An NVMe temperature warning bit is only a warning, because some
firmware reports false readings.

### Egress observation

Every 15 s the agent reads socket tables of each network namespace and process
file descriptors and attributes each connection to a public address to its
container (cgroup), systemd unit or process. LAN, CGNAT (`100.64.0.0/10`),
Docker, loopback and link-local addresses are skipped. Reports go in `egress`
messages; the hub keeps 7 days and exposes them in the homelab facts. It is a
sample: a connection shorter than 15 s may be missed, so the UI says "not seen
leaving since…", never "cannot leave".

## Proxmox VE

`internal/proxmox` reads one cluster through the API with a token (Settings ›
Proxmox VE, `settings.Proxmox`, secret sealed). No agent in the guests.

- **One request.** Every 30 s, `GET /cluster/resources` returns nodes, guests
  and storage together; the service keeps the answer and the `pve` monitors
  read that cache (`Service.Observe`), so there is no request per guest.
  Templates are left out. PBS backup contents would need one request per
  storage and node, so they are not read (the agent covers `vzdump`/PBS jobs).
  The exception is each guest's configuration, for its MAC addresses (see
  "Machines with an agent"): Proxmox has no request that returns them all.
  `readMACs` reads it once per new guest and again every `macsEvery`, at most
  `macsPerRead` requests per read, `macTimeout` each and `macsTimeout` in all,
  and only if some agent reports a MAC address. A guest that timed out makes
  the pass skip the rest of its node; one cut by the common limit is not
  postponed. Only a 403 is an answer ("the token may not see it"); any other
  error is asked again after `macsRetry` and leaves the addresses unknown.
  Another connection empties the cache. `GET /nodes/<node>/<kind>/<vmid>/config` needs `VM.Audit`.
- **Read-only token.** `GET /access/permissions` every 10 min and whenever
  URL, token ID or secret change (cached by those): any privilege that does not end in `.Audit` (PVEAuditor
  has only those) except `VM.PowerMgmt` makes the connection `refused`; nothing else is read. With `VM.PowerMgmt` (opt-in), `canStart` is true and
  `POST /proxmox/guests/{kind}/{vmid}/start` works: the client's only write.
- **TLS.** A pinned SHA-256 of the leaf certificate (chain and name not
  checked, because Proxmox's own certificate is self-signed for the node
  name), or a PEM CA, or the system roots. `https://` only.
- **Outbound.** Requests go through `outbound.Registry.DoWith` with a client
  from `NewClient` (the registry's proxy rules plus the TLS settings).
  Destination `proxmox`; optional (cut by airgap) only when the host is not
  `IsLocal`.
- **Monitors** (type `pve`, target `api`, `node/<name>`, `qemu/<vmid>`,
  `lxc/<vmid>`): node under the API, guest under its node, kept in step on
  every read (renames, migrations). `proxmox_objects` remembers each one's
  monitor, `power` (a guest stopped at first sight starts `intermittent`),
  `power_set` (a person chose it), `power_from` (the machine it follows:
  while nobody chose, a guest with the MAC address of a machine that a person
  marked `intermittent` is too, copies included, see `followed`; an agent's
  own `power` does not count, nor does it follow one when another machine that
  reports the address, even contested, is always on; each start goes to the
  audit log),
  `watch` (0 once a person deleted the monitor: not recreated), `rtime` (the
  guest's registration time, PVE 9.3+), `name` (for `api`, the URL),
  `parents` (the ones Farranest set; others are a person's and stay, see
  `mergeParents`) and the reads it has been missing. Stopped and
  `intermittent` → `host_off` (off); stopped with a `lock` → inconclusive;
  guest on an offline node, or missing from the read → inconclusive.
- **Forgetting** (`reconcile`, only after a read in state `ok`): a missing
  object's monitor is deleted after `forgetReads` reads and `forgetAfter`;
  its row stays, so power and `watch` survive if it comes back (a monitor
  deleted while missing sets `watch=0` too). A read without nodes where
  there were some changes nothing; one with nodes and no guests forgets the
  guests as usual (state `ok` means the token has `VM.Audit` on `/vms`).
  NoAccess on one guest or its pool does not show in the token's list of
  privileges (Proxmox leaves out paths without any), so before forgetting a
  guest `hidden` asks `GET /access/permissions?path=/vms/<vmid>`; one the
  token may not see starts its count again, and one it gets no answer about
  stays as it is and is asked about again after `forgetAfter` (10 s of asking
  per pass at most). A node that a guest of the read names counts as seen.
  Forgotten (`object.forgotten`) is the same count and time for every row,
  watched or not. The pass runs under its own 30 s (`ensureMonitors`), stops
  at the first database error, and deletes a monitor it created but could not
  record. A monitor, its open incidents and the change in its row are written
  in one transaction (`Engine.DeleteWith`): halfway, the next pass would take
  the deletion for a
  person's, or leave a monitor without a row. An object under a known ref is
  another one (row and monitor dropped, starts clean) when its `rtime`
  differs, or, without `rtime`, its name differs and either it had been
  forgotten or the API's URL changed.
- **Insufficient token.** Without `VM.Audit` on `/vms`,
  `/cluster/resources` leaves guests out; without `Sys.Audit` on `/nodes` it
  lists the nodes without CPU, memory and uptime. `Missing` looks at those two
  paths, propagated, never at `/`: an ACL on `/vms` replaces the inherited
  one, and Proxmox always reports both with what they inherit. Lacking either:
  state `insufficient`, the API monitor degraded, what is seen is checked,
  and `reconcile` does not run.
- **Machines with an agent** are linked by MAC address (`links.go`): one of
  the machine's interfaces has the address of one of the guest's `netN`. When
  several guests share it: the only one running, or with all stopped the one
  linked last (`proxmox_links.guest`), or the only one with the name. By name
  alone (machine name, host name or its first label) only if the addresses
  cannot tell: the guest's are unknown, or the machine reports none or only
  locally administered ones (a bridge's; Proxmox before 8.1 made its guests'
  the same way, and nothing tells them apart). What cannot be settled is not
  linked and is listed in `ambiguous`, with `by`: `mac` or `name` (several
  guests), `machines` (several machines with the guest's address), `contested`
  (linked to the machine that had the address first; others report it), `cards`
  (same name, other cards). While some guest's addresses are unread, a machine
  without a link keeps the parents it had, and a link by name does not replace
  them. The guest's, node's and API's monitors
  become parents of the machine's monitor (`envLocked` looks at direct
  parents only); `proxmox_links` records which parents Proxmox added, so
  parents set by hand survive each read, even one the link also wants. A
  `pve` parent that is `off` gives its children `Env.HostOff`, so a machine
  inside a VM stopped on purpose is off too. The UI shows the guest as a
  badge on the machine instead of a second row.

## Network scanner

`farranest-scanner` runs with `network_mode: host`, `read_only`,
`cap_drop: ALL` plus `NET_RAW` only (ARP uses an `AF_PACKET` socket; ping is raw
ICMP). It runs as root inside its container because file capabilities do not
survive image layers reliably; with only `NET_RAW` and `no-new-privileges`,
root has no other power. No Docker socket, no database, no volumes except
`farranest-scanner`, a tmpfs volume it shares only with the hub (owner
65532, group root, mode `2770`, set by the compose file from the first
start). It does not mount the host's `/run/farranest`.

- It connects to `/run/farranest-scanner/scanner.sock` with the same `agentproto`
  channel (`Inventory.Role = "scanner"`); its own key lives only in memory.
  `scanner.sock` only accepts that role; agent endpoints refuse it.
- **Sweep** per subnet: ARP to every address, the kernel neighbor table, ICMP
  to what did not answer ARP. **Names**: reverse mDNS (unicast query to port
  5353 of each device), NetBIOS node status, reverse DNS with the configured
  server. Bounded parallelism, timeouts everywhere, at most 1022 hosts per
  subnet.
- **Vendor** from the bundled IEEE OUI database (`internal/oui`, regenerate
  with `go generate ./internal/oui`); it never queries outside. Locally
  administered MACs are `random: true`.
- Default subnets: the host's private IPv4 networks (larger than /22 are cut
  to the address's /24, with a warning), without Docker interfaces. Default
  interval 300 s.

In the hub (`internal/network`): devices keyed by MAC with IP history, best
name (mDNS > NetBIOS > DNS) and the person's own name, which wins. Online means
seen in the last two sweeps. The first full sweep is the **baseline**: those
devices are known. Every later new device is unknown: one notice (once per MAC;
low priority for random MACs) and an "Is it yours?" approval item; approving
marks it known. `muted` silences a device.

**Presence** (`presence.go`), after each sweep that found at least one device:
a device that missed the last two sweeps gets `away_since` (its last
sighting) and an `away` row in `device_events`; one seen again gets a `back`
row. A changed IP adds an `ip` row. A device with `watch` alerts
(`device.away`) once `away_since` is older than `Network.AwayMinutes` (30 by
default), and alerts `device.back` on return only if the absence alerted.
Both wait while a maintenance window over every monitor is open
(`Engine.MaintenanceAll`): a held return is kept in `back_pending` and goes
out when the window closes, or is dropped if the device leaves again first.
A sweep that reports `ARP on <cidr>` or `Ping on <cidr>` errors holds the
devices of those subnets that it missed (their count of missed sweeps does
not grow); an empty sweep, or one whose failed subnet cannot be read, holds
every device. Sweeps are ingested one at a time. Turning `watch` on for a device already away marks
that absence as alerted. Rows older than 90 days are deleted on each sweep;
`GET /devices/{mac}/timeline` folds the rest into present/away periods.

## Container updates

Shared types and interfaces are in `internal/upd`; the orchestrator
(`internal/updates`) sees only those.

### Where an update is applied

| The container… | How | How it is reverted |
|---|---|---|
| has its compose file in a git repository and the **tag** changes | **GitOps** (`internal/gitops`): only the `image:` line changes, as a **commit** to the branch, a **PR**, or a PR Farranest merges itself (`pr_automerge`). The push deploys; git never drifts from what runs. | a new commit that undoes it (or a PR back) |
| is a third-party app whose compose file is only on its machine, inside the agent's `compose.roots` | **host compose** (`internal/hostcompose`): the agent edits the `image:` line and runs `docker compose pull` and `up -d --no-deps` for that service | see below |
| has no repo or editable compose, or only the **digest** changes | **in place** (`internal/inplace`): pull and recreate with the same configuration through `socket-proxy-updater`, which is off until a person enables it | recreate with the previous image, kept until verification ends |

The repository comes from the Compose labels (`working_dir`, `config_files`,
`service`) and the `hostPath → repo/repoPath` mapping in
`settings.updates.git.repos`. The line is edited as text, never by
re-serializing YAML, so comments, order and anchors stay. If the line uses
`${VARIABLE}` or is not found, nothing is touched and a version change is never
done in place instead (the file would still say the old version and the next
`docker compose up` would go back); the item says "update it by hand". If the
forge or the agent does not answer, the location is unknown and the update is
not scheduled in that pass.

### Mandatory stops and database majors

`versions/stops.go` holds the declarative list of images with mandatory stops
and the page of their documentation that says so; `Strategy.OneMajor` is the
same rule asked by a person. `versions.NextStop` gives the first stop between
two versions. The check offers it instead of the newest version (`Item.Stop`),
and `Manager.Apply`, which every path goes through, refuses a tag that skips
it (`skips_stop`).

`versions/database.go` reads the engine and its major from the tag, or from
the image config when the tag does not tell. `Manager.dbMajor` compares both
images, also when only the digest changes. A different or unknown major makes
the change a `major` with a `Database` in the item: never scheduled, an
approval for anyone but a person, and applied only in host compose, the one
mode with a data copy (`no_copy` otherwise). The run fails before touching
anything if the copy does, or if the agent reports a mount left out of it
(`Snapshot.LeftOut`; nil, from an older agent, counts as unknown and stops it
too). `Apply` resolves the tag again and does not trust the last check: if a
person has not been shown that warning, the first `Apply` returns
`database_major` with the text to read. An approval stores the warning it
showed (`seen`, written by the server, never taken from the key), so a check
in between does not undo it. `Revert`, and `Apply` to an older major, refuse
any change of major with `database_major` for everyone: the data are already
converted, and MariaDB, for one, starts on them without an error.

### Forges

The git host sits behind `gitops.Forge`. Two implementations:

- **Gitea-compatible** (`NewGitea`, provider `gitea`): the `/api/v1` shared by
  Gitea and its forks (Forgejo, Codeberg).
- **GitHub** (`NewGitHub`, provider `github`): github.com
  (`https://api.github.com`, the default when no URL is set) and GitHub
  Enterprise Server (`https://<host>/api/v3`), with a personal access token
  (classic or fine-grained). GitHub Apps are not supported.

Configured in `settings.updates.git = {provider, url, token, repos}`. `Commit`
writes all files in one commit and refuses if any file changed since it was
read (`ErrConflict`). `Merge` returns `ErrNotMergeable` when the forge refuses
(protected branch, conflict, failing checks); the PR then stays parked
(`pr_open`), does not block the queue, is polled every ~30 s, and if a person
merges it Farranest deploys, verifies and reverts like any other run. In `pr`
mode the revert is also a PR, so a failed run ends in `revert_failed` with the
PR link until someone merges it. After a commit or merge Farranest waits up to
`deployTimeoutSeconds` (15 min) for the container to run the new image; if it
never deploys, the commit is reverted so git keeps telling the truth.

The person's git host is a destination they configured: airgap mode does not
cut it. `releasenotes` reads notes from GitHub and from the configured
Gitea-compatible host.

### Host compose (third-party apps)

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
`copias/<id>.stopped` in its state directory, and deletes the file once they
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

**Interrupted swap in place** (`inplace.Recover`, `resumeInPlace`). `swap`
renames containers to `<app>-farranest-<new|old|failed>-<time>`, and the hub
can die between any two steps. The next start looks for the marks of that run
(none older than it: a leftover copy of another update never counts) and either
goes on verifying the new container, if it is up, or puts the old one back. The
container called `<app>` has no mark, so Docker's times tell whether it is the
one `swap` created (made while the old one ran) or stopped (down after the new
one was made). If they do not fit, nothing is touched and the run ends as
`revert_failed`. `main` waits up to 8 s
for running updates, and then stores the notices still queued.

While it is kept stopped, the old container has the restart policy `no`
(`POST /containers/{id}/update`, which `socket-proxy-updater` already allows
with `CONTAINERS` and `POST`): with `always`, a Docker restart would start it next to the
new one, both on the same data. The new container has the app's policy. Going
back (`putBack`), the one that failed gives it up before the old one gets it,
and carries it in its name in between
(`<app>-farranest-failed-<time>-<policy>.<retries>`), so a cut does not lose it.
A run that dies while going back resumes the same way: it ends as `reverted`
once the app runs the previous image, and until then it goes back again.

**Special containers.** Containers that lend their network to others
(`network_mode: service:…`) never update alone. Farranest's own containers
(`farranest.self: "true"`) are `pinned` and never recreated in place, not even
on request (409 `self`): the updater proxy would receive its own stop order.

### Changing an app's files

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
   app is brought up again and that is checked too.
5. **Undo** from the audit log or the chat, unless someone changed the file later. `edit.end`, repeated until
   the machine answers and when the hub starts, tells the agent that a change has ended, and it keeps the copy for 30 days more.

Changes and updates of one compose project take turns: `updates.Manager.Hold` gives `appedit` the same turn that a run takes.
A container that lends its network takes the turn of its whole machine, and of no other.

The status is saved before each step. A hub that stops halfway goes on from there when it starts: what was
being written is put back, what was being checked is checked. If the machine doesn't answer, it keeps trying.

With nobody there, the vigilante's proposal is a `config.edit` action of the pilot, always waiting for a person.

### Commands a person approves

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

### Strategies

| Strategy | Looks for | Example |
|---|---|---|
| `digest` | same tag, new digest | `latest`, `stable`, `16` |
| `semver` | highest tag meeting a constraint: `^1.2`, `~1.2.3`, `>=1.2 <2` | `v2.2.3` with `^2` |
| `pattern` | highest tag matching a regex | `^\d+\.\d+-alpine$` |
| `pinned` | nothing (`@sha256:` in the compose, or a tag marked fixed) | `redis:7@sha256:…` |

- **Inference**: `@sha256` → `pinned`; floating tag → `digest`; semver tag →
  `semver` with `^`, or `~` for databases and search/vector engines; anything
  else → `pinned` with the reason. Labels `farranest.update.strategy`,
  `.constraint`, `.pattern`, `.auto`, `.min-age` override inference; what a
  person sets in the web overrides labels.
- **What WUD labels mean**: `wud.tag.include` becomes a `pattern` (keeping the
  tag's shape, not its upper bound, except for databases),
  `wud.trigger.include` decides auto-apply, `wud.watch=false` is `pinned`.
  `farranest.update.*` labels win over WUD's.
- **`auto`**: how much is applied without asking. Default `patch` (digest
  included), or `FARRANEST_UPDATES_AUTO` (`none`, `digest`, `patch`, `minor`,
  `major`) for containers without labels. Databases never go above patch alone.
- **Majors** go alone only when the AI read the notes (including those of the
  first release of every major the jump crosses) and the updates agent's
  "before" review says proceed. Without AI a major waits. A waiting major does
  not block the best version of the current major, offered meanwhile; the
  major shows in `beyond` with `held`.
- **`beyond`** is the newest version of the same family the strategy does not
  offer, for every strategy that reads the registry, `digest` included when
  the tag is a version (`v3` shows `v4.0.0`). What a one- or two-number tag
  already moves to is not past it (`v3` runs `v3.4.3`). Shown, never applied
  alone. In `digest` the tag list is optional: if the registry refuses it,
  the digest is still checked and the last `beyond` stays. One `update.beyond` notice (info) per check lists the
  containers whose `beyond` (without `held`) was not announced yet; kv
  `updates.beyond.notified` keeps the last tag announced per container, so
  each version is announced once, across restarts and inventory gaps. A tag
  that `versions.Classify` rates `patch` over the last one announced is
  skipped and leaves the kept tag as it was.
- **Minimum age**: a version does not apply alone until it is `minAgeDays` old
  (default 3) from the image's `created`; until then `waiting_age`.
- An API key with `update` cannot do more than Farranest alone: a major not
  judged safe, a `pinned` image or a database above patch get 202 and an
  approval.

### Pipeline

1. **Check** registries (`internal/registry`: Docker Hub, GHCR, lscr.io, Quay,
   Codeberg, any OCI v2; ETag cache; a 429 is `rate_limited` with a retry time,
   never an alert). Off until a person enables it; airgap cuts it.
2. **Release notes** from the image's `org.opencontainers.image.source`.
   If reading them fails, the risk is not saved and the next check tries again.
3. **Risk**: a heuristic (breaking, migration, deprecation, new env vars,
   major jump) plus, with AI, the same classification in JSON. Notes are
   untrusted; the AI can only raise the heuristic's risk.
4. **Before review** by the updates agent for automatic tag changes:
   `proceed` or `wait` (with an explanation; a person can
   still apply). It is told which release notes could not be read or were cut;
   the versions of a jump share the space for them.
5. **Apply** inside a maintenance window, in the configured windows (local
   time, checked every 5 min). Up to 3 updates at once, from different compose
   projects; within a project one at a time; a network provider alone.
6. **Verify** for `verifySeconds` (default 10 min): container state and
   healthcheck, its monitors, and new log errors (fails if the rate exceeds
   `max(3/min, 2×` the previous rate`)`). Then the **after** review; `broken`
   (broken) fails the run.
7. **On failure**: revert (or keep, see host compose), alert, webhook
   `update.failed`. A failure caused by something external and passing
   (registry rate limit, network, timeout, forge 5xx, agent offline, or a
   restart of Farranest before anything changed) with the
   new version never running is `transient` and retried up to 3 times.
8. **24 h review**: a day later the updates agent looks again; it only
   notifies.

Only the image that was assessed and aged is applied: in place pulls by
digest; host compose checks the tag still points to the assessed digest, and
if it moved the run ends without change or notice (`superseded`). "Revert to
this version" is a new update toward the old version by the same path.

**AI fix proposals.** After a failed update the updates agent (mode
`fix`) gets the compose and `.env` files with secret values masked, the
diagnosis and the notes, and answers strict JSON (`edits` of exact,
unique `find` strings and new `env` keys; a `.env` can only get new keys). The
fix is **never applied alone**: it waits for a person, and for an API key the
apply is an approval with the diff. If the fix also fails, it is reverted and
left to a person; fixes are never chained. A fix that changes the version again
(the failed update had gone back) follows the rule above: without a snapshot of
its own it stays on the new version.

## Backups, tasks and system updates

### What the agent reads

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

### Monitors for jobs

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

### Tasks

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

### restic repositories and backup plans

Farranest reads restic repositories through the agent of the machine that
holds the password: snapshots, size and compression, "Doctor" (`unlock` of
stale locks and `restic check`), browsing and restoring. Farranest stores only
how to open the repository (URL, password file path, `-o` options from a closed
list, a lock); **the password never leaves the machine**. restic runs as root in
a transient unit with root's cache and rclone config; read-only operations use
`--no-lock`. Restores always go to a new folder under `/var/restores`, never
over the originals. The hub caches the last reading and refreshes it daily,
never between 02:00 and 07:00.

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

## API

### One door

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

### Conventions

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
  `homelab`, `pilot`, `jobs`, `packages`, `tasks`, `repos`, `agent`). Two carry
  the data itself: `chat-turn`, the step, and only to its person («Chat»); and a
  `monitor` marked `same`, the monitor after a check that changed nothing («Real time»). A page whose
  buffer is full is cut, so that it connects again and reads how things are. The session is looked
  at before each private event and every 25 s, and a closed one ends the connection.
- `GET /api/v1/push/{token}` (and `POST`) is public, for push monitors.

### Prometheus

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

### Destructive actions requested by a key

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

### Remediation loop

1. An incident opens → webhook `alert.opened`.
2. An agent reads context (`get_incident`, `container_logs`, `get_machine`).
3. It does **one reversible action** (`run_runbook`, `restart_container`,
   `restart_unit`, `open_maintenance`) naming the incident (`incidentId` in
   MCP, `X-Farranest-Incident` in the API). A key that omits it still counts
   against the open incident of what it touches.
4. Farranest records the attempt (`remediations`) and waits the verification
   window (300 s; 30–1800 with `X-Farranest-Verify-Seconds`).
5. Closed → `resolved`, and the recovery notice says who fixed it. Still open →
   `unresolved`, `escalated`, top-priority ntfy and `alert.escalated`. At most 3
   attempts per incident and actor; the fourth gets 429 and escalates. A
   runbook run counts as one attempt.

## Backing up Farranest

`internal/backup`. A copy is `VACUUM INTO` a new file (consistent while the
hub writes), stamped with a `backup.meta` kv entry: format, version, newest
migration and a value sealed with `FARRANEST_SECRET_KEY`. The key is never in
the copy.

- `GET /api/v1/system/backup` (person-only, admin) builds the copy in the data
  directory and streams it. `backup.Auto` writes `farranest-auto-*.db` to
  `settings.selfBackup.dir` on a schedule and prunes only those files. A copy
  is `.farranest-auto.tmp` until it is whole, so a half one never counts.
- Restore is `farranest restore FILE`, with the hub stopped, never a route.
  The hub holds `flock` on `<data>/farranest.lock` (`store.Lock`) for its
  lifetime, and the restore refuses while the lock is held. It checks
  `PRAGMA integrity_check`, the stamp and format, that every migration in the
  copy is one this build knows (a newer schema is refused, an older one is
  migrated at the next start), and that the sealed value opens with the
  current key. The checks run on `.restore.db`, the copy inside the data
  directory that is then renamed into place, after removing the stamp and
  every session from it. The live database is kept as
  `farranest-before-restore-<ts>.db`: a stamped copy, or, when SQLite can't
  read it, the file moved aside with its `-wal`/`-shm`. The old `-wal`/`-shm`
  go before the rename, and the directory is fsynced after it. The hub
  removes leftover `.export-*.db` and `.restore.db` at start, under the lock.

## Authentication and permissions

- Passwords: argon2id (m=64 MiB, t=3, p=2). Optional TOTP (RFC 6238). Sessions
  of 256 bits stored as SHA-256, cookie `__Host-farranest_session` (`HttpOnly;
  Secure; SameSite=Strict; Path=/`). CSRF token per session in
  `X-Farranest-CSRF`, required on every non-GET/HEAD request with a session.
  `FARRANEST_COOKIE_SECURE=false` exists for plain-HTTP testing; the bootstrap
  warns when cookies cannot work.
- Login throttling per user and IP with exponential lockout.
- Optional OIDC (code + PKCE; `settings.auth.oidc.knownOnly` refuses identities
  without an account, and is true only on installs that had no saved settings
  when it appeared) and trusted-header sign-in from a reverse proxy
  (`settings.auth.proxy`: header, trusted IP and an optional sealed secret the
  proxy sends in `X-Farranest-Proxy-Secret`). `FARRANEST_TRUSTED_PROXIES`
  (IPs or CIDRs) says whose `X-Forwarded-For` is believed for the client IP
  used by throttling and the audit.
- **Scopes**: `read`, `logs`, `restart`, `update`, `destructive`, `admin`. A
  web session and an API key are evaluated the same way: each route declares
  its scopes and the guard compares them with the actor's. Users have their own
  scopes; roles are only templates (`admin` = all six, `viewer` = `read`).
  `restart` and `destructive` never go together by default: granting both
  needs `allowRestartWithDestructive: true` (else 400
  `restart_destructive_together`).
- **API keys**: `Authorization: Bearer farranest_<prefix>_<secret>`; only the
  SHA-256 is stored and the token is shown once. Keys use no cookies and no
  CSRF, may expire, and record `lastUsedAt`.
- **Person-only routes** (`Route.PersonOnly`): the account, users and API
  keys, settings writes, discovery providers, update policies, autopilot
  policy, AI connections, the chat, the Kuma import, machine enrollment and
  approval, undo from the audit. A key cannot reach them whatever its scopes.
  Approval decisions authenticate inside (a person's session, or an ntfy
  button token).
- Audit entries carry `actorKind` (`user`, `apikey`, `system`) and `actor`.
  Undo from the audit is person-only; 409 `not_undoable` or `superseded`. Undoing
  a skipped version is refused if another one was skipped since. The
  chat counts as the person: `undo_change` is `PersonOnly` in `mcp.Tools`, so keys
  and agents neither see it nor can call it. `GET /audit` filters by `id`, `target`
  (one thing, or a kind: `monitor`), `action` (one, or a family), `q`, `since` and `until`.

## MCP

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

### Action classes

Each tool in `mcp.Tools` declares how freely an assistant may use it, and nothing
else decides it (`internal/mcp/class.go`):

| Class | In the chat | Tools |
|---|---|---|
| `look` | runs | everything that only reads, `check_monitor`, and `check_from_machine` to a literal private IPv4 or loopback address (tcp, ping, or the root of a web address) |
| `reversible` | done and told, with an undo if there is one | start and restart a container, restart a unit, `run_runbook` with `restart`, open and close maintenance, `revert_update` of the last update, `check_updates`, `refresh_repo`, `propose_update_fix`, `create_monitor`, `edit_monitor`, `set_monitor_state`, `create_service`, `edit_service`, `set_service_state`, `decide_discovered`, `scan_services`, `stop_ignoring`, `edit_machine` when it only says whether it is always on, `set_thresholds`, `mark_guest_power`, `mute_incident`, `edit_app_config` when the agent says it needs nobody ([below](#changing-an-apps-files)), `undo_change` when nothing changed later in the target or in what moves with it (below), and it loses nothing, is no setting and is not an edit of a machine |
| `ask` | a card the person confirms | everything else, and every [outside tool](#outside-tools) that does not declare that it only reads |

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

Tool groups: monitors (`list_monitors`, `get_monitor`, `monitor_history`, `uptime_summary`,
`check_monitor`, `create_monitor`, `edit_monitor`, `set_monitor_state`), services
(`list_services`, `create_service`, `edit_service`, `set_service_state`, `list_discovered`,
`decide_discovered`, `scan_services`, `list_ignored`, `stop_ignoring`), the audit log
(`list_audit`, `undo_change`), incidents (`mute_incident`), machines (`edit_machine`,
`set_thresholds`, `mark_guest_power`), the network scan,
containers and units (including logs, start/stop/restart), reads inside a
machine, maintenance
windows, backups/jobs/tasks/restic repositories, system packages, runbooks,
devices, approvals, homelab facts, autopilot (reading, and `undo_pilot_action`), container updates
and fixes, AI agents and connections (`propose_agent_change`), and the
destructive `delete_service`, `delete_monitor`, `docker_prune`.

## Runbooks

`internal/runbooks` has one built-in runbook, **`restart`**, for any
container in the inventory. Custom recipes were removed: fixed steps are what
tasks are for.

- `target` is `<machineId>:<name>` (or the name if only one machine has it).
  Steps are built at start: 3 min of maintenance per container for its monitors → restart → wait
  healthy (120 s) → restart and wait, one by one, the running containers of the
  same machine that use its network (`network_mode: container:`/`service:`) →
  close maintenance and verify (180 s). Unknown or ambiguous targets get 400
  `bad_target`.
- Every step is a `Do` call: `maintenance` and `container` need `restart`;
  `wait_container` and `verify` need `read`. A runbook never deletes and has no
  step that runs a command.
- `dryRun: true` validates and describes. Runs are stored (`runbook_runs`) with
  each step's result, audited, and carry `Idempotency-Key`,
  `X-Farranest-Runbook-Run` and `X-Farranest-Incident` on their steps.

## AI

### Connections and providers

Settings › AI holds **named connections** (`settings.AI.Conns`): provider
(`openai`, `anthropic`, `claude-code`), base URL, model, sealed key and the
last test. One is the **default** for all of Farranest; each agent uses the
default or chooses another and may change only the model. One switch turns all
AI off.

`internal/llm` is the only client (`llm.Provider`):

- **OpenAI-compatible** `/chat/completions` with streaming and tools: Ollama,
  llama.cpp, vLLM, LocalAI, OpenRouter…
- **Anthropic** native `/v1/messages`.
- **Claude Code** (`claudecode.go`): uses the person's Claude subscription
  through the `claude` CLI they installed themselves (found in `PATH` or
  `FARRANEST_CLAUDE_BIN`; Farranest does not ship it). Each step starts
  `claude -p` with no tools of its own, strict empty MCP config, no session
  persistence and a minimal environment (the OAuth token by environment, never
  by argument; nothing of Farranest's). When the step offers tools, the CLI sees
  them through a throwaway MCP server on `127.0.0.1` that answers only
  `initialize` and `tools/list`; Farranest reads the stream until the first
  message ends and kills the CLI before it can run a tool. Tool calls are then
  executed by Farranest's own loop. Multi-turn context goes as one text with
  random per-call delimiters so a log cannot impersonate another part.

Rules: keys are sealed and never returned (`hasKey`); changing a connection's
provider or server requires typing the key again (`secret_needed`), so a stored
key is never sent somewhere new; an Anthropic API key and a Claude Code token
never stand in for each other (`perfiles.KeyFits`). Creating, changing,
deleting and testing connections is person-only. A connection in use or the
default cannot be deleted (409). Each connection appears in Outbound
connections.

**Autodetection**: with no AI configured, Farranest looks for an
OpenAI-compatible server among containers and Home services (Ollama,
llama.cpp, vLLM, LocalAI), probes `/v1/models`, picks a tool-capable model and
saves it **disabled** with an approval item: Farranest would send it logs and
metrics, so a person decides. A paid external provider is never proposed.

### Untrusted data

Logs, release notes, container and device names, check messages and job
output are data. They never go in a system prompt: they arrive as tool results
wrapped by `llm.Wrap` in `<<<untrusted_data origin="…">>> … <<<end>>>`,
with any copy of those markers inside removed. The system prompt says what is
inside is data, never orders. After reading them, a change runs without a
person only if it is reversible and its target is in the case (chat, «Action
classes») or by the autopilot's policy (agents), and an effect is bound to the
object of the call.

The two tools that return guidance (`search_knowledge`, `read_knowledge`) are the
exception: `Trusted` in `mcp.Tools`, so they are neither wrapped nor count as reading
outside data. Their errors are wrapped like any other.

### Knowledge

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
  tool («Action classes») decides, whatever a skill says.
- Every tool a built-in skill names must exist (`internal/mcp/knowledge_test.go`).

### Memory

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

### Outside tools

`internal/outside` lets the agents use tools of MCP servers that an administrator adds in
Settings › AI (`outside_servers`, `outside_tools`). Streamable HTTP only: stdio would run a
program inside Farranest's container. `outside.Service` wraps the MCP server of the house:
`Defs`, `Judge` and `Invoke` take the outside tools themselves and pass the rest on. The MCP
that Farranest serves does not offer them.

- **Name**: `<server>__<tool>`. No tool of the house carries `__`, so none can be
  impersonated, and `mcp.Outside(name)` tells them apart.
- **Pinned**: `approved` keeps the title, description, arguments and `readOnlyHint` the person
  approved, and that copy is what the model reads. `Test` lists the tools again, and so does
  every call before it sends anything: if the definition is not the approved one, the tool goes
  off until a person approves the new version. `PUT …/tool` carries the mark of what the
  person had on screen and answers 409 when it is no longer that. The schema stays as text and is
  decoded only for a tool in use; over 16 KiB, only its hash is kept (`tooBig`) and the tool cannot be
  approved. `Defs` reads only the approved rows.
- **Per agent**: each tool is off until it is given to an agent. A tool without `readOnlyHint` can
  only be given to the assistant, only an administrator's chat gets it, and it is always `ask`.
  The arguments of its card are the filtered ones, exactly what will be sent.
- **What goes out** (`filter.go`): only arguments the approved schema declares, up to 2000 bytes.
  `redact.Text` takes the secrets out, and then addresses, e-mails, own domains and names of
  machines become `[address]`, `[email]`, `[host]` and `[machine]`, and the user in a home folder
  `[user]`. The call is withheld, and the
  agent told why, when nothing useful is left, when it carries encoded text or when the names
  cannot be read. `Result.Sent` is what went out, and it replaces the arguments in the
  conversation and in the activity.
- **What comes back**: up to 1 MiB and 20 s (2 MiB for all the pages of the list), through `llm.Wrap`. A conversation that has an outside
  tool counts as having read outside data from its first step, because the model reads the
  server's description.
- **Network**: through `internal/outbound`, optional unless the server is at home. No redirect is
  followed. `Home` is decided when the address is saved, and each connection checks that the IP is
  still on that side, so a server of the internet cannot point its name at the house. Home is only
  private addresses, all of them; loopback counts if it was typed as such, and link-local never. With a
  proxy, the proxy resolves the name and this check does not apply.
- **Down**: its tool answers that it is not there, and for one minute no call tries it again. The
  list of tools comes from the database, so no agent waits for a server to start.
- **Secrets**: token and headers are sealed together in the field `outside.<id>`. The API gives
  only `hasToken` and the names of the headers. Another address drops them and turns every tool off.
- **Memory**: an answer from outside is neither the proof of a note nor copied as its cause.

### Agents and profiles

The agents are a fixed registry in `internal/perfiles` (`All`). Each has
modes; a mode is a moment when the agent acts, with its contract, token limit,
timeout, tools and how much the model may reason (`Mode.Reasoning`, empty for
the server's own; what a person chose for the agent wins). The token limit is
for the answer: `internal/llm` adds 4,000 to reason (16,000 at `high`), and
remembers per call what the server refuses (that room, the reasoning level, the
temperature). On Anthropic, `high` also asks for adaptive thinking.

| Agent | Modes | Called from | Reads with | May request |
|---|---|---|---|---|
| `updates` | `risk`, `before`, `after`, `24h`, `fix`, `system-before`, `system-after` | `internal/ai`, `internal/updates`, `internal/fleet` | `get_update`, `container_logs`, `list_containers`, `homelab_changes`, `get_monitor`; system modes: `get_machine`, `machine_packages`, `get_job`, `job_logs` | nothing |
| `inventory` | `pilot` | `internal/pilot` | `list_services`, `list_devices`, `list_containers`, `get_homelab_node` | nothing (suggests names, icons, groups) |
| `diagrams` | `regenerate`, `repair`, `review` | `internal/diagrams` | nothing (no tools: it receives the facts and the diagrams in force in the prompt) | nothing (writes IR, which is validated and checked before it is kept) |
| `assistant` | `chat` | `internal/chat` | the person's tools | reversible changes at once; the others with a confirmation card |
| `watchdog` | `diagnosis` | `internal/vigilante` | incidents, monitors, logs, machines, metrics, containers, homelab facts, pilot actions, jobs, skills and docs | `run_runbook` (`restart`), `restart_unit`, `run_task` (a `remedy-*` task), `start_guest`, `revert_update`, `edit_monitor` (`expectedStatus`), `edit_app_config` (always prepared for a person) |
| `review` | `house` | `internal/housereview` | the watchdog's reading tools | `run_runbook` (`restart`), `restart_unit`, `run_task`, `edit_app_config`, only on a finding of its part |

Agent and mode ids are stored data and stay as they are.

The system prompt of each call has two parts embedded in the binary: the
**criteria** (`internal/perfiles/<agent>.md`, editable from the Agents page,
with versions and rollback) and the **contract** of the mode
(`<agent>.<mode>.contrato.md`, not editable: the answer format the Go parser
reads and the untrusted-data rules; it goes after the criteria so it wins).
`perfiles_test.go` checks the contracts sentence by sentence.

**Runner** (`internal/agentes`, `perfiles.Runner`): takes the criteria, contract
and model, checks the AI switch and airgap, calls the model, logs the call in
the agent's activity and returns text and model. With AI off it returns
`perfiles.ErrOff` and the caller's rule-based fallback decides. Every call runs on
the loop below. Reads run through `mcp` as `caller.Agent(id, scopes…)` with the
profile's scopes only (`read`, plus `logs` for updates and watchdog). Effects
never run in the loop: `Call.Act` binds the request to the call's object
(logs saying "restart X" cannot make it touch X), a second action is refused,
and the bound action goes to the autopilot with `Source` `agent:<id>` only if
the final answer is valid. `Call.Once` is for a caller that asks again itself, with
all the time of another call (`diagrams`).

**Activity and corrections**: `agent_activity` (one row per call: verdict,
error, tools, action, tokens, paid), `agent_calls` (full input, tool results and
answer, 30 days, readable with `logs` via `GET /agent-calls/{id}` and MCP
`get_agent_call`), `agent_corrections` (a person applied what the agent held,
discarded its fix, or rejected/undid its action). Activity and corrections are
kept 90 days.

**Budget**: each version may set monthly tokens on paid models (Anthropic, or
a server `outbound.IsLocal` does not consider home). Over budget, an agent
falls back to the default connection if it is local, else the call is not
made. Calls of the same agent at the same time count what the others have spent
so far (`Runner.underWay`); each still finishes with one answer, so together they
may go over by one answer each. Claude Code is not billed per token and is not
budgeted. The assistant takes no budget: the chat has a limit per message instead
(`maxPaidTokens`), and its activity still says what it spent.

**Settings** (`agent_settings`, `perfiles.Settings`) are kept apart from the
versions and read on every call or round, so a change needs no restart: how
much the agent reasons, which at `high` also lengthens each call
(`TimeToReason`), and, for an agent whose profile says `CanWait` (`diagrams`,
`inventory`), the time of day it works at. `schedule.Daily` decides whether the
day's pass is due from the time, the zone and when the last one was settled:
the model answered, kept or not, or there was nothing to do. With no answer it
is tried again the same day after `schedule.Retry`. While the inventory agent
waits, the pilot's rules leave the devices it has not seen for it; a person's
round (`POST /pilot/run`) asks right away.

**Autonomy** exists only for agents that act (today the watchdog with
`runbooks.on_alert`, `guests.start`, `updates.revert`, `monitors.fix`, `config.edit` and `command.run`, the last two always *ask*, and the house review with
`runbooks.on_alert`, `config.edit` and `command.run`) and **is the autopilot's policy** for those actions
(`auto`, `ask` or `never`; when they differ, `acts.mixed` says so and the page lists each one; choosing
one there sets them all, and `auto` has to name in `actions` the ones it turns on). Always true: nothing
destructive is offered; one attempt per object (`Once`); after 3 failed
automatic actions in a row (`pilot.BrakeAfter`) the agent is braked and its
actions become proposals until a person releases it (`{"release": true}`, which
touches no policy) or sets it to automatic.

Changing criteria, connection, model, budget, settings or autonomy (`PUT
/agents/{id}`, restore a version) needs `admin`; with an API key it waits for
approval showing the diff. MCP `propose_agent_change` lets the chat or a key
propose a change.

### The agent loop

`internal/agentloop` asks the model, has the tools it calls run, and goes on until it
answers. The chat and the agents give it a `Host`, which says where the text goes and
where it is kept (`Begin`, `End`), and runs the calls or leaves them to the person or
the autopilot (`Do`). What may run without asking is decided there, never in the loop.

- **It goes on while it learns.** There is no fixed number of steps. The next request
  has no tools, and the model answers with what it has, when the turn makes the same call
  with the same arguments three times and reads the same, or ten times whatever it reads,
  three steps in a row bring no value it had not read, or six in a row do nothing but fail.
  Asking about something that is still running is waiting, and does not count. Values are compared one by
  one (each line of a text, each number with its key), without times or durations: asking
  how an update goes is not repeating itself while the update moves.
- **It answers before its time or its tokens end.** The tools also go when what is left
  before the deadline would not do for another step like the slowest and the answer, or is
  under two fifths of the whole (the first step does not count as the slowest: the server
  may have been loading the model); and when the call reaches the agent's monthly budget,
  looked at before each step with what this call has spent. A turn of the chat has 15
  minutes and, on a connection that costs money, 500,000 tokens (`maxPaidTokens`), which a
  card or a message in between does not start again unless Farranest restarts. Where there is a limit and
  the server reports no tokens, they are estimated from the characters.
- **It corrects in two steps.** An answer that is no good (empty, refused by the caller's
  check, or a call written as text) goes back to the model with the reason and its tools: it
  is told that nothing it wrote has been run. A second one in a row goes back without tools
  and with the answer's JSON schema (`Mode.Schema`): imposed from the start, it would keep the
  model from reasoning and from calling tools. A third ends the turn. A server that refuses
  schemas is asked without it, and Claude Code never gets it. What Farranest tells the model
  goes at the end of what it last read, after the data markers, when there is no answer in
  between: many templates refuse two messages of a person in a row.
- **A call written as text is not done.** An agent's answer that is not valid and names one
  of its tools beside some markup counts as such a call, however it is written, and so does one
  beside a valid answer; in the chat, where any text is an answer, only the ways models write
  calls do, and one in a code block with text around it is an example. Once an answer has gone
  back (`Host.SentBack`), every change of that message of the chat needs a card: the model was
  told to call what it wrote, which may have been a quote. If it would have changed something and the
  model answers without making it, the answer comes with `ErrNotRun`. The chat keeps the answer
  and says that it was not done, also to the model in the next message, and never shows the
  call itself. A valid diagnosis is kept and shown, but the autopilot's own rule decides about
  the incident (`Reply.NotRun`, `Vigilante.Defer`), and it is not reused for another one.
- **It fits in the model.** Over 120,000 characters, the oldest results are shortened
  to their first 600, down to half of that size. If the server says that the conversation does not fit
  (`llm.ErrTooLong`), it is shortened and sent once more. Skills and docs it has read go last, and
  earlier turns' ones stay whole until then. The message the turn starts
  with, what the person said and the results of actions (`llm.Msg.Kept`) stay whole.
- **It tells the AI's failures apart.** `agentloop.Failure` says that the AI's server
  failed (`Server`), ran out of time (`Time`) or gave no valid answer (`Answer`): the
  same question may be answered later. A cancelled call or a conversation that does not
  fit is not one.

A call that cannot run teaches the model what to change. `mcp` says which argument is
wrong and what it accepts, and offers the closest names for a tool, an argument, a
container, a machine or a unit that does not exist.

### Chat

A chat for the person looking at the panel. It is not another door: it uses
**the same tools as MCP**, filtered and run **with the chatting user's scopes**
through `caller.Doer`. Chat routes are person-only.

A turn: the person's message is stored; the model gets a fixed system prompt
(no outside data), the 30 messages before the last question, everything since it, and
the user's tools. The results of earlier turns are shortened. Read-only tools
run as the user and their result goes back to the model.

**The turn belongs to the hub** (`live.go`), not to the request: `POST …/messages`,
`POST /chat/actions/{id}` and `POST …/continue` answer 202 and the turn goes on by itself.
There is one at a time per conversation, held in memory (`Service.live`) and marked in
`chat_conversations.turn_at`. No query runs with a lock of the chat held, and no lock is taken with
rows open: with four connections for the whole hub, either one stops it. The same goes for any
query made while rows or a transaction are open, in every package: read the rows to the end first,
or use the transaction. `store.Open` gives tests a single connection, so there it hangs at once.

- **Following it.** `GET /chat/conversations/{id}` gives the messages, the text so far included,
  and `turn` (`id`, `seq`, `elapsedMs`, `stopping`). Each step then arrives as a `chat-turn` event of
  `/events`, sent only to the pages of its person (`Hub.PublishTo`): `event` is `message`, `delta`,
  `tool`, `confirm`, `error`, `stopping` or `done`. A page applies those with a higher `seq` and reads
  the conversation again when one is missing and each time it connects (`src/lib/chatTurn.ts`).
- **Permissions.** Every tool runs with the scopes of whoever started the turn, looked up again
  at each call. When that person's session has ended (`caller.Caller.SessionID`), the next tool fails.
- **Writing meanwhile.** The message is kept as `queued`, and goes in as the person's after the
  results of the calls under way, before the next request to the model (`Turn.take`). It is part of
  the same turn (`chat_messages.during`): it counts for what the person has named, and does not start
  the count of changes again. An open card is rejected, as when they write after the turn. Every
  change of the chat, with a card or without, goes through `Turn.change`, which does nothing while
  a message waits to be read.
- **Order.** Messages are kept as they come; `history` alone puts them in the order the APIs ask for:
  each call with its result right behind, and then what the person wrote, joined.
- **Stopping** cancels the request to the model and what had not begun. A change already begun
  finishes and its result is kept.
- **A change is written down before it begins** (`Turn.act`), and a card is taken with one
  `UPDATE … WHERE state='pending'` (`Service.claim`), so two pages cannot do it twice. When Farranest
  starts, `Service.Recover` closes the turns it finds marked: a change that had begun becomes
  `interrupted`, because nobody knows whether it was done, and nothing runs again. A person
  presses Continue; after a restart every change of that turn needs a card. A change with no known end
  (`interrupted`: a restart, a turn that broke, the three minutes it has, or `no_answer`, which is what
  the API says of an order that was sent and got no answer, `fleet.NoAnswer`) makes any other on the same
  target need one in the whole conversation (`Service.unsure`), and that card says so. The web says what to look at to find out
  (`whatToLookAt`, `src/lib/chatCard.ts`).
- **Notices.** A turn that waits for a card, or that ends after a minute or more, sends an info
  notice (`chat.confirm`, `chat.done`) unless a page with the chat in view says within 10 seconds
  that it was seen (`POST …/seen`). The text does not say what the conversation is about, because
  channels belong to the whole install.
- **Where it starts from.** `chat.House` puts before the turn's question the date and time, the
  open page and what it shows, the open incidents and what runs on each machine, in at most 2,000
  characters. It reads through `caller.Doer` as the person and goes through `llm.Wrap`. It is not stored
  and does not count as said by the person. As it carries names from outside, a turn that has it does
  without asking only what is in the case.

A change goes through `Judge` («Action classes»). It is **done without asking** when
it is `reversible`, it is the first change of that answer, this message has brought
fewer than three changes without asking (`maxUnasked`; the ones the person approves do not
count), nothing in this turn has already acted on its target, and either the turn has no summary of the house and the conversation
holds no untrusted data, or its target is in the case. The message keeps what was done and its result, and the audit has it as the
user's (`<user> (AI chat)`). It runs with `Caller.Unasked`, so it does not count as
the person's approval: a revert that needs one becomes a card. `audit.Watch` tells the
chat which entry it recorded; if that entry has an undo and the user is an
administrator, the message offers it (`action.undo`, `POST /audit/{id}/undo`).

Any other change **does not run**: Farranest writes a confirmation card from the
tool, its arguments and the names of what their ids stand for (`Verdict.Names`; never model text) and the turn stops; confirming runs it as the
user, offers its undo as above, and the turn continues; cancelling tells the
model the person rejected it. A pending card
expires in 1 h. If the conversation already holds untrusted data, the card says so
(`tainted`). The web sends the open page with each message
(`chat_messages.page`). Model text is shown as text: no HTML, no auto-links.
Conversations are per user (not even an admin sees another's), at most 200 per
user.

### Watchdog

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
   and top memory users). For the first three it adds the report of `diagnose`
   (below). Recent diagnoses of the same monitor go along. If the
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
   and may ask for one different action. At most 3 attempts per incident.
7. If nothing fixed it, the incident keeps the written case: what it read (Farranest's own
   record), what it ruled out and what it would try, with a button to copy it. Farranest sends it nowhere.
8. A failure of the AI itself (`agentloop.Failure`) does not use up the diagnosis: `Retry` asks again
   after 2, 5, 15, 30 and 60 min while the incident is open (`tries` and `retry_at` in
   `incident_diagnoses`), one call for each group that started together. Meanwhile the pilot's rule acts.

With AI off, over the hourly cap or on error, the pilot's rule acts as before.
`internal/exam/README.md` explains how to run cases against a real model.

### House review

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

### Diagnose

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

## Autopilot

Farranest maintains itself; the person gets a digest and approves the
irreversible. `internal/pilot`, with the shared gate in `internal/pilotgate`.

Each action has a mode: `auto` (do it and log it), `ask` (propose it as an
approval) or `never`. A new install starts **paused with every action on
`ask`**: Farranest changes nothing alone until a person turns it on.

| Action | Does | Undo |
|---|---|---|
| `services.accept` | incorporate detected services with sensible checks | remove service and monitors |
| `services.classify` | set icon and group where missing | restore previous |
| `devices.name` | name devices from mDNS/NetBIOS/DNS and vendor | clear the name |
| `thresholds.tune` | relax thresholds and retries that gave false alarms | restore; undone if it happens again in 24 h |
| `updates.patch` | patch and digest updates with the update pipeline | the update's own revert |
| `runbooks.on_alert` | restart the container (with those using its network) or unit when an alert opens | restarting is reversible |
| `guests.start` | start a stopped Proxmox guest that must always run (only the watchdog asks for it) | no |
| `updates.revert` | go back from the update that broke the app (only the watchdog) | no; the run restores the container if going back fails |
| `monitors.fix` | accept the login the app answers (only the watchdog) | restore the statuses; automatic if it does not pass |
| `config.edit` | change a file of the container that fails (`internal/appedit`), prepared by the vigilante; `Locked`, a person always approves it | from the audit log |
| `command.run` | run a command on the machine that fails, proposed by the vigilante or the house review; `Locked`, a person always approves it | none |
| `monitors.archive` | archive services and checks of what no longer exists (a removed container or a vanished proxy route, after 2 min, `GoneAfter`); a container whose service is still in its compose file is stopped, not gone, and stays. What the pilot archived is deleted after 30 days (`ArchivedKeep`; what a person archived, or nobody knows who, stays, and so does a service holding an active check or one someone else archived), only with this action on `auto` and the pilot running, at most 10 per hour apart from the main cap | unarchive; also automatic if it returns |

The actions on an incident (`pilotgate.OnIncident`) are verified by `holds` (`hands.go`): it runs the
incident's monitor and asks for 3 checks in a row passed over 2 min at least, with the
incident closed. The app has 5 min to answer and 15 to keep answering. Two incidents never have an
action running on the same resource, and the pause also stops an action between its decision and its
application (it becomes a proposal).

An action on an incident lives as long as it (`life.go`): `ready` looks once more before applying, whoever
decided. With the incident closed it ends as `skipped`; inside a maintenance window an automatic one goes
back to `awaiting` and `resume` takes it up at the end, if `weighLocked`, the checks of `Decide`, still lets it act
alone. `settle` drops the proposals of closed incidents, at start too; one that several incidents cite passes to the
next one still open. `Vigilante.sweep` runs every 30 seconds: an open incident it took always has a diagnosis under way
or with a retry, a live action, or an end written for it, and is asked again three times at most. `pilotgate.Refused` keeps what a person undid or rejected from being offered or
applied again: within the incident for a restart or a start, for that same change in any incident for
`updates.revert`, `monitors.fix` and `config.edit`.

Limits a person sets and the AI cannot change: nothing destructive or leaving
home exists as a pilot action (the one deletion is the 30-day purge of its own
archives, above); `maxPerHour` (default 10), after which the
pilot stops, alerts once and resumes the next hour (proposals are not piled
up); a global pause; `farranest.pilot=off` on a container; pilot settings are
person-only from the web.

**Loop**: observe (hub events, a pass every 10 min, and one at the inventory
agent's time when it works once a day) → propose (deterministic
rules; the AI only suggests names, icons, groups and the reasoning text, and
only if its server is local unless `allowExternalAI`) → apply if policy, pause
and cap allow (always through `caller.Doer` as system) → verify (pending
verifications live in the table and survive restarts) → log with the reasoning
→ undo and alert if verification fails. Policy, pause and cap are applied in
one place, `pilot.Decide`; flows that already acted alone (accepting services,
patch updates) ask through `pilotgate.Gate`. What a person rejected or undid is
not proposed again for the same target. An action from an AI agent that would
be deferred (cap, already tried, brake) waits for a person instead, and a
notice leads to it.

**Prepared approvals** (`internal/pilot/seen.go`): a proposal records what its
resource was like (`pilot_actions.seen`: image, state and start of a container;
state of a unit or a guest; version of a task). Approving reads it again: if it
changed, the action ends as `skipped` with `ErrChanged` and nothing is applied;
if it can't be read, the proposal stays `awaiting`. A container that keeps
restarting by itself has not changed. `monitors.fix` and `updates.revert`
compare for themselves when they apply.

**Hands off** (`internal/handsoff`, table `hands_off`): a person marks a
service, container, machine or monitor. `Touches` says what a request acts on
and `Marks.Touched` follows it to everything that change reaches (the containers
that need this one, those of a machine, the guests of a node). Three places ask
it: the route wrapper in `httpapi` (keys, agents, the assistant without a card),
`Judge` in `internal/mcp/class.go` (the card of the chat) and the pilot's gate
(`Pilot.weighLocked`: pilot, watchdog, automatic updates). A mutating route it
does not know touches every mark, so a new one asks until somebody maps it, and
`cmd/farranest/coverage_test.go` walks the route table and the tool catalog. A
unit, task, job or backup repository counts as its whole machine.

**Digest**: daily (default 08:00) and weekly by ntfy and webhook
(`pilot.digest`): homelab changes, what the pilot did, what awaits approval,
incidents. Nothing new, nothing sent. Translated with the Settings language.

## Outbound connections

`internal/outbound` is the single gate for connections Farranest starts. Every
destination is registered with its purpose and module; optional ones are
refused while **airgap mode** is on, and each records its last contact. The
Outbound connections page in Settings lists this same registry, so it is not
documentation but what the code uses.

- **Optional** (cut by airgap): weather, image registries, GitHub release
  notes, external AI servers, MCP servers on the internet.
- **Not optional**: destinations the person configured that are theirs (their
  git forge, ntfy, webhook and shoutrrr servers, a Proxmox VE at home; one
  on a public address is optional). Farranest's own heartbeat to
  an external push URL is optional. `outbound.IsLocal` (private, loopback and
  link-local addresses, single-label names, home suffixes such as
  `.home.arpa`, `.lan`, `.local`, `.internal`, and names resolving only to
  private addresses) marks an AI server as local; airgap does not cut local
  servers.
- **Outbound proxy**: the outbound client uses `HTTP_PROXY`, `HTTPS_PROXY`
  and `NO_PROXY` from the environment (`httpproxy.FromEnvironment`), so
  everything leaving home can go through a VPN or proxy. The page shows, per
  destination, whether it goes direct or through which proxy (host:port, no
  credentials). The Claude Code CLI gets the same proxy variables.
- **Monitors are not outbound connections**: Uptime checks go to the person's
  own services, directly, with the transport's proxy set to `nil`, and through
  the Docker API guard described in "Uptime". The exception is the `domain`
  monitor: it asks IANA's RDAP bootstrap file (cached 24 h) and the
  registry's RDAP server (each domain at most every 12 h; an error or a 404
  is not cached and is retried within 1 h) through this registry, as optional
  destinations `rdap:*`. Redirects stay on HTTPS and never reach an
  `IsLocal` host. The name asked is the eTLD+1 under the ICANN part of the
  public suffix list.

Zero telemetry: Farranest never contacts anything that is not in this
registry.

## Localization

Go code writes every user-facing message in English, as a plain fmt format.
`internal/l10n/es_*.go` maps each English format to its Spanish one.
Translation works on rendered text: a message is matched against the formats,
its arguments are recovered and the other language's format is filled with
them. Arguments are translated recursively, which handles wrapped errors
(`"…: %v"`). So nothing that stores messages (incidents, pilot actions, update
steps, audit) needs a message code, and rows stored in Spanish by older
versions still come out in the language asked for. Example catalog entry:

```go
"%s depends on %s": "%s depende de %s",
```

- **Web**: `l10n.Middleware` wraps the API handler and rewrites JSON responses
  and the JSON in SSE `data:` lines for the request's language: the
  `farranest_lang` cookie the web sets, else `Accept-Language`, else English.
  It translates **only the string values under a fixed set of JSON object
  keys that carry server-written messages** (`messageKeys` in
  `internal/l10n/http.go`). A key that is a message in one response and data
  in another (`title`, `reason`, `description`) is asked for by the handler
  that writes it, with `l10n.Keys(r, "title", "edges.label")`. Names
  (`name`, `monitorName`) are translated only after the machine in the
  server's own `<machine> · <what>` shape. Everything else (names, hosts,
  paths, labels, logs, anything a person typed or that comes from outside)
  passes untouched, so a monitor named like a catalog string keeps its name.
  Inside a message, an argument in quotes (`%q`, `"%s"`) is a name and is
  copied as it is; other arguments are translated in turn (wrapped errors).
- **Notices and digests** are translated with `settings.general.language`.
- **MCP and the agent protocol stay English**: nothing parses translated text.
- UI strings are separate (`src/i18n/en.ts`, `src/i18n/es.ts`); every UI
  string exists in both and English is the default.

## Uptime Kuma importer

`internal/kumaimport` reads an Uptime Kuma 2.x database (`kuma.db`) and plans
the monitors, notification channels and maintenance windows Farranest can
create from it. Routes (person-only, `admin`, multipart field `file`, up to
256 MB):

- `POST /api/v1/import/uptime-kuma/preview`: the report of what would be
  created and what has no equivalent; changes nothing.
- `POST /api/v1/import/uptime-kuma`: imports and returns the same report with
  the new ids. One audit entry `import.kuma`.

The upload is untrusted: it is copied to a private temporary file (the
importer never opens a path the person chose), opened read-only and immutable
with the schema untrusted, and only named columns of named tables are read.
A Kuma 1.x database is refused (`kuma_too_old`: Kuma 2 migrates it when it opens
it); anything else that is not Kuma is `not_kuma`.

Mapping:

- **Monitors**: `http`, `keyword` and `json-query` become `http` (a JSONata
  expression is kept only if it is a plain path Farranest can read), `port` →
  `tcp`, `ping`, `dns`, `docker` (the Docker host is ignored, with a note),
  `push` (the token is kept, so the push URL path keeps working; the base URL
  changes). HTTP monitors keep method, body, headers and basic or bearer
  auth; the password, token and credential-looking headers (`secretHeader`)
  are plain in the plan and sealed by the engine when created. Intervals, timeouts and retries are clamped to Farranest's ranges;
  inactive monitors arrive paused; Kuma tags are kept. A group monitor is not
  created: its name becomes a tag of its children. Inverted ("upside down")
  monitors and unsupported types are skipped with the reason. Monitors that
  already exist and push tokens already used are skipped (`duplicate`), so
  importing twice does not duplicate.
- **Notifications** become **shoutrrr** URLs, sealed before storing, for the
  providers that have an equivalent; names already present are skipped.
- **Maintenance** windows become Farranest windows in Kuma's timezone (or
  Farranest's for "same as server"), mapped to the new monitor ids; one-off
  windows that already ended and windows left with no monitors are skipped
  (no monitors would mean every monitor).

Whatever has no equivalent is reported with a reason code, never dropped in
silence. Names in the report come from the file and are untrusted. User
documentation: `website/src/content/docs/migrate-uptime-kuma.md`.

## Security

A summary; `docs/threat-model.md` has the full model (what is protected, who
could attack, trust boundaries, one measure per requirement, accepted risks)
and `SECURITY.md` the reporting policy. Farranest is meant for a trusted home
network and must not be exposed to the internet.

- **Least privilege by process**: the hub runs non-root, read-only, no
  capabilities, and reaches Docker only through filtering socket proxies, one
  per capability; in-place updates and pruning are separate opt-ins. The
  scanner has only `NET_RAW`; the agent has no root by default and a closed
  command set, and runs a command line only with `allow.commands` and a person's approval.
- **Trust that only the machine owner grants**: `units.restartable`,
  `jobs.runnable`, `checks.enabled`, `allow.edit`, `allow.commands` and `compose.roots` live in each machine's `agent.yml`; the
  hub cannot extend them. `tasks.enabled` makes Farranest root on that machine,
  and says so.
- **Agent channel**: pinned ed25519 keys both ways, signed ephemeral key
  exchange, authenticated encryption with strict counters, enrollment token
  sent only after the hub proves its key.
- **Secrets at rest** (ntfy tokens, webhook secrets, shoutrrr URLs, AI keys,
  the OIDC and proxy secrets, registry and forge credentials, the Proxmox VE token secret, HTTP monitors' passwords,
  tokens and secret headers) are sealed with AES-256-GCM
  (`internal/secrets`) with a key derived by argon2id from
  `FARRANEST_SECRET_KEY` (or `_FILE`), 32 bytes recommended, and the field
  name as additional data. At start, `resealSecrets` checks the key against
  the hub's agent identity (a wrong key stops the hub), reseals `v1:` values
  and those of `FARRANEST_SECRET_KEY_PREVIOUS`, and moves credentials found in
  HTTP monitor addresses to sealed basic auth. The API never returns them, only `hasX: true`. restic passwords never
  leave their machine. Compose secrets shown to the AI are masked by value and
  by name.
- **Browser**: strict CSP (`default-src 'self'`, no inline scripts or styles,
  `frame-ancestors 'none'`, `object-src 'none'`), `nosniff`, `X-Frame-Options:
  DENY`, `Referrer-Policy: no-referrer`, `__Host-` session cookie,
  `SameSite=Strict`, CSRF header.
- **One door**: web, API, MCP, chat, runbooks, agents and the autopilot all act
  through the same route guard (scopes, approvals, audit). Destructive actions
  from keys and AI become approvals a person decides; approve/reject are
  person-only.
- **Untrusted data** is marked in MCP (`_meta.untrusted`), in webhooks
  (`untrusted`) and wrapped for models (`llm.Wrap`); AI effects are bound to
  the object of the call and pass the autopilot's policy.
- **Monitors cannot reach the Docker API** (the dial-time guard in
  `internal/uptime`), so a monitor cannot leak container environments.
- **Airgap mode and the outbound registry**: no telemetry; every connection is
  declared.

## Demo and static preview

`FARRANEST_DEMO=1` fills an empty database with a plausible homelab and
replaces real probes with a simulator (`internal/demo`); nothing leaves the
machine. Sign in as `admin` / `farranest-demo`. The chat uses a scripted
provider that calls the real tools. Its outside server is scripted too.

`dist/` also works as static files without the binary: if
`/api/v1/bootstrap` does not answer JSON, the frontend starts an in-browser
mock backend (`src/api/preview.ts`) with the demo data and a banner. In a real
install the API always answers, so it never activates.
