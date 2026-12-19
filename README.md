<p align="center">
  <img src="website/src/assets/logo-light.svg#gh-light-mode-only" alt="" width="72">
  <img src="website/src/assets/logo-dark.svg#gh-dark-mode-only" alt="" width="72">
</p>

<h1 align="center">Farranest</h1>

<p align="center"><strong>The dashboard for your homelab.</strong><br>
Uptime, machines, containers, updates and backups in one self-hosted place.</p>

<p align="center">
  <a href="https://github.com/Farravid/farranest/actions/workflows/ci.yml"><img src="https://github.com/Farravid/farranest/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-AGPL--3.0-blue" alt="License: AGPL-3.0"></a>
</p>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/screenshot-dark.png">
  <img src="docs/assets/screenshot-light.png" alt="Farranest Overview in demo mode: five items that need attention, the services waiting for approval, and 24 hours of uptime" width="1440">
</picture>

Farranest finds the services in your homelab, checks that they answer, tells you when one doesn't, and keeps an eye on your machines, containers, updates and backups. It runs as one small container with a SQLite database, sends no telemetry, and works without any AI.

- **Finds your services.** Reads Docker, your Caddyfile, Caddy and Traefik labels, Nginx Proxy Manager and systemd units. You approve what it found.
- **Alerts you can trust.** Checks retry before anything fires. Alerts go to ntfy, a signed webhook, or Telegram, Discord, Slack, email and more through shoutrrr.
- **Machines and containers.** A small agent reports CPU, memory, disks, SMART, GPUs, containers and systemd units from each Linux machine.
- **Updates with a way back.** Container updates go through a commit or pull request to your Gitea, Forgejo or GitHub repository, through the compose file on the host, or in place. They are verified afterwards and reverted if the service does not return.
- **Backups you can see.** Restic and other backup jobs with their history, and a monitor on each.
- **Optional AI.** A local model, an OpenAI-compatible server, the Anthropic API, or your own Claude Code binary. With none configured, nothing is sent anywhere.
- **API and MCP** with scoped keys. Destructive actions wait for a person to approve them.

