---
title: Configuration
description: Every FARRANEST_* environment variable, the agent.yml options, Docker labels and read-only mode.
---

## Environment variables

Every hub variable in the *Hub*, *Docker access*, *Agent and scanner* and `FARRANEST_UPDATES_AUTO` rows below also accepts the form `NAME_FILE=/path`, which reads the value from a file (Docker secrets). `NAME` wins if both are set. The example compose file passes the secret key this way, as `FARRANEST_SECRET_KEY_FILE`.

### Hub

| Variable | Default | What it does |
|---|---|---|
| `FARRANEST_SECRET_KEY` | none, required | Key that encrypts stored secrets. At least 16 characters; use 32 random bytes (`openssl rand -base64 32`). A key shorter than 32 characters still works, and the log asks you to change it. Only `FARRANEST_DEMO=1` may start without one. |
| `FARRANEST_SECRET_KEY_PREVIOUS` | empty | Only while changing the key: the old key. At start, Farranest re-encrypts every stored secret with the new one. Remove it after that start. |
| `FARRANEST_ADDR` | `127.0.0.1:8080` | Address to listen on. The Docker image listens on `:8080` inside the container. |
| `FARRANEST_STATUS_ADDR` | `127.0.0.1:8081` | Address of the [public status page](../status-page/), open only while the page is on. It must differ from `FARRANEST_ADDR`: with the same port the panel starts and the page stays closed, with the reason in its settings. The Docker image uses `:8081` inside the container. |
| `FARRANEST_DATA_DIR` | `/data` | Folder of the SQLite database. |
| `FARRANEST_COOKIE_SECURE` | `true` | `false` only to try it over plain HTTP on a LAN. |
| `FARRANEST_TRUSTED_PROXIES` | none | IPs or CIDR networks of your reverse proxies, comma separated. Prefer the proxy's own IP: every trusted address can set `X-Forwarded-For`. A network, rather than a single IP, logs a warning at start. |
| `FARRANEST_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error`. |
| `FARRANEST_DEMO` | `0` | `1` loads demo data and simulates the checks. |
| `FARRANEST_CONFIG_PATH` | none | YAML file with monitors and alert settings. See [Configuration as code](../configuration-as-code/). |
| `FARRANEST_READ_ONLY` | `0` | `1` turns on [read-only mode](#read-only-mode). |

### Docker access

| Variable | Default | What it does |
|---|---|---|
| `FARRANEST_DOCKER_HOST` | `tcp://socket-proxy:2375` | Docker API for reading (also `unix:///path`). |
| `FARRANEST_DOCKER_OPS_HOST` | `tcp://socket-proxy-ops:2375` | Proxy that allows only start, stop and restart. Set but empty: those actions are unavailable. |
| `FARRANEST_DOCKER_PRUNE_HOST` | `tcp://socket-proxy-prune:2375` | Proxy that allows only pruning images and build cache (its rules are in `deploy/socket-proxy/prune.cfg`). Set but empty: pruning is unavailable. |
| `FARRANEST_DOCKER_UPDATER_HOST` | `tcp://socket-proxy-updater:2375` | Proxy for in-place updates (compose profile `updater`, off by default). Set but empty: no in-place updates. |

The read proxy also answers `GET /containers/{id}/json`, which includes each container's environment variables, passwords among them. HTTP, TCP and TLS monitors therefore cannot connect to any of these four addresses: such a check fails and says why.

### Agent, scanner and map renderer

| Variable | Default | What it does |
|---|---|---|
| `FARRANEST_AGENT_SOCKET` | `/run/farranest/agent.sock` | Socket where the agent on the hub's own host pairs by itself. |
| `FARRANEST_SCANNER_SOCKET` | `/run/farranest-scanner/scanner.sock` | Socket where `farranest-scanner` connects. |
| `FARRANEST_ARCHIFY_SOCKET` | `/run/farranest-archify/archify.sock` | Socket of the optional `farranest-archify` container that draws the [homelab map](../homelab-map/) (compose profile `map`). |
| `FARRANEST_AGENT_DIST` | `/usr/local/share/farranest/agents` | Agent binaries the hub offers for download when you add a machine. |

### Updates and AI

| Variable | Default | What it does |
|---|---|---|
| `FARRANEST_UPDATES_AUTO` | `patch` | The biggest change applied by itself to a container without update labels: `none`, `digest`, `patch`, `minor` or `major`. `none` only notifies. |
| `FARRANEST_CLAUDE_BIN` | `claude` in `PATH` | Path to your Claude Code binary. See [Claude Code](../ai-connections/#claude-code-bring-your-own-binary). |

### Outgoing proxy

| Variable | What it does |
|---|---|
| `HTTPS_PROXY`, `HTTP_PROXY` | Proxy for outgoing connections: alert channels, heartbeat, image registries, release notes, your git host, weather, AI and the new-version check. Checks against your own services never use it. |
| `NO_PROXY` | Destinations that go direct, comma separated (`localhost,.home.arpa,10.0.0.0/8`). |

*Settings → Outgoing connections* lists every destination and whether it goes direct or through which proxy (`host:port`, without credentials).

**Air-gapped mode**, on the same page, cuts every optional destination: weather, image registries, release notes, hosted AI models, the heartbeat and the new-version check. What you configured as yours keeps working: ntfy, the webhook, shoutrrr channels, your git host and an AI server on your own network.

### New-version check

Off by default. When you switch it on (*Settings → Outgoing connections → Check for new Farranest versions*), Farranest asks `https://api.github.com/repos/Farravid/farranest/releases/latest` once a day and, if the release is newer than the running version, shows a small link to its release notes under the sidebar and in *Settings → About*. It never notifies. It appears in the destination list, goes through `HTTPS_PROXY` like the others, and is cut by air-gapped mode.

### Agent environment

The agent reads `agent.yml`, and these variables override it: `FARRANEST_HUB`, `FARRANEST_HUB_KEY`, `FARRANEST_TOKEN`, `FARRANEST_NAME`. The hub also reads `FARRANEST_HOSTNAME` to name its own host.

## Changing the secret key

Farranest derives its encryption key from `FARRANEST_SECRET_KEY` and binds each stored secret to the setting it belongs to. If the key is wrong, the hub does not start: it would otherwise lose the secrets and the identity its agents know it by.

To change the key, for example because it is shorter than 32 characters:

1. Generate a new one: `openssl rand -base64 32`.
2. Put the new key in `FARRANEST_SECRET_KEY` and the current one in `FARRANEST_SECRET_KEY_PREVIOUS` (or `_FILE`).
3. Start Farranest once. It re-encrypts every stored secret with the new key, and agents keep working.
4. Remove `FARRANEST_SECRET_KEY_PREVIOUS` and keep the new key with your backups.

Self-backups made before the change still need the old key to restore.

The first start of version 1.0 re-encrypts the secrets of earlier versions in the same way, with the same key and without any step from you.

## agent.yml

Each machine's owner decides it; Farranest cannot change it. It is `/etc/farranest/agent.yml` on Linux and `C:\Program Files\Farranest\data\agent.yml` on Windows. The full example is `deploy/agent/agent.example.yml`.

On Windows only `hub`, `hubKey`, `token`, `name`, `power`, `stateDir` and `interval` have any effect, because the agent [only measures](../add-machines/#on-a-windows-machine).

| Key | Default | What it does |
|---|---|---|
| `hub` | none | Address of Farranest. Not needed on the hub's own host. |
| `socket` | `/run/farranest/agent.sock` | Local hub socket. If it exists it wins over `hub`. |
| `hubKey` | none | The hub's key (`ed25519:...`), pinned from the start. Required when the agent reaches the hub over the network: without it the agent does not connect. Over the local socket it is not needed. |
| `token` | none | One-time enrollment token. |
| `name` | hostname | Name Farranest shows. |
| `power` | `auto` | `auto`, `always` (silence raises an alert) or `intermittent` (being off is normal). `auto` decides from the chassis: laptops and desktops are intermittent. With either value, a machine that shuts down or restarts normally, or whose agent is stopped, tells Farranest first and counts as off, without an alert. So does a Windows machine that suspends. |
| `stateDir` | `/var/lib/farranest-agent`; on Windows, `state` next to `agent.yml` | The agent's identity. |
| `interval` | `30` | Seconds between reports. |
| `allow.look` | `true` | Lets Farranest [look inside this machine](../security/#what-farranest-reads-inside-a-machine) to find out why something fails: logs, processes, disks, units, ports and the configuration files of apps. It only reads, and the agent hides the secrets it recognises. `false` refuses all of it. |
| `allow.edit` | `false` | Lets Farranest [change the compose file, `.env` and configuration files of apps](../security/#changing-an-apps-files) in the folders of `compose.roots`, and bring the app up again. It needs `allow.look`, and [some setup on the machine](../add-machines/#changing-the-apps-files). |
| `allow.commands` | `false` | Lets Farranest [run, as root, the commands that an administrator approves](../security/#commands-you-approve) one by one. After changing it, [write the polkit rule again](../add-machines/#running-commands-you-approve). |
| `docker.endpoint` | none | Read-only Docker proxy on this machine. |
| `docker.actions` | none | Proxy that allows start, stop and restart. Empty: those commands are refused here. |
| `units.match` | `[auto]` | systemd units to watch, as globs. `auto` means units listening on a port plus failed ones. |
| `units.restartable` | `[]` | Closed list of `.service` units Farranest may restart. Nothing else, whatever the hub asks. |
| `jobs.backup`, `jobs.update` | `[]` | Extra services (globs) to report as backups or system updates, on top of the ones recognised by name. See [Backups](../backups/). |
| `jobs.ignore` | `[]` | Services never reported. |
| `jobs.runnable` | `[]` | Closed list of services Farranest may start with **Run now**. |
| `tasks.enabled` | `false` | Lets Farranest create, change and delete its scheduled tasks and restic plans here. They run as root, so the hub is root on this machine; the polkit rule then also lets the agent start and stop any unit, and `units.restartable` and `jobs.runnable` no longer limit it. Set by `install.sh --tasks`. |
| `checks.enabled` | `false` | Lets Farranest make monitor checks (HTTP, TCP, ping and DNS) [from this machine](../monitors/#check-from-another-machine). A compromised hub could use it to send requests to this machine's loopback and networks. The agent runs at most 8 checks at once, 120 seconds each, and never returns the response. Set by `install.sh --checks`. |
| `compose.roots` | `[]` | Folders whose compose files and `.env` Farranest may edit to update third-party apps, and where it may run `docker compose pull` and `up` for one service. A compose file may be a symbolic link if its target is also inside one of these folders. Empty: refused. The agent then needs the `docker` group, which is equivalent to root on that machine. |
| `compose.docker` | `docker` | The `docker` CLI with the compose plugin. |

After changing `units.restartable` or `jobs.runnable`, regenerate the polkit rule. The agent and polkit check the same list:

```sh
sudo farranest-agent polkit -config /etc/farranest/agent.yml \
  | sudo tee /etc/polkit-1/rules.d/50-farranest-agent.rules
sudo systemctl restart farranest-agent
```

### Thresholds

Machine thresholds alert on the average over a window, not on a spike, and go through the same confirmation as uptime checks. Farranest creates these by itself and you change them under *Infrastructure → Machines → a machine → Thresholds*:

| Metric | Threshold | Averaged over | Severity |
|---|---|---|---|
| CPU | 90 % | 5 min | warning |
| RAM | 92 % | 10 min | warning |
| Memory pressure | 10 % | 10 min | warning |
| Swap, only where memory pressure isn't measured | 50 % | 15 min | warning |
| Disk (each mount) | 90 % and 97 % | 15 min | warning, critical |
| CPU temperature | 90 °C | 3 min | critical |
| GPU temperature | 90 °C | 3 min | critical |
| GPU memory | 95 % | 10 min | warning |

Memory pressure is the share of the time in which some task is stopped waiting for memory. Linux measures it (kernel 4.20 or later, with [PSI](https://docs.kernel.org/accounting/psi.html) enabled). It tells a machine that is short of memory from one that only has swap in use: the kernel moves pages nobody asks for to swap and leaves them there, so swap can stay full with RAM to spare.

A machine that sends its memory pressure gets that threshold and not the one on swap. On Windows, on a kernel without PSI and with an older agent, Farranest watches swap instead. When a machine starts sending it, for example after its agent is updated, the swap threshold Farranest had created is replaced once, and the change is noted in the audit log. If you had changed that swap threshold in any way, it stays. The opposite also happens: after an hour of reports without memory pressure, for example because an older agent was installed again, a pressure threshold nobody has changed gives way to the one on swap. In both directions, the maintenance windows and dependent monitors that named the old threshold name the new one.

The page edits thresholds and turns them on and off; it doesn't add them. To add one, such as swap on a machine that measures memory pressure, use `PUT /api/v1/machines/{id}/thresholds` as an administrator or the MCP tool `set_thresholds`. Both replace the whole list, so read it first and send it back with the new one included.

Two cases where the pressure doesn't mean that the machine is short of RAM:

- **A container at its own memory limit.** When a container reaches its `mem_limit`, its waits count in the pressure of the whole machine, even with RAM free. What solves it is raising that limit or reducing what the container uses, not adding RAM.
- **An LXC container with lxcfs older than 7.0.** Its `/proc/pressure/memory` is the host's, so it reports the pressure of the whole host.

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
      farranest.login: "Authelia"   # the app signs you in with it (OIDC)
      # farranest.check: "http://jellyfin:8096/health"   # what Farranest checks, if not the link
      # farranest.port: "8096"      # the web port, if Farranest picks the wrong one
      # farranest.pilot: "off"      # the autopilot leaves this container alone
      # farranest.enable: "false"   # Farranest ignores this container
```

Without labels, Farranest uses the compose service name, the project as the group and the image name as the icon. For the web port it takes the first published one of 80, 443, 8080, 8443, 3000, 8000, 8081 and 8888, else the first published port that is not a known non-web port (SSH, mail, DNS, databases and similar). Every container also gets a monitor on its state; one without a web port gets a TCP check instead of an HTTP one.

| Label | What it sets |
|---|---|
| `farranest.name` | The name on the card. |
| `farranest.group` | The group the card appears under on Overview. Several apps can share one. It does not join containers into one app: Farranest takes the app of a container from its compose project, or from the container's name without one. |
| `farranest.icon` | The icon on the card: the name of an app whose logo Farranest includes. For any other picture, [upload your own](#your-own-image-on-a-card). |
| `farranest.url` | The link on the card, and what Farranest checks. |
| `farranest.check` | What Farranest checks instead of the link. |
| `farranest.port` | Which published port is the web interface. |
| `farranest.login` | The sign-in service the app itself uses, such as `"Authelia"`, for the [padlock on the card](../reverse-proxy/#say-how-an-app-signs-you-in), up to 40 characters. `"none"`: no padlock, whatever the proxy asks. It changes nothing else. |
| `farranest.pilot` | `"off"`: the autopilot leaves the container alone. |
| `farranest.enable` | `"false"`: Farranest does not add the container to Overview. |

Farranest reads `farranest.name`, `farranest.group` and `farranest.icon` once, when it first detects the container. Changing them later does not change the card: edit the service instead. `farranest.login` is different: Farranest follows it on every card. If the app already has a card from its reverse proxy route, that card stays as it is and takes the container, so those three labels do not apply to it. Neither do `farranest.url`, `farranest.check` and `farranest.port`: the card keeps the address of the route and the check it had. Edit the service or its monitor to change them.

The HTTP checks Farranest creates count any answer from 200 to 499 as up, except 404: an app that asks for a sign-in answers 401, but a proxy that has lost the route to an app answers 404. A 5xx answer is a failure too, except 503, which shows as degraded, like 429. If your app answers 404 at `/`, set `farranest.check` to an address where it answers something else, or change the codes in the monitor.

`farranest.url` is both the link on the card and what Farranest checks. If a login or an address list in front of the app answers instead of the app, set `farranest.check` to an address Farranest can reach from its container, such as the app's health page (`http://`, `https://`, or `tcp://host:port` for a plain connection), or to `"false"` for no such check: the container's monitor still watches it. Farranest reads it when it adds the service. To change the check of a service that is already there, edit its monitor.

An app under *Detected* that Farranest has not found for 7 days leaves the list. It comes back if Farranest finds it again.

Farranest lists itself as a service too, with the first address it has: its route in your [reverse proxy](../reverse-proxy/#let-farranest-read-your-proxy), the `farranest.url` label of its container, or the public address in *Settings → General*. It has no check, because it could not tell you that it is down itself: use another tool for that. Its helper containers (the socket proxies, the scanner) stay out. To leave Farranest out as well, dismiss it under *Detected*, archive its card, or set `farranest.enable: "false"` on its container; that hides its proxy route as well.

Farranest finds its own container by the host name Docker gives it, or by the `farranest.self` label. If you set a `hostname` for it and run two Farranests on the same Docker, it cannot tell which one it is and lists neither.

### Your own image on a card

If Farranest has no logo for an app, or you prefer another one, give its card your own image. On Overview, open the menu of the service, choose **Edit**, and under *Your own image* choose **Upload image**. It takes the place of the icon on Overview and in the command palette. **Remove** goes back to the icon. Both can be undone from the audit log, and both need the `admin` permission.

The image can be an SVG, PNG, JPEG or WebP file of up to 256 KB. Farranest recognizes the format by the content of the file, not by its name. It keeps the image in its database, so it is part of [every copy](../farranest-backup/), and deletes it with the service. When you change or remove an image, the previous one stays in the audit log, and so in the copies too, so that the change can be undone.

An SVG file can carry scripts and links to other sites. Farranest does not change the file: the card shows it as a picture, which runs and loads nothing, and opening the image at its own address downloads it instead of showing it. The downloaded file is the original, so open it only if you trust where it came from.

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

Without labels Farranest picks a strategy from the tag: `latest` follows the digest, `v2.2.3` follows semver `^2.2.3`, a database's `16.4` follows patches only, and an image pinned by `@sha256:` is never touched. Labels from What's Up Docker (`wud.watch`, `wud.tag.include`, `wud.trigger.include`) are read too, so a homelab coming from WUD keeps those settings.

The newest version in the registry still shows on the container when its strategy does not offer it, as *outside the rule*, with a button to update to it by hand. This includes tags that follow a digest: an image on `v3` shows `v4.0.0` when it is released. A tag with one or two numbers already moves to the releases under it, so `v3` does not report `v3.4.3` and `3.4` does not report `3.4.7`. Tags that are not versions, such as `latest` or `stable`, have nothing to compare.

When such a version appears, an info notice says so once: which container, the version it runs and the new one. Farranest remembers the last version it announced for each container, also across restarts. A later minor or major release outside the rule is announced again; a patch release over the last one announced is not, so `v4.0.1` stays quiet after `v4.0.0` and `v4.1.0` gets a notice. Several in the same check go out as one notice. A major the rule allows but that waits for your approval is not announced this way, because its approval already asks you.

A version is not applied on its own until it is 3 days old (*Minimum age*), and only inside a time window (03:00 to 06:00 every day by default). The age comes from the date inside the image. Some images have none, or one that cannot be true (reproducible builds write 1970 or 1980, and a date may be in the future): for them the 3 days count from the first time Farranest saw that image, and start again if the tag moves to another one. Majors apply on their own only when the AI has read the release notes and judged them safe; without AI they wait for you. Databases never go above a patch on their own. After each update Farranest watches the container, its monitor and its logs for 10 minutes. It reverts at once if the container stops or its healthcheck reports it as unhealthy, and at the end if its monitor is still down or its logs show new errors, so an app that takes a few minutes to start is not undone. During those minutes, and while an update is undone, that monitor sends no alert. The previous version then gets as many minutes to start, and the monitor alerts if it is still down when they end. If the update fails and is not undone, a monitor that is still down alerts at once. A maintenance window of your own over that monitor holds its alerts, but does not stop Farranest from undoing the update. All of this is set under *Settings → Update policy*; updates themselves are under *Containers & Updates*.

### Mandatory stops

Some apps do not support jumping to their newest version. Farranest knows two of them, from their official documentation:

| Image | Rule |
|---|---|
| `nextcloud` | [One major version at a time](https://docs.nextcloud.com/server/latest/admin_manual/maintenance/upgrade.html), starting from the last release of the current one. |
| `gitlab-ce`, `gitlab-ee` | [The versions of its upgrade path](https://docs.gitlab.com/update/upgrade_paths/). |

For any other image you can tick *one major version at a time* when you edit how the container is updated.

When the newest version is past a stop, Farranest offers the stop instead: the last published release of that major, or the listed version. The container's page says why and how many stops are left. Once a stop is applied, the next check offers the following one, under the usual rules for age, window and approval. Take your time between stops: some apps finish their migrations in the background, and Farranest does not check that they are done.

Nobody can skip a stop: the automatic updates, the AI, an API key and a person get an error that names the version to install first. If the registry does not have the stop, Farranest proposes nothing and says which version is missing.

A tag such as `nextcloud:latest` can also move past a stop. Farranest reads the version from the image and, if it skips one, asks you to write the stop's tag in the compose file. If the image does not say its version, as with `gitlab/gitlab-ce:latest`, the update waits for a person.

### Major versions of a database

A new major version of PostgreSQL, MySQL or MariaDB is never applied without a person, not even with `farranest.update.auto: major`. Farranest compares the major version of both images, so it also notices:

- a tag that moves to another major version, such as `postgres:latest` or `mariadb:lts`;
- images built on a database, such as `pgvector/pgvector:pg17`, `postgis/postgis:17-3.5`, TimescaleDB's or Immich's, whose tag says the database version in another way or not at all.

If neither the tag nor the image says the version, the update waits for a person too.

Before you confirm, Farranest says what happens with that database:

- [PostgreSQL](https://www.postgresql.org/docs/current/upgrading.html) does not start on the data of another major version. Dump the databases first, start the new version on an empty volume and restore the dump there.
- [MySQL](https://dev.mysql.com/doc/refman/8.4/en/upgrade-paths.html) converts its data when the new version starts, and the previous version cannot open them afterwards.
- [MariaDB](https://mariadb.com/docs/server/server-management/install-and-upgrade-mariadb/downgrading-between-major-versions-of-mariadb) does not support going back to the previous major version.

If you go on, Farranest copies the data first and stops without changing the version if the copy fails, if there is no data folder to copy, or if the copy leaves out a folder the database can write to because it is outside `compose.roots`. The notice says which folder. An agent from before this check cannot say what it leaves out, so the change waits until you [reinstall the agent](../add-machines/) on that machine. It can only make that copy when it [updates through the agent](#the-data-copy-before-an-update), so for a database updated through git or in place it shows the new version and leaves the change to you. Farranest does not migrate the data.

Farranest reads the image again when you apply an update. If the tag has moved to another major version since the last check, it shows you what changes before doing anything.

*Roll back* is refused when it would change the major version of a database, for people, API keys and MCP alike. The data are already converted, and an older version can start on them and damage them. The message says whether a copy from before is still on the machine, where it is and until when. To go back, stop the database, put that copy or a dump in place and change the version by hand.

### Where an update is applied

| The container's compose file… | How Farranest updates it |
|---|---|
| is in a git repository on Gitea, Forgejo, Codeberg or GitHub | It changes the `image:` line as a commit, a pull request, or a pull request it merges itself, and your deploy picks it up. A revert is another commit or pull request. |
| is only on its machine, inside the agent's `compose.roots` | The agent edits the `image:` line and runs `docker compose pull` and `up -d` for that service. Before every update it copies the service's data, so a failed update can go back. A revert edits the same line again and does not touch the data. See [what the copy needs](#the-data-copy-before-an-update). |
| is neither, or only the digest changed | In place: pull and recreate with the same configuration, through the `socket-proxy-updater` proxy. This is off until you start the compose profile `updater`, set `FARRANEST_DOCKER_UPDATER_HOST` and switch on *Update in place* in *Settings → Update policy*, because creating containers is equivalent to root on the host. |

If you started the app with `docker compose --env-file`, the agent passes the same files again, so its variables keep their values. For that, each file has to be inside `compose.roots`, its name has to end in `.env` or start with `.env`, and the agent has to be recent enough. Otherwise Farranest does not touch the compose file, and the update says what is missing. To update an older agent, run `install.sh` on its machine again.

If Farranest stops while it recreates a container in place, for example because the machine loses power, it looks at that container when it starts again. If the new version is up, the verification goes on. If the app is down, the previous container goes back. Farranest only does this when Docker's records show that the update itself left the app that way. If someone changed the containers meanwhile, it touches nothing and sends a notice.

Until the new version is verified, the previous container stays stopped as `<app>-farranest-old-<time>`, with its restart policy set to `no` so that a restart of Docker does not run both versions on the same data. It gets its policy back when Farranest goes back to it. If you ever start that container by hand to keep it, set its policy again with `docker update --restart`.

After you roll an update back, Farranest does not install that same version again by itself. For a tag that moves, such as `latest`, that means the same image: a later one under the tag still comes.

#### The data copy before an update

Farranest copies the data before every update it makes through the agent: a major, a minor, a patch, and a new image under the same tag, such as `latest`. A patch can migrate a database too, and its release notes do not always say so. Updates through git or in place have no copy.

The copy holds the folders the service mounts inside `compose.roots` and its named volumes, and those of the services it needs through `depends_on`. A folder mounted from outside `compose.roots` is not in the copy: the update's steps name it, and if the update fails, the notice says that folder stays as the new version left it. Read-only mounts, sockets, devices and system paths such as `/etc/localtime` or `/sys` are not counted. All of them stop while the copy is made, so the app is down for as long as copying its data takes, and then again for the restart of the update itself. Small data takes seconds; close to the 20 GB limit it can take several minutes, depending on the disk. The app runs between the copy and the update, so if the update fails, going back loses what the app wrote after the copy.

The copy stays on the machine until the update agent accepts the update a day later, until a later update of the app with its own copy goes well, or for 7 days, whichever comes first. A later update does not delete the copy if the agent found the app broken a day later, if the data could not be put back, or if you went back to the earlier version, from Farranest or by hand. Until the new update ends well, the previous copy is still on the disk, so there has to be room for both.

Farranest only puts the copy back when the update itself fails: going back to an earlier version by hand later does not touch the data, and is refused for a [major version of a database](#major-versions-of-a-database). If Farranest was away for a long time in the middle of an update and finds the app failing when it returns, it does not put the copy back either, because the app has been writing since. The app stays on the new version, and the notice says where the copy is. If Farranest cannot tell which version ran last, for example because the machine does not come back after a restart, it neither deletes the copy nor puts it back: the notice asks you to check it by hand.

If something Farranest stopped for the copy does not start again, the update ends there, without changing the version, and you get a notice to start it by hand. If the agent itself is cut off in the middle of a copy, it starts what it had stopped when it comes back.

Farranest cannot make the copy, and leaves the app running and untouched, when:

- the path in the compose file is a link: write the folder it leads to instead, and make sure that folder is inside `compose.roots`, because anything outside is left out of the copy;
- another disk or share is mounted inside the data folder, or the path is a single file mounted on its own;
- a folder in the data is read-only, for example a read-only btrfs snapshot kept inside it;
- the volume is mounted by Docker from elsewhere, such as an NFS volume;
- the data takes more than 20 GB, or there is not enough free space.

Without a copy, a major version is not installed. A minor, a patch or a new image under the same tag is installed, with a note in its steps saying why there is no copy. That includes a service with all its data outside `compose.roots`: a major version stops before changing anything, and the notice names the folder to add. It also stops when the agent is too old to say whether data was left out. When the service mounts no data, there is nothing to copy, and any update is installed, except a [major version of a database](#major-versions-of-a-database). If the version changed without a copy and the new one fails, the app stays on the new version, because the old one may not be able to read data the new one has changed. A new image under the same tag goes back to the previous image, on the data as the new one left it. If putting the data back fails, the app stays stopped and the copy stays on the machine until 7 days after it was made. Take what you need from it before then. Farranest does not put the data back, and deletes nothing, if a disk was mounted or unmounted between the copy and the restore: the copy may hold the empty folder under a disk that was away. The same goes for an empty copy made by an older agent, if the folder has data now.

This check has two limits:

- It only compares mount points. If a different disk is mounted at the same place during the update, Farranest cannot tell, and empties that disk to put the copy back.
- If the app has several data paths and a disk is mounted or unmounted while they are being put back, the first ones may already be restored. The restore stops there, the app stays stopped and the copy is kept.

To update through git, open *Settings → Update policy → Git* and set:

- **Git host**: *Forgejo / Gitea* (also Codeberg) or *GitHub*. For GitHub leave the address empty to use github.com, or use `https://<host>/api/v3` for GitHub Enterprise Server.
- **Token**: a personal access token that can read and write the repository contents and pull requests. On GitHub, a classic token with the `repo` scope or a fine-grained one with *Contents* and *Pull requests*. GitHub Apps are not supported.
- **How the repo is changed**: *Git commit*, *Pull request* or *PR with auto-merge*.
- **Repositories**: each one as `owner/name` with its branch, and which folder on the host matches which folder in the repository, so Farranest can find the compose file of a running container.

If the `image:` line uses a variable such as `${TAG}`, Farranest does not touch it and asks you to update it by hand. After a commit it waits up to 15 minutes (*Wait for deploy*) for the container to run the new image; if it never does, the commit is reverted so git matches what runs. Your git host is a destination you configured, so air-gapped mode does not cut it.

## Watch a cron job or a backup

Create a **push** check and call its URL when the job finishes:

```sh
restic backup /data && curl -fsS "https://farranest.example.com/api/v1/push/<token>?msg=ok"
# or report a failure:
curl -fsS "https://farranest.example.com/api/v1/push/<token>?status=down&msg=out+of+space"
```

If nothing arrives within the interval plus the grace period (5 minutes by default), it counts as a failure. A push check alerts at the first failure, reported or missing, unless you give it more retries. Those you already had keep theirs: one created through the API, MCP or the configuration file may have 3, and then a job has to fail three times in a row before you hear of it. The wait starts at the last signal, or when you create or resume the monitor if that is later. Restarting Farranest or editing the monitor does not start it again.

## Language

Farranest is in English and Spanish. The web follows each person's choice under *Settings → Appearance → Language*, which is kept in the `farranest_lang` cookie; without a choice it follows the browser's language, and falls back to English. Messages written by the server (incident reasons, update steps, the audit log) come out in the same language as the web.

Notices that leave the web (ntfy, shoutrrr, webhook text, summaries) use *Language of notices*, under *Settings → Alerts → This server*. The REST API answers in the language of the `farranest_lang` cookie or the `Accept-Language` header; MCP always answers in English.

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

Discovery, uptime checks, alerts, agent metrics, the network scan and the Overview keep working.
