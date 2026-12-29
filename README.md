<div align="center">
<picture><source media="(prefers-color-scheme: dark)" srcset="website/src/assets/logo-dark.svg"><img src="website/src/assets/logo-light.svg" alt="" width="88"></picture>

# Farranest

**A self-hosted dashboard for your homelab, built so a model running at home can solve its problems.**

<a href="#install"><img src="docs/readme/button-install.svg" height="40" alt="Install"></a>&nbsp;<a href="#try-the-demo"><img src="docs/readme/button-demo.svg" height="40" alt="Try the demo"></a>&nbsp;<a href="https://farravid.github.io/farranest/"><img src="docs/readme/button-docs.svg" height="40" alt="Documentation"></a>

[Local AI](#home) · [Your limits](#limit) · [Updates](#updates) · [Backups](#backups) · [Map](#map) · [What it replaces](#what-it-replaces)

[![CI](https://github.com/Farravid/farranest/actions/workflows/ci.yml/badge.svg)](https://github.com/Farravid/farranest/actions/workflows/ci.yml) [![License: AGPL-3.0](https://img.shields.io/badge/license-AGPL--3.0-blue)](LICENSE)

</div>

<p><a id="night" href="https://farravid.github.io/farranest/ai-watchdog/"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/readme/1-night-dark.svg"><img src="docs/readme/1-night-light.svg" width="100%" align="top" alt="03:00. Something broke at 3 AM and Farranest already fixed it, with the autopilot set to automatic. Immich answers with an error 500. Farranest finds the cause, a Redis container killed from outside, restarts it, and checks that Immich keeps answering. Three and a half minutes, shown sped up."></picture></a><a id="home" href="https://farravid.github.io/farranest/local-ai/"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/readme/2-home-dark.svg"><img src="docs/readme/2-home-light.svg" width="100%" align="top" alt="With a local model, your data stays home. Inside a house, Farranest sends logs to your model and gets the cause back. Below, the connection in Settings: a local OpenAI-compatible server."></picture></a><a id="limit" href="https://farravid.github.io/farranest/local-ai/#when-a-fix-does-not-work-and-how-to-undo"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/readme/3-limit-dark.svg"><img src="docs/readme/3-limit-light.svg" width="100%" align="top" alt="You set the limit. Commands and config changes always wait for your OK. On a phone, Farranest shows the exact command it wants to run on a machine, what it is for and what it can affect. You approve it there."></picture></a><a id="updates" href="https://farravid.github.io/farranest/configuration/#where-an-update-is-applied"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/readme/4-undone-dark.svg"><img src="docs/readme/4-undone-light.svg" width="100%" align="top" alt="The update failed. It’s already undone. Steps of a Nextcloud update: maintenance window, Git commit, deploy, a check that finds new errors in the logs, the roll back to the earlier version, and the notice."></picture></a><a id="one-place" href="https://farravid.github.io/farranest/introduction/"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/readme/5-one-place-dark.svg"><img src="docs/readme/5-one-place-light.svg" width="100%" align="top" alt="Everything in one place: the Overview, the monitors, a machine with its CPU, memory and temperature, and the containers with their updates."></picture></a><a id="backups" href="https://farravid.github.io/farranest/backups/"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/readme/6-backups-dark.svg"><img src="docs/readme/6-backups-light.svg" width="100%" align="top" alt="A backup failed. Now you know. The list of backup jobs with their last run; the copy to a USB disk is marked as failed."></picture></a><a id="map" href="https://farravid.github.io/farranest/homelab-map/"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/readme/7-map-dark.svg"><img src="docs/readme/7-map-light.svg" width="100%" align="top" alt="Your homelab, drawn for you: a map with the router, the machines and the apps on each one. And every new device on the network, in a list with its address."></picture></a><a id="replaces" href="https://farravid.github.io/farranest/compare/"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/readme/8-eight-dark.svg"><img src="docs/readme/8-eight-light.svg" width="100%" align="top" alt="The job of eight tools, in one dashboard: Uptime Kuma, Beszel, What’s Up Docker, Diun, Watchtower, WatchYourLAN, Backrest and Cronicle."></picture></a><a id="morning" href="https://farravid.github.io/farranest/install/"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/readme/9-morning-dark.svg"><img src="docs/readme/9-morning-light.svg" width="100%" align="top" alt="08:00. Good morning. Farranest: self-hosted and open source."></picture></a></p>

## What it does

Farranest finds the services in your homelab, checks that they answer and tells you when one doesn't. It works without AI. Connect a model that runs at home, and it also solves problems.

- **Fixes what breaks.** When an alert opens, it looks for the cause, applies a fix or proposes it to you, and checks that the service is back. If the fix does not work, it undoes what it can and tells you.
- **You set the limit.** A new install only proposes. You choose which actions become automatic. Commands and configuration changes always wait for you, and you can approve them from your phone.
- **Your data stays at home.** With a local model, your logs and names are not sent to a hosted one. A hosted model works too, if you [connect one](https://farravid.github.io/farranest/ai-connections/).
- **Finds your services.** It reads Docker, Caddy, Traefik, Nginx Proxy Manager and systemd. You approve what it found.
- **Alerts** after retries, through ntfy, a signed webhook, Telegram, Discord, Slack, email [and more](https://farravid.github.io/farranest/notifications/).
- **Machines and containers.** CPU, memory, disks, SMART, GPUs, containers and systemd units on Linux; the main metrics on Windows.
- **Updates that can go back.** Farranest checks the service after each update and returns to the earlier version if it does not come back. When it can, it [copies the app's data first](https://farravid.github.io/farranest/configuration/#the-data-copy-before-an-update).
- **Backups you can see.** Restic and other backup jobs with their history, and a monitor on each.
- **Network and map.** New devices on your LAN, and an [optional map](https://farravid.github.io/farranest/homelab-map/) of how everything is connected.
- **API and MCP** with scoped keys, for your own agents.

You can [test your own model](https://farravid.github.io/farranest/local-ai/) with the exams in this repository before you trust it.

> [!WARNING]
> **Do not expose Farranest to the internet.** It can restart containers, apply updates and run scripts as root on your machines. Keep it on your LAN or behind a VPN such as WireGuard or Tailscale, and put HTTPS in front of it. See [Security](https://farravid.github.io/farranest/security/).

## Try the demo

Simulated data, and nothing leaves the container. Open <http://127.0.0.1:8080> and sign in as `admin` with the password `farranest-demo`.

```sh
docker run --rm -p 127.0.0.1:8080:8080 -e FARRANEST_DEMO=1 \
  -e FARRANEST_COOKIE_SECURE=false ghcr.io/farravid/farranest:latest
```

## Install

You need Linux with Docker and the `compose` plugin (amd64 or arm64).

1. Download it, create its key and start it:

   ```sh
   git clone -b main https://github.com/Farravid/farranest.git
   cd farranest
   openssl rand -base64 32 > secrets/farranest_secret_key.txt
   chmod 600 secrets/farranest_secret_key.txt
   sudo chown 65532:65532 secrets/farranest_secret_key.txt
   docker compose up -d
   ```

2. Save a copy of that key, for example in a password manager. Without it, the secrets Farranest stores cannot be read.
3. Open <http://127.0.0.1:8080> on that host and follow the wizard. From another computer, use `ssh -L 8080:127.0.0.1:8080 <host>` until you have a [reverse proxy](https://farravid.github.io/farranest/reverse-proxy/).
4. Install the agent on the same host, from the `farranest` folder, to see its metrics:

   ```sh
   sudo sh deploy/agent/install.sh --local
   ```

The [install guide](https://farravid.github.io/farranest/install/) explains each step. For your other machines, Linux or Windows, see [Add machines](https://farravid.github.io/farranest/add-machines/).

## What it replaces

Farranest does the job people install these tools for. Each comparison also lists what is missing.

| Tool | What it does | Details |
|---|---|---|
| Uptime Kuma | Uptime monitoring and status pages | [Comparison](https://farravid.github.io/farranest/compare/uptime-kuma/) · [Import](https://farravid.github.io/farranest/migrate-uptime-kuma/) |
| Beszel | Server and container metrics | [Comparison](https://farravid.github.io/farranest/compare/beszel/) |
| What's Up Docker | Container image update watcher | [Comparison](https://farravid.github.io/farranest/compare/wud/) |
| Diun | Image update notifications | [Comparison](https://farravid.github.io/farranest/compare/diun/) |
| Watchtower | Automatic container updates | [Comparison](https://farravid.github.io/farranest/compare/watchtower/) |
| WatchYourLAN | New devices on the LAN | [Comparison](https://farravid.github.io/farranest/compare/watchyourlan/) |
| Backrest | Web UI for restic | [Comparison](https://farravid.github.io/farranest/compare/backrest/) |
| Cronicle | Scheduled scripts | [Comparison](https://farravid.github.io/farranest/compare/cronicle/) |

It also works alongside Scrutiny, Dozzle, Healthchecks, NetAlertX, Portainer, Dockge and start pages such as Homepage. See [Compare](https://farravid.github.io/farranest/compare/), including [similar panels](https://farravid.github.io/farranest/compare/similar/).

## How it fits together

One small container with a SQLite database, and no telemetry. It never mounts `docker.sock`: each Docker permission goes through its own socket proxy.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/architecture-dark.svg">
  <img src="docs/assets/architecture-light.svg" alt="Farranest architecture: a browser or API client on your LAN or VPN reaches the hub through an HTTPS reverse proxy. The hub keeps its state in SQLite, reaches Docker only through socket proxies, receives reports from the local agent and the LAN scanner over Unix sockets and from agents on other machines over an encrypted WebSocket, and sends alerts, commits and optional AI prompts out.">
</picture>

More in [Architecture](https://farravid.github.io/farranest/architecture/) and [ARCHITECTURE.md](ARCHITECTURE.md).

## Documentation

Start with [your first hour](https://farravid.github.io/farranest/first-hour/). Then: [install with an AI agent](https://farravid.github.io/farranest/install-with-agent/) · [configuration](https://farravid.github.io/farranest/configuration/) · [notifications](https://farravid.github.io/farranest/notifications/) · [local AI](https://farravid.github.io/farranest/local-ai/) · [everything about AI](https://farravid.github.io/farranest/ai/) · [backups](https://farravid.github.io/farranest/backups/) · [homelab map](https://farravid.github.io/farranest/homelab-map/) · [API and MCP](https://farravid.github.io/farranest/mcp/) · [security](https://farravid.github.io/farranest/security/)

For an AI agent: [llms.txt](https://farravid.github.io/farranest/llms.txt) lists every page as Markdown.

## Contributing

Issues, fixes, translations and docs are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md) first; the [roadmap](ROADMAP.md) lists ideas that wait for people to ask for them. The project is maintained [with AI help under human review](https://farravid.github.io/farranest/ai-maintenance/). Report vulnerabilities privately as described in [SECURITY.md](SECURITY.md). Everyone taking part follows the [Code of Conduct](CODE_OF_CONDUCT.md).

## License

[AGPL-3.0](LICENSE). Farranest bundles no proprietary software. Claude Code, if you want it, is your own install under Anthropic's terms.
