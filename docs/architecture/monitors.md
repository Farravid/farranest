# Monitors and the state machine

Code: `internal/uptime`, `internal/netcheck`.

## Monitor types

| Type | Checks |
|---|---|
| `http` | Request with `method`, `headers`, `body` and `auth` (basic or bearer; `authSecret` and secret headers sealed by `Engine.Seal`, opened only by `Checker.Reveal`, blank in every `View`; a blank or unchanged secret keeps the stored one, a new origin (scheme, host, port or `Host` header) needs it typed again: `secret_needed`; a secret of another auth kind is not reused; `Authorization` and secret headers are dropped on a redirect to another scheme, host or port; GET and HEAD send no body; see `internal/uptime/request.go`). Status code range, `degradedCodes` (e.g. 429/503 → degraded), keyword present/absent, JSON path value, login walls and unexpected cross-host redirects, certificate validity unless `ignoreTls`. |
| `tcp` | Connect to `host:port`. |
| `tls` | Certificate expiry with `tlsWarnDays`. |
| `domain` | Registration expiry over RDAP (`internal/uptime/domain.go`): degraded at `domainWarnDays` (30) with a second notice at 7 days (`Observation.Stage`), down once expired. No RDAP for the TLD, no `expiration` event, registry unreachable or airgap: inconclusive, so the monitor stays `unknown` with the reason. |
| `dns` | A, AAAA, CNAME, MX, TXT, NS record against `dnsServer`, optional expected value. |
| `ping` | Unprivileged ICMP. |
| `docker` | Container state (see [Containers](#containers-stopped-versus-removed)). |
| `push` | A service calls `/api/v1/push/{token}`; silence for `interval + grace` counts as one failure. |

System monitors, created and owned by Farranest (`system: true`): `machine`,
`threshold`, `smart`, `job`, `units`, `proxies` and `pve` (see [proxmox.md](proxmox.md)). They share the same state
machine.

HTTP, TCP, TLS and DNS monitors (the latter when they have their own
`dnsServer`) connect directly (no proxy, see
[outbound.md](outbound.md)) through `Checker.dialer()`, whose `Control` hook refuses at
connect time any address that is one of Farranest's Docker API endpoints
(`internal/netcheck/dockerguard.go`, `Checker.Forbidden`, wired in
`cmd/farranest/main.go` with the read, ops, prune and updater proxies). The read
proxy answers `GET /containers/{id}/json`, which includes every container's
environment; a monitor that could reach it would expose those values in its
history. Checking the resolved address at dial time, not the URL when saved,
also covers redirects and DNS names that change.

## Checks from a machine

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

## The state machine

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
  `retryInterval` of the last one is shown but neither counted nor stored, one
  that counts brings the next scheduled check forward to its retry, and
  a result for a configuration that changed meanwhile is not applied.
- **Farranest's own network.** Before counting a network/DNS failure, the
  engine checks Farranest's connectivity: `general.selfCheckTarget` or, without
  one, a ping to the gateway, which counts only if it has answered before (many
  routers drop pings). It is pinged every five minutes, and the one that
  answered is kept in `kv` (`uptime.gateway`), because Farranest may start
  before the router. The gateway is the one the agent of the hub's machine last
  gave (`fleet.LocalNetwork`, read from the database because the engine starts
  before the fleet); if that agent has no route at the moment, the one in `kv`.
  Without an agent it is the hub's own default route (`uptime.DefaultGateway`),
  which in a bridge network is Docker: it always answers, so a router that is off
  goes unnoticed and `selfCheckTarget` is needed. The scanner does not report a
  gateway. It is forgotten when it has not answered for an hour
  (`gatewaySilence`: a router may be restarting or off) and an HTTP, TCP, ping
  or TLS check of another machine goes well (`SelfCheck.Reached`);
  a service on Farranest's own machine proves nothing, nor does a container that
  shares a Docker network with it (`leavesMachine`). If Farranest is isolated the observation is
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
- **Flapping.** More than `FlapThreshold` changes in `FlapWindow` set
  `flapping`: one "unstable" notice, then silence until the state holds for
  `FlapWindow`, then the final state is notified.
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

## Containers: stopped versus removed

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
not "all removed". The autopilot archives what stays gone (see
[autopilot.md](autopilot.md)).

## Time series

Raw heartbeats are kept 48 h. A compactor aggregates into rollups of 15 min
(30 days) and 1 h (1 year): min/avg/max latency and counts per status. Machine
metrics reuse the scheme. History queries pick the resolution from the range
(24h → 1m, 7d → 15m, 30d → 1h, 1y → 1d). Soft-deleted monitors are purged
after 30 days.

