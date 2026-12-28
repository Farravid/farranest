---
title: Farranest and similar panels
description: How Farranest compares with Rackward, HomeLab Monitor, Palier, Pulse, Checkmate, Patchboard, maintenant and Bield, and when to pick each one.
---

Several open source projects put monitoring, containers and machines in one panel, as Farranest does. Each one is better at something, so this page also says when to pick it instead.

This page compares against the versions below, from each project's repository, read on 2026-12-28. The repositories may describe features that are not in a release yet.

| Panel | Version | Source |
|---|---|---|
| Rackward | 1.28.0 (2026-12-28) | [README](https://github.com/Bestbow35/rackward/blob/HEAD/README.md), [setup guide](https://github.com/Bestbow35/rackward/blob/HEAD/docs/setup-guide.md) |
| HomeLab Monitor | 0.45.2 (2026-12-28) | [README](https://github.com/SikamikanikoBG/homelab-monitor/blob/HEAD/README.md), [configuration](https://github.com/SikamikanikoBG/homelab-monitor/blob/HEAD/website/configuration.md) |
| Palier | 0.10.1 (2026-12-28) | [README](https://github.com/kOlapsis/palier/blob/HEAD/README.md), [limitations](https://github.com/kOlapsis/palier/blob/HEAD/docs/limitations.md) |
| Pulse | 6.11.1 (2026-12-26) | [README](https://github.com/rcourtman/Pulse/blob/HEAD/README.md), [Pro features](https://github.com/rcourtman/Pulse/blob/HEAD/docs/PULSE_PRO.md) |
| Checkmate | 4.4.0 (2026-12-24) | [README](https://github.com/bluewave-labs/Checkmate/blob/HEAD/README.md), [agent](https://github.com/bluewave-labs/capture/blob/HEAD/README.md) |
| Patchboard | 1.35.0 (2026-12-22) | [README](https://github.com/sourpatchdad/patchboard/blob/HEAD/README.md), [configuration](https://github.com/sourpatchdad/patchboard/blob/HEAD/docs/CONFIGURATION.md) |
| maintenant | 1.15.0 (2026-12-23) | [README](https://github.com/kOlapsis/maintenant/blob/HEAD/README.md), [MCP](https://github.com/kOlapsis/maintenant/blob/HEAD/docs/features/mcp.md) |
| Bield | 0.14.0 (2026-12-28) | [README](https://github.com/manasseh-fikadu/bield/blob/HEAD/README.md), [agent](https://github.com/manasseh-fikadu/bield/blob/HEAD/docs/agent.md) |

In the tables, "No" means that we did not find the feature in the project's documentation or code. We did not install these panels. If something is wrong or out of date, [open an issue](https://github.com/Farravid/farranest/issues).

## Rackward, HomeLab Monitor, Palier and Pulse

| Feature | Farranest | Rackward | HomeLab Monitor | Palier | Pulse |
|---|---|---|---|---|---|
| License | AGPL-3.0 | AGPL-3.0 | MIT | Apache-2.0 | MIT |
| Paid version | No | No | No | No | Yes |
| Uptime checks | Yes | Yes, HTTP and TCP | Yes, HTTP and TCP | No | Yes |
| Docker containers | Yes, start, stop, restart, logs | Yes, restart is opt-in | Yes, start, stop, restart, logs | Partial, Compose updates | Yes, also Kubernetes |
| systemd units | Yes | Partial, failed units | Yes | No | No |
| Several machines | Yes, agent | Yes, no agent | Yes, over SSH | No | Yes, APIs and agent |
| Machine metrics | Yes | Yes | Yes | No | Yes |
| GPU | Yes, NVIDIA and AMD | No | Yes, NVIDIA and AMD; Intel on Windows | No | Partial, NVIDIA; AMD temperature |
| SMART | Yes | Yes, from Proxmox, NAS systems and node_exporter | No | No | Yes |
| Alerts through ntfy | Yes | Yes | Yes | Yes | Yes |
| Proxmox VE inventory | Yes | Yes | No | No | Yes |
| Proxmox Backup Server | Yes | Yes | No | No | Yes |
| Results of vzdump backups | Yes | Yes | No | No | Yes |
| restic backups | Yes | Partial, reads status files | No | No | No |
| Alert on new network devices | Yes | Yes | No | No | No |
| Map of the homelab | Yes, services and machines | Yes, down to switch ports and racks | No | No | Yes |
| Public status page | Yes, one | Partial, read-only pictures | Yes | No | No |
| Finds image updates | Yes | Yes, and CVEs | No | Yes | Yes |
| Applies image updates | Yes | No | No | Yes, Compose | Yes, with approval |
| Rollback after a failed update | Yes, with the data folders it copied | No | No | Yes, with data | Partial, not the data |
| Runs your own scripts on a schedule | Yes | No | No | No | No |
| MCP server | Yes, read and write | Yes, read-only | Yes, read-only | No | Yes, read and write |
| Built-in AI | Yes | No | Yes | Yes, plans updates | Yes, fixes are paid |
| AI with a local model | Yes | No | Yes | Yes | Yes |
| OIDC sign-in | Yes | Yes | No | Yes | Yes |
| Its own two-factor sign-in | Yes, TOTP | No | No | No | Not verified |
| Telemetry | None | None found | None found | None found | On by default |

## Checkmate, Patchboard, maintenant and Bield

| Feature | Farranest | Checkmate | Patchboard | maintenant | Bield |
|---|---|---|---|---|---|
| License | AGPL-3.0 | AGPL-3.0 | AGPL-3.0 | Apache-2.0 core, commercial parts | AGPL-3.0, agent MIT |
| Paid version | No | No | No | Yes | Hub free; a paid cloud is announced |
| Uptime checks | Yes | Yes | Partial, tiles and other tools such as Uptime Kuma | Yes | Yes |
| Docker containers | Yes, start, stop, restart, logs | Yes, state, metrics, logs | Yes, logs, restart, update | Yes, read-only; also Swarm and Kubernetes | Yes, start, stop, restart, logs |
| systemd units | Yes | No | No | No | Partial, hub machine only |
| Several machines | Yes, agent | Yes, agent | Partial, through integrations | Yes, agent | Yes, agent and SSH |
| Machine metrics | Yes | Yes | Yes, through integrations | Yes | Yes |
| GPU | Yes, NVIDIA and AMD | No | No | No | Yes, NVIDIA, AMD and Intel |
| SMART | Yes | Yes, agent on the host | Yes, through Scrutiny or a NAS | No | Yes |
| Alerts through ntfy | Yes | Yes | Yes | No, webhook instead | Yes |
| Proxmox VE inventory | Yes | No | Yes | No | No |
| Proxmox Backup Server | Yes | No | Yes | No | No |
| Results of vzdump backups | Yes | No | Not verified | No | No |
| restic backups | Yes | No | Partial, through a backup tool | No | No |
| Alert on new network devices | Yes | No | No | No | Partial, tailnet devices |
| Map of the homelab | Yes, services and machines | No | No | No | Partial, tailnet |
| Public status page | Yes, one | Yes | No | Yes | No |
| Finds image updates | Yes | No | Yes | Yes | No |
| Applies image updates | Yes | No | Yes | No, shows the commands | No |
| Rollback after a failed update | Yes, with the data folders it copied | No | Partial, not the data | No | No |
| Runs your own scripts on a schedule | Yes | No | No | No | No |
| MCP server | Yes, read and write | Yes, read and write | Yes, read-only | Yes, read and write | Yes, writes are opt-in |
| Built-in AI | Yes | No | No | No | No |
| AI with a local model | Yes | No | No | No | No |
| OIDC sign-in | Yes | No | Yes | No, needs a proxy in front | Yes |
| Its own two-factor sign-in | Yes, TOTP | No | No | No | No |
| Telemetry | None | On by default | None | On by default | None found |

## What Farranest does not do

Farranest does not monitor Kubernetes, Swarm, Intel GPUs or the health of ZFS pools. It keeps no history of CPU and memory per container, has a single status page, and does not map switches and ports. If you need one of these, one of the panels below may suit you better.

## When to pick Rackward

Pick [Rackward](https://github.com/Bestbow35/rackward) to see the physical network and hardware without installing agents. It maps devices down to the switch port, draws racks and floor plans, compares configuration backups and lists known vulnerabilities (CVEs).

Limits: it mostly observes, with few actions, and it has no GPU metrics or AI. The project started in November 2026, and its README lists the integrations that have not been tested on real hardware.

## When to pick HomeLab Monitor

Pick [HomeLab Monitor](https://github.com/SikamikanikoBG/homelab-monitor) for a few Linux or Windows machines, above all if they have GPUs. It connects over SSH, so there is no agent to install, and its AI can run on a local model and take actions from a fixed list.

Limits: no backups, Proxmox, SMART or image updates. Sign-in is one optional password, and its documentation says not to expose it to the internet.

## When to pick Palier

Pick [Palier](https://github.com/kOlapsis/palier) if you only want to update Compose stacks safely. It reads the release notes, makes a restore point and goes back to it, data included, if the update fails.

Limits: it has no uptime checks, machine metrics or support for several hosts. It applies major versions by default, and it does not copy very large or unknown mounts. The project started in November 2026.

## When to pick Pulse

Pick [Pulse](https://github.com/rcourtman/Pulse) if your homelab is built around Proxmox. It has the most detailed view of Proxmox VE, Backup Server and Mail Gateway in this list, shows which guests have no backup, and also covers Docker, Kubernetes, TrueNAS and vSphere. It has been public since February 2025 and has many users.

Limits: fixes by its AI, roles and the audit log are paid. It has no public status page. Telemetry is on by default; set `PULSE_TELEMETRY=false` to turn it off.

## When to pick Checkmate

Pick [Checkmate](https://github.com/bluewave-labs/Checkmate) for uptime checks and status pages with a team behind the project. It has many check types, incidents, maintenance windows and about 14 notification channels.

Limits: it needs MongoDB, and it has no image updates, backups, Proxmox, GPU or OIDC. Telemetry is on by default; set `TELEMETRY_ENABLED=false` to turn it off.

## When to pick Patchboard

Pick [Patchboard](https://github.com/sourpatchdad/patchboard) if you want a start page that also shows what is broken. It has 85 integrations with other apps, and it updates containers with release notes and warnings about breaking changes.

Limits: it depends on other tools for data about your machines. If an update fails it brings back the image but not the data. Sign-in is off by default. The project started in November 2026.

## When to pick maintenant

Pick [maintenant](https://github.com/kOlapsis/maintenant) to watch containers, endpoints, certificates and cron jobs with a tool that never changes a container. It supports Swarm and Kubernetes, has status pages, and lets an external AI agent work with it through MCP.

Limits: it has no sign-in of its own, so put a proxy with authentication in front of it. Email, Telegram, Slack and Teams alerts are paid. It has no SMART, GPU, Proxmox or backups. Telemetry is on by default; set `MAINTENANT_DISABLE_TELEMETRY=1` to turn it off.

## When to pick Bield

Pick [Bield](https://github.com/manasseh-fikadu/bield) if you already use Tailscale, Headscale or NetBird and want to reach your machines as well as watch them. It has a terminal, a file browser and VS Code in the browser, supports Intel GPUs, and finds the local AI models you run.

Limits: it needs a tailnet, and the hub has SSH access to every machine. Docker alerts and systemd units only cover the hub's machine. The project started in October 2026, and its FAQ says not to use it yet for anything you cannot afford to lose.
