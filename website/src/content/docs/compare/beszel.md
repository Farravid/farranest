---
title: Farranest and Beszel
description: Farranest covers the core of Beszel. What matches, and what does not.
---

**Covers the core of [Beszel](https://github.com/henrygd/beszel).** Both use a hub with an agent on each machine. Farranest reports the main metrics, containers, GPUs and SMART health. It lacks ZFS, fan and battery readings, Intel GPUs, Podman and a backup of the hub's own data.

| Beszel feature | Farranest | Notes |
|---|---|---|
| Hub plus one agent per system | Yes | |
| CPU, memory, swap, disk, disk I/O, network, load, temperature | Yes | |
| Per-container CPU, memory and network with history | Yes | |
| Docker **and Podman** | Partial | Docker only. |
| NVIDIA and AMD GPU (usage, power) | Yes | NVML for NVIDIA, sysfs for AMD, including APUs with shared memory. |
| Intel GPU | No | |
| S.M.A.R.T. with failure alerts | Yes | SATA, NVMe and eMMC. |
| ZFS pools and scrubs, fan speed, battery | No | |
| Alerts per metric | Yes | Thresholds on a windowed average, with severity. |
| Notifications to many services | Partial | ntfy, a signed webhook and the services supported by shoutrrr. |
| Network monitoring from each agent | Partial | HTTP, TCP, ping and DNS checks run from the hub, not from each agent. |
| Several users with their own systems | Partial | Permissions per user and per key, but a user cannot be limited to certain systems. |
| OAuth / OIDC | Yes | |
| Automatic backup of the hub | No | Farranest backs up your machines with restic, not its own database. |
| Metric retention | Yes | 1 min for 48 hours, 15 min for 30 days, 1 hour for a year. |

## What Farranest adds

Container logs, start, stop and restart, systemd units with their journal, update management and a restic view, on the same pages as the metrics.
