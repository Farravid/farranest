# Farranest architecture

Farranest is a self-hosted dashboard for a homelab. One Go process, the hub,
serves the web UI, the API and the MCP server, checks services, sends notices
and runs updates and AI agents; an agent on each machine reports to it. State is
in SQLite. It is meant for a trusted home network, never exposed to the
internet.

This file holds what every change needs: the processes, the rules for all code
and [which file to read](#what-to-read) for the part you change. Each file in
`docs/architecture/` says how one subsystem works today and why. The threat
model is `docs/threat-model.md`, the reporting policy `SECURITY.md`, user
documentation is in `website/`, and history in `CHANGELOG.md`.

When a document and the code disagree, the code is right and the document needs
a fix in the same PR.

## What to read

Read the row of what you change, and the rows of what it calls into.

| You change | Code | Read |
|---|---|---|
| Monitors, checks, incidents, maintenance windows, history | `internal/{uptime,netcheck}`, `src/pages/{Uptime,MonitorEditor,MonitorList,Maintenance}.tsx` | [monitors.md](docs/architecture/monitors.md) |
| The YAML configuration file | `internal/configfile`, `src/pages/ConfigFile.tsx` | [config-file.md](docs/architecture/config-file.md) |
| Notices, quiet hours, webhooks, the monthly report | `internal/{notify,report}`, `src/pages/SettingsNotify.tsx` | [notifications.md](docs/architecture/notifications.md) |
| The public status page | `internal/statuspage`, `src/pages/SettingsStatusPage.tsx` | [status-page.md](docs/architecture/status-page.md) |
| Discovered services, proxy routes, Home cards | `internal/{discovery,proxy,hostscan,catalog}`, `src/pages/Home.tsx` | [discovery.md](docs/architecture/discovery.md) |
| Machine metrics, thresholds, containers, units, SMART, egress | `internal/{agent,fleet,containers}`, `src/pages/Machines.tsx` | [machines.md](docs/architecture/machines.md) |
| The connection with an agent: enrollment, commands, limits | `internal/agentproto`, `src/pages/Machines.tsx`, `cmd/farranest-agent`, `deploy/agent` | [agent-channel.md](docs/architecture/agent-channel.md) |
| Proxmox VE | `internal/proxmox`, `src/pages/SettingsProxmox.tsx` | [proxmox.md](docs/architecture/proxmox.md) |
| LAN devices | `internal/{scanner,network,oui}`, `src/pages/Network.tsx`, `cmd/farranest-scanner` | [network-scanner.md](docs/architecture/network-scanner.md) |
| Container updates: strategy, risk, pipeline, git forges, in place | `internal/{updates,upd,ai,versions,registry,releasenotes,gitops,inplace}`, `src/pages/{Updates,SettingsUpdatePolicy}.tsx` | [updates.md](docs/architecture/updates.md) |
| Updates through a compose file on its machine, data snapshots | `internal/hostcompose`, `src/pages/Updates.tsx` | [host-compose.md](docs/architecture/host-compose.md) |
| Editing an app's files | `internal/{appedit,maskedit}`, `internal/agent/edit*.go` | [app-files.md](docs/architecture/app-files.md) |
| Running a command a person approves | `internal/{agent,fleet,pilot}/command*.go`, `src/components/CommandCard.tsx` | [commands.md](docs/architecture/commands.md) |
| Backup jobs, system updates, tasks | `internal/{agent,fleet}/{jobs,tasks}.go`, `src/pages/{Tasks,SystemUpdates,Backups}.tsx` | [jobs-and-tasks.md](docs/architecture/jobs-and-tasks.md) |
| restic repositories and backup plans | `src/pages/{Backups,Repos}.tsx` | [restic.md](docs/architecture/restic.md) |
| Routes, API conventions, Prometheus, approvals of a key | `internal/{httpapi,caller,audit}`, `src/pages/{SettingsApi,Activity}.tsx` | [api.md](docs/architecture/api.md) |
| Remediation attempts, runbooks | `internal/runbooks`, `src/pages/Runbooks.tsx` | [remediation.md](docs/architecture/remediation.md) |
| Backup and restore of Farranest itself | `internal/backup` | [self-backup.md](docs/architecture/self-backup.md) |
| Sign-in, scopes, API keys, sealed secrets, settings storage | `internal/{auth,secrets,settings}`, `src/pages/{Auth,Settings}.tsx` | [auth.md](docs/architecture/auth.md) |
| MCP tools and their action classes | `internal/{mcp,search}` | [mcp.md](docs/architecture/mcp.md) |
| AI connections, agent profiles, prompts, the agent loop | `internal/{llm,perfiles,agentes,agentloop,schedule}`, `src/pages/{AiConnections,Agents}.tsx` | [ai.md](docs/architecture/ai.md) |
| The chat | `internal/chat`, `src/components/Chat.tsx`, `src/lib/chat*.ts` | [chat.md](docs/architecture/chat.md) |
| Skills, docs search, memory notes | `internal/{knowledge,memory}`, `src/pages/{Skills,Memory}.tsx` | [knowledge.md](docs/architecture/knowledge.md) |
| MCP servers a person adds, redaction of what goes out | `internal/{outside,redact}`, `src/pages/OutsideTools.tsx` | [outside-tools.md](docs/architecture/outside-tools.md) |
| Incident diagnosis, the daily house review, `diagnose` | `internal/{vigilante,housereview,diagnose}`, `src/pages/HouseReview.tsx`, `src/components/Diagnose.tsx` | [watchdog.md](docs/architecture/watchdog.md) |
| The homelab fact graph and its diagrams | `internal/{homelab,diagrams,archify}`, `src/pages/Map.tsx`, `cmd/farranest-archify` | [homelab-map.md](docs/architecture/homelab-map.md) |
| What Farranest does alone, hands-off marks, the review summary | `internal/{pilot,pilotgate,handsoff,own,review}`, `src/pages/Pilot.tsx`, `src/components/HandsOff.tsx` | [autopilot.md](docs/architecture/autopilot.md) |
| Any connection Farranest starts | `internal/{outbound,newversion}` | [outbound.md](docs/architecture/outbound.md) |
| Server messages and their Spanish | `internal/l10n`, `src/i18n/` | [localization.md](docs/architecture/localization.md) |
| The Uptime Kuma importer | `internal/kumaimport`, `src/pages/SettingsImport.tsx` | [kuma-import.md](docs/architecture/kuma-import.md) |
| The web app's structure, SSE, widgets, demo mode | `internal/{events,overview,widgets,demo}`, `src/` (`api/`, `components/`, `lib/`, `styles/`) | [web.md](docs/architecture/web.md) |
| The image, compose file, socket proxies, SQLite, environment variables | `internal/{config,store,dockerapi,proxycheck}`, `cmd/`, `Dockerfile`, `docker-compose.yml`, `deploy/` | [runtime.md](docs/architecture/runtime.md) |

Some changes always cross files:

- **A route**: [api.md](docs/architecture/api.md), and the coverage rule of
  [mcp.md](docs/architecture/mcp.md#action-classes), because each route needs an
  MCP tool or a written reason not to have one.
- **A monitor type or incident kind**: [monitors.md](docs/architecture/monitors.md),
  the `kind` list of [notifications.md](docs/architecture/notifications.md), and
  [localization.md](docs/architecture/localization.md) for its messages.
- **A setting**: [auth.md](docs/architecture/auth.md) for who may write it and
  how a secret is sealed, [web.md](docs/architecture/web.md) for its page, and
  [localization.md](docs/architecture/localization.md) for its messages.
- **A command of the agent**: [agent-channel.md](docs/architecture/agent-channel.md)
  for the closed list and what an older agent answers.

What each package does is in its package comment (`go doc ./internal/<name>`).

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
| `farranest-archify` (`cmd/farranest-archify`) | Compose profile `map`. No network, no capabilities, read-only root, UID 65532; a Unix socket shared with the hub. | Renders the diagrams of the homelab map ([homelab-map.md](docs/architecture/homelab-map.md)). |
| `farranest-agent` (`cmd/farranest-agent`) | Native systemd unit (preferred) or container. Reads `/proc`, `/sys`, D-Bus, the journal; optional Docker group, SMART capabilities, polkit rules for tasks. | Metrics, containers, units, backups, packages, tasks and restic repositories of one machine. Answers a closed set of commands. On Windows it is a service under a virtual account that only measures. |

## Rules for all code

- **One door.** Web, API, MCP, chat, runbooks, AI agents and the autopilot act
  through the same route guard (scopes, approvals, audit). In-process code acts
  through `Server.Do` ([api.md](docs/architecture/api.md#one-door)).
- **Outbound connections** go through `internal/outbound`, each destination
  declared; there is no telemetry. Monitors are the exception
  ([outbound.md](docs/architecture/outbound.md)).
- **Outside text is data.** It is wrapped with `llm.Wrap` for a model and marked
  `untrusted` in MCP and webhooks ([ai.md](docs/architecture/ai.md#untrusted-data)).
- **Secrets** are sealed at rest and the API returns only `hasX: true`
  ([auth.md](docs/architecture/auth.md#secrets-and-browser-headers)).
- **What a machine allows is its owner's.** `units.restartable`,
  `jobs.runnable`, `checks.enabled`, `allow.look`, `allow.edit`, `allow.commands` and
  `compose.roots` live in that machine's `agent.yml`; the hub cannot extend them.
- **Never query while rows or a transaction are open**: read the rows to the end
  first, or use the transaction. The whole hub has four connections, so this can
  stop it. `store.Open` gives tests a single connection, so there it hangs at
  once.
- **Server messages** are written in English as plain fmt formats, each with its
  Spanish in `internal/l10n/es_*.go`
  ([localization.md](docs/architecture/localization.md)).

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

## Extension interfaces

Adding an integration means implementing one of these; the rest of the system
picks it up.

- `discovery.Provider`: a source of services.
- `proxy.Source`: the routes of one reverse proxy, built by `proxy.New` for a
  `Kind`. It never returns a partial list: on error the caller keeps the
  previous one.
- `widgets.Widget`: a dashboard widget. Its destinations appear in Outbound
  connections.
- `notify.Channel`: a notification channel, with its own queue and retries so a
  dead one does not delay the others.
- `gitops.Forge`: the part of a git host's API that updates through git need.
- `llm.Provider`: a model backend. `perfiles.Runner`: an AI agent call.
- `internal/upd`: the interfaces the update orchestrator sees (`Registry`,
  `NotesFetcher`, `Assessor`, `GitOps`, `HostCompose`, `InPlace`).
