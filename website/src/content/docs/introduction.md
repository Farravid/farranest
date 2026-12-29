---
title: Introduction
description: What Farranest is, what it replaces and what it does not.
---

Farranest is a self-hosted dashboard for a homelab. One container runs the hub; a small agent on each machine reports back to it. Together they cover what usually takes four or five separate tools: an uptime monitor, a metrics page, an update notifier, a backup overview and a list of what is on your network.

## What it does

The web UI has six sections: Overview, Monitors, Infrastructure, Containers & Updates, Automation and Settings.

- **Overview.** Every service, grouped, with its icon, its state and, when it runs in Docker, the CPU and memory its containers use (the whole compose stack for an app with helpers such as a database). Farranest's own card has them too, and a card does not need the container's monitor: without one, Farranest finds the container by where the card came from or by where your reverse proxy sends its address, and shows nothing if two containers fit. Click a card to open the app. Also what needs attention and what is waiting for your decision. Services are discovered, not typed in.
- **Monitors.** HTTP, TCP, ping, DNS, Docker, TLS certificate, domain expiry and push checks, with incidents and maintenance windows. See [Monitors](../monitors/). Failures are confirmed with retries before an alert opens. Maintenance windows silence what you are working on.
- **Infrastructure.** *Machines*: CPU, load, memory, memory pressure, swap, disks and network, SMART health, temperatures, AMD and NVIDIA GPUs, and systemd units, from the agent on each Linux machine. On Windows the agent measures CPU, memory, disks, network and NVIDIA GPUs. *Network*: an ARP, ping, mDNS and NetBIOS scan of your LAN with vendor names from the MAC address, an alert for a device you have not seen before, and, for the devices you choose to watch, an alert when one goes away and when it comes back, with a timeline of each device's presence and IP changes.
- **Containers & Updates.** Containers with live logs, start, stop and restart, sortable by name, CPU or memory. Image updates by digest, semver or tag pattern, with release notes and a risk estimate. They apply through a commit or pull request to your Gitea, Forgejo or GitHub repository, through the compose file on the host, or in place. Each one is verified afterwards and reverted if it fails. *System packages* shows the operating system updates on each machine.
- **Automation.** Scripts that run on a schedule through systemd timers; restic repositories and plans, and the backup jobs already running on your machines; the autopilot (*Pilot*), which starts paused and proposes what it would do until you let it act; and an *Activity* log.
- **AI, if you connect a model.** An assistant you can ask, and agents that look for the cause of a failure and fix it or propose the fix. Built to work with a model at home. See [Local AI](../local-ai/).
- **Alerts.** ntfy with buttons to decide on what waits for you, a signed webhook, and the services [shoutrrr](https://github.com/nicholas-fedor/shoutrrr) supports.
- **API and MCP.** A documented REST API and an MCP server, with keys that carry only the permissions you give them. Anything destructive waits for a person to approve it.
- **Import from Uptime Kuma.** Monitors, notification channels and maintenance windows from a Kuma 2 database. See [Migrate from Uptime Kuma](../migrate-uptime-kuma/).

## How it is put together

| Part | Runs as | Does |
|---|---|---|
| `farranest` (hub) | Container, user 65532, read-only filesystem, all capabilities dropped | Web UI, API, checks, alerts, database |
| `socket-proxy*` | Containers, one per level of access | Reach the Docker API without mounting `docker.sock` into the hub |
| `farranest-agent` | systemd service, or a container profile | Measures its machine and answers a fixed list of commands |
| `farranest-scanner` | Container on the host network with `NET_RAW` only | Scans the LAN |

The hub never mounts the Docker socket. It talks to Docker through proxies that allow only what each feature needs, and the proxies for acting on containers can be left out entirely (see [read-only mode](../configuration/#read-only-mode)). The [Architecture](../architecture/) page has a diagram of how the parts connect.

## What it is not

Farranest replaces some tools and works alongside others, and each [comparison](../compare/) lists what is missing. If you need something on that list, such as monitor types for databases and message queues or Kubernetes support, keep using the tool built for it.

It is also not a service for the internet, except for the optional [public status page](../status-page/), which has its own port. Run it on your LAN, reach it from outside only over a VPN, and put an HTTPS proxy in front. Its login and approval flow assume a trusted network. See [Security](../security/).

## Next

Follow [Your first hour](../first-hour/), or go straight to [Install](../install/) and [Configuration](../configuration/).
