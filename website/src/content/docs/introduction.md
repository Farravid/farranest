---
title: Introduction
description: What Farranest is, what it replaces and what it does not.
---

Farranest is a self-hosted dashboard for a homelab. One container runs the hub; a small agent on each machine reports back to it. Together they cover what usually takes four or five separate tools: an uptime monitor, a metrics page, an update notifier, a backup overview and a list of what is on your network.

## What it does

- **Home.** Every service, grouped, with its state. Services are discovered, not typed in.
- **Uptime.** HTTP, TCP, ping, DNS, Docker, TLS certificate and push checks. Failures are confirmed with retries before an alert opens. Maintenance windows silence what you are working on.
- **Machines.** CPU, load, memory, swap, disks and network, SMART health, temperatures, AMD and NVIDIA GPUs, containers with live logs, and systemd units, from the agent on each Linux machine.
- **Network.** An ARP, ping, mDNS and NetBIOS scan of your LAN with vendor names from the MAC address, and an alert for a device you have not seen before.
- **Updates.** Container image updates by digest, semver or tag pattern, with release notes and a risk estimate. They apply through a commit to your Gitea, Forgejo or GitHub repository, through the compose file on the host, or in place. Each one is verified afterwards and reverted if it fails.
- **Tasks and backups.** Scripts that run on a schedule through systemd timers, restic repositories and plans, and a view of the backup jobs already running on your machines.
- **Alerts.** ntfy with approve and reject buttons, a signed webhook, and the services [shoutrrr](https://github.com/nicholas-fedor/shoutrrr) supports.
- **API and MCP.** A documented REST API and an MCP server, with keys that carry only the permissions you give them. Anything destructive waits for a person to approve it.

## How it is put together

| Part | Runs as | Does |
|---|---|---|
| `farranest` (hub) | Container, user 65532, read-only filesystem, all capabilities dropped | Web UI, API, checks, alerts, database |
| `socket-proxy*` | Containers, one per level of access | Reach the Docker API without mounting `docker.sock` into the hub |
| `farranest-agent` | systemd service, or a container profile | Measures its machine and answers a fixed list of commands |
| `farranest-scanner` | Container on the host network with `NET_RAW` only | Scans the LAN |

The hub never mounts the Docker socket. It talks to Docker through proxies that allow only what each feature needs, and the proxies for acting on containers can be left out entirely (see [read-only mode](../configuration/#read-only-mode)).

## What it is not

Farranest covers the core of several tools. It does not replace all of their features, and these pages say where each one stops. See [Compare](../compare/). If you need something that is missing, such as monitor types for databases and message queues, a public status page or Kubernetes support, keep using the tool built for it.

It is also not a service for the internet. Its login and approval flow assume a trusted network. See [Security](../security/).

## Next

[Install it](../install/), then [configure it](../configuration/).