> [!WARNING]
> **Do not expose Farranest to the internet.** It can restart containers, apply updates and run scripts as root on your machines. Keep it on your LAN or behind a VPN such as WireGuard or Tailscale, and put HTTPS in front of it. See [Security](https://farravid.github.io/farranest/security/).

## Install

You need Linux with Docker and the `compose` plugin (amd64 or arm64).

```sh
git clone https://github.com/Farravid/farranest.git
cd farranest
openssl rand -base64 32 > secrets/farranest_secret_key.txt
chmod 600 secrets/farranest_secret_key.txt
sudo chown 65532:65532 secrets/farranest_secret_key.txt
docker compose up -d
```

`docker compose up -d` pulls the published images from `ghcr.io/farravid`. To build them from this checkout instead, run `docker compose up -d --build`.

Open <http://127.0.0.1:8080> on that host (from another computer, use an SSH tunnel: `ssh -L 8080:127.0.0.1:8080 <host>`) and follow the setup wizard: create the admin account, press *Test connection* on the Docker step (it counts containers that could become services, not Farranest's own, so a host running nothing else says 0), and add an ntfy topic or skip alerts and AI for now. Finish with *Go to Overview*; the [install guide](https://farravid.github.io/farranest/install/#run-the-hub) explains each step. The compose file publishes Farranest on loopback only; put a reverse proxy with HTTPS in front of it to reach it from other machines on your LAN or VPN. Keep a copy of the key (a password manager is fine): stored secrets cannot be read without it. The container runs as user 65532 and reads the file through a bind mount, so that user must own it; `chown` plus `chmod 600` keeps every other user on the host out. After the `chown` you need `sudo` to read it yourself.

To look around first, run the demo, with simulated data and nothing leaving the container:

```sh
docker run --rm -p 127.0.0.1:8080:8080 -e FARRANEST_DEMO=1 \
  -e FARRANEST_COOKIE_SECURE=false ghcr.io/farravid/farranest:latest
```

Proxy examples for Caddy, Traefik and Nginx Proxy Manager, and every setting, are in the [documentation](https://farravid.github.io/farranest/install/).

## Add machines

On the machine that runs Farranest, from the `farranest` folder:

```sh
sudo sh deploy/agent/install.sh --local
```

The script downloads `farranest-agent` from the latest GitHub release, checks its SHA-256 and starts it as a systemd service; it pairs with the hub through a local socket, with no token. If that download fails (no internet access, or no release yet), the script suggests `--from-hub` or `--binary`; on this host use the agent built into your hub image, copied out and passed with `--binary`:

```sh
docker compose cp farranest:/usr/local/share/farranest/agents/farranest-agent-linux-amd64 ./farranest-agent
sudo sh deploy/agent/install.sh --local --binary ./farranest-agent
```

Use `linux-arm64` on an arm64 host. Then restart the hub once, so it opens its local sockets in the `/run/farranest` folder the script just set up (on the first start the folder did not exist yet):

```sh
docker compose restart farranest
```

Within a minute the host shows up as running under **Infrastructure → Machines**, with its metrics.

On any other Linux machine, first set the address other machines use to reach Farranest (**Settings → Alerts → This server → Farranest address**, normally the HTTPS address of your reverse proxy). Then open **Infrastructure → Machines → Add machine**. It gives you a one-time command with a token that installs the agent the same way. The agent answers a closed list of commands; the only scripts it runs are the scheduled tasks you allow with `--tasks`. See [Install](https://farravid.github.io/farranest/install/#add-machines-with-the-agent).

## How it fits together

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/architecture-dark.svg">
  <img src="docs/assets/architecture-light.svg" alt="Farranest architecture: a browser or API client on your LAN or VPN reaches the hub through an HTTPS reverse proxy. The hub keeps its state in SQLite, reaches Docker only through socket proxies, receives reports from the local agent and the LAN scanner over Unix sockets and from agents on other machines over an encrypted WebSocket, and sends alerts, commits and optional AI prompts out.">
</picture>

The hub never mounts `docker.sock`: each Docker capability (read, start/stop/restart, prune, update in place) goes through its own socket proxy, and the in-place updater is off until you enable it. More in [Architecture](https://farravid.github.io/farranest/architecture/) and [ARCHITECTURE.md](ARCHITECTURE.md).

## What it covers

Farranest does the main job of these tools, not every feature. Each page lists what matches and what is missing, so you can decide whether to keep the other tool.

| Tool | Farranest | Details |
|---|---|---|
| Uptime Kuma | Covers the core of | [Comparison](https://farravid.github.io/farranest/compare/uptime-kuma/) · [Import](https://farravid.github.io/farranest/migrate-uptime-kuma/) |
| Beszel | Covers the core of | [Comparison](https://farravid.github.io/farranest/compare/beszel/) |
| What's Up Docker | Covers the core of | [Comparison](https://farravid.github.io/farranest/compare/wud/) |
| Diun | Covers the core of | [Comparison](https://farravid.github.io/farranest/compare/diun/) |
| Watchtower | Covers the core of | [Comparison](https://farravid.github.io/farranest/compare/watchtower/) |
| WatchYourLAN | Covers the core of | [Comparison](https://farravid.github.io/farranest/compare/watchyourlan/) |
| Backrest | Covers the core of | [Comparison](https://farravid.github.io/farranest/compare/backrest/) |
| Cronicle | Covers the core of | [Comparison](https://farravid.github.io/farranest/compare/cronicle/) |
| systemd timers | Front end, not a replacement | [Comparison](https://farravid.github.io/farranest/compare/systemd-timers/) |

"Replaces" is reserved for a tool whose main features Farranest matches entirely. None qualifies yet.

## Documentation

<https://farravid.github.io/farranest/>: [install](https://farravid.github.io/farranest/install/), [configuration](https://farravid.github.io/farranest/configuration/), [notifications](https://farravid.github.io/farranest/notifications/), [AI](https://farravid.github.io/farranest/ai/), [backups](https://farravid.github.io/farranest/backups/), [API and MCP](https://farravid.github.io/farranest/mcp/), [security](https://farravid.github.io/farranest/security/). The architecture is in [ARCHITECTURE.md](ARCHITECTURE.md).

## Contributing

Issues, fixes, translations and docs are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md) first. The project is maintained with AI help under human review: see [how](https://farravid.github.io/farranest/ai-maintenance/). Report vulnerabilities privately as described in [SECURITY.md](SECURITY.md). Everyone taking part follows the [Code of Conduct](CODE_OF_CONDUCT.md).

## Support

Farranest is free and stays free. If it is useful to you:

- [Sponsor on GitHub](https://github.com/sponsors/Farravid)
- Ko-fi: <!-- TODO: add the Ko-fi link once the username exists. --> coming soon

## License

[AGPL-3.0](LICENSE). Farranest sends no telemetry and bundles no proprietary software. Claude Code, if you want it, is your own install under Anthropic's terms.
