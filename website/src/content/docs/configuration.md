---
title: Configuration
description: Every FARRANEST_* environment variable, the agent.yml options, Docker labels and read-only mode.
---

## Environment variables

Every variable also accepts the form `NAME_FILE=/path`, which reads the value from a file (Docker secrets). `NAME` wins if both are set.

### Hub

| Variable | Default | What it does |
|---|---|---|
| `FARRANEST_SECRET_KEY` | none, required | Key that encrypts stored secrets. At least 16 characters; use 32 random bytes (`openssl rand -base64 32`). Only `FARRANEST_DEMO=1` may start without one. |
| `FARRANEST_ADDR` | `127.0.0.1:8080` | Address to listen on. The Docker image listens on `:8080` inside the container. |
| `FARRANEST_DATA_DIR` | `/data` | Folder of the SQLite database. |
| `FARRANEST_COOKIE_SECURE` | `true` | `false` only to try it over plain HTTP on a LAN. |
| `FARRANEST_TRUSTED_PROXIES` | none | IPs or CIDR networks of your reverse proxies, comma separated. |
| `FARRANEST_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error`. |
| `FARRANEST_DEMO` | `0` | `1` loads demo data and simulates the checks. |
| `FARRANEST_READ_ONLY` | `0` | `1` turns on [read-only mode](#read-only-mode). |

### Docker access

| Variable | Default | What it does |
|---|---|---|
| `FARRANEST_DOCKER_HOST` | `tcp://socket-proxy:2375` | Docker API for reading (also `unix:///path`). |
| `FARRANEST_DOCKER_OPS_HOST` | `tcp://socket-proxy-ops:2375` | Proxy that allows only start, stop and restart. Set but empty: those actions are unavailable. |
| `FARRANEST_DOCKER_PRUNE_HOST` | `tcp://socket-proxy-prune:2375` | Proxy that allows only pruning images and build cache. Set but empty: pruning is unavailable. |
| `FARRANEST_DOCKER_UPDATER_HOST` | `tcp://socket-proxy-updater:2375` | Proxy for in-place updates (compose profile `updater`, off by default). Set but empty: no in-place updates. |

The read proxy also answers `GET /containers/{id}/json`, which includes each container's environment variables, passwords among them. HTTP, TCP and TLS monitors therefore cannot connect to any of these four addresses: such a check fails and says why.

### Agent and scanner

| Variable | Default | What it does |
|---|---|---|
| `FARRANEST_AGENT_SOCKET` | `/run/farranest/agent.sock` | Socket where the agent on the hub's own host pairs by itself. |
| `FARRANEST_SCANNER_SOCKET` | `/run/farranest/scanner.sock` | Socket where `farranest-scanner` connects. |
| `FARRANEST_AGENT_DIST` | `/usr/local/share/farranest/agents` | Agent binaries the hub offers for download when you add a machine. |

### Updates and AI

| Variable | Default | What it does |
|---|---|---|
| `FARRANEST_UPDATES_AUTO` | `patch` | The biggest change applied by itself to a container without update labels: `none`, `digest`, `patch`, `minor` or `major`. `none` only notifies. |
| `FARRANEST_CLAUDE_BIN` | `claude` in `PATH` | Path to your Claude Code binary. See [AI](../ai/#claude-code-bring-your-own-binary). |

### Outgoing proxy

| Variable | What it does |
|---|---|
| `HTTPS_PROXY`, `HTTP_PROXY` | Proxy for outgoing connections: ntfy, webhook, heartbeat, weather, AI. Checks against your own services never use it. |
| `NO_PROXY` | Destinations that go direct, comma separated (`localhost,.home.arpa,10.0.0.0/8`). |

*Settings → Outgoing connections* lists every destination and whether it goes direct or through which proxy (`host:port`, without credentials).

### New-version check

Off by default. When you switch it on (*Settings → Outgoing connections → Check for new Farranest versions*), Farranest asks `https://api.github.com/repos/Farravid/farranest/releases/latest` once a day and, if the release is newer than the running version, shows a small link to its release notes under the sidebar and in *Settings → About*. It never notifies. It appears in the destination list, goes through `HTTPS_PROXY` like the others, and is cut by air-gapped mode.

### Agent environment

The agent reads `agent.yml`, and these variables override it: `FARRANEST_HUB`, `FARRANEST_HUB_KEY`, `FARRANEST_TOKEN`, `FARRANEST_NAME`. The hub also reads `FARRANEST_HOSTNAME` to name its own host.

## agent.yml

Each machine's owner decides it; Farranest cannot change it. The full example is `deploy/agent/agent.example.yml`.

| Key | Default | What it does |
|---|---|---|
| `hub` | none | Address of Farranest. Not needed on the hub's own host. |
| `socket` | `/run/farranest/agent.sock` | Local hub socket. If it exists it wins over `hub`. |
| `hubKey` | none | The hub's key (`ed25519:...`), pinned from the start. Required when the agent reaches the hub over the network: without it the agent does not connect. Over the local socket it is not needed. |
| `token` | none | One-time enrollment token. |
| `name` | hostname | Name Farranest shows. |
| `power` | `auto` | `auto`, `always` (silence raises an alert) or `intermittent` (being off is normal). `auto` decides from the chassis: laptops and desktops are intermittent. |
| `stateDir` | `/var/lib/farranest-agent` | The agent's identity. |
| `interval` | `30` | Seconds between reports. |
| `docker.endpoint` | none | Read-only Docker proxy on this machine. |
| `docker.actions` | none | Proxy that allows start, stop and restart. Empty: those commands are refused here. |
| `units.match` | `[auto]` | systemd units to watch, as globs. `auto` means units listening on a port plus failed ones. |
| `units.restartable` | `[]` | Closed list of `.service` units Farranest may restart. Nothing else, whatever the hub asks. |

After changing `units.restartable`, regenerate the polkit rule. The agent and polkit check the same list:

```sh
sudo farranest-agent polkit -config /etc/farranest/agent.yml \
  | sudo tee /etc/polkit-1/rules.d/50-farranest-agent.rules
sudo systemctl restart farranest-agent
```

### Thresholds

Machine thresholds alert on the average over a window, not on a spike, and go through the same confirmation as uptime checks. Farranest creates these by itself and you change them under *Machines → a machine → Thresholds*:

| Metric | Threshold | Averaged over | Severity |
|---|---|---|---|
| CPU | 90 % | 5 min | warning |
| RAM | 92 % | 10 min | warning |
| Swap | 50 % | 15 min | warning |
| Disk (each mount) | 90 % and 97 % | 15 min | warning, critical |
| CPU temperature | 90 °C | 3 min | critical |
| GPU temperature | 90 °C | 3 min | critical |
| GPU memory | 95 % | 10 min | warning |

## Docker labels

Configure a service without opening the UI:

```yaml
services:
  jellyfin:
    image: jellyfin/jellyfin
    labels:
      farranest.name: "Jellyfin"
      farranest.group: "Media"
      farranest.icon: "jellyfin"
      farranest.url: "https://jellyfin.example.com"
      # farranest.enable: "false"   # Farranest ignores this container
```

Without labels, Farranest uses the compose service name, the project as the group, the image name as the icon and the first published port as the address.

### Update labels

Update checking is off until you switch it on (*Settings → Update policy*), because asking Docker Hub or GHCR for new versions is an outgoing connection. Air-gapped mode cuts it again.

```yaml
labels:
  farranest.update.strategy: semver      # digest | semver | pattern | pinned
  farranest.update.constraint: "^2"      # ~1.2.3, ^1.2, ">=1.2 <2", 1.2.x
  farranest.update.pattern: '^\d+\.\d+-alpine$'
  farranest.update.auto: patch           # none | digest | patch | minor | major
  farranest.update.min-age: "3"          # minimum age in days
```

Without labels Farranest picks a strategy from the tag: `latest` follows the digest, `v2.2.3` follows semver `^2.2.3`, a database's `16.4` follows patches only, and an image pinned by `@sha256:` is never touched. Labels from What's Up Docker (`wud.watch`, `wud.tag.include`, `wud.tag.transform`, `wud.trigger.include`) are read too, so a homelab coming from WUD keeps its settings.

A version is not applied on its own until it is a few days old, and only inside a time window (03:00 to 06:00 by default).

## Watch a cron job or a backup

Create a **push** check and call its URL when the job finishes:

```sh
restic backup /data && curl -fsS "https://farranest.example.com/api/v1/push/<token>?msg=ok"
# or report a failure:
curl -fsS "https://farranest.example.com/api/v1/push/<token>?status=down&msg=out+of+space"
```

If nothing arrives within the interval plus the grace period (5 minutes by default), it counts as a failure and goes through the same confirmation as any other check.

## Read-only mode

To run Farranest against real data with no ability to change anything:

```yaml
    environment:
      FARRANEST_READ_ONLY: "1"
```

Remove `socket-proxy-ops`, `socket-proxy-prune` and `socket-proxy-updater` from the compose file, with their `depends_on` entries. With the mode on:

- Farranest ignores the three action proxies and uses only the read proxy.
- The API answers `403 read_only` to start, stop and restart, restarting systemd units, pruning Docker, applying or reverting updates and opening a fix PR. That holds for everyone who asks: a person, an API key, MCP, the chat, an ntfy approval or Farranest itself.
- Runbooks can only be simulated (`dryRun`).
- The autopilot never updates or runs runbooks.
- Updates can be searched for, never applied.

Discovery, uptime checks, alerts, agent metrics, the network scan and the map keep working.
