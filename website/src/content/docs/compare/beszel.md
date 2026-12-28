---
title: Farranest and Beszel
description: Farranest works alongside Beszel. What matches, and what does not.
---

**Works alongside [Beszel](https://github.com/henrygd/beszel).** Both use a hub with an agent on each machine. Farranest has no history per container and reads no disk throughput, ZFS or btrfs pool health, fan or battery, so keep Beszel if you watch those.

This page compares against Beszel 0.21.2 (2026-11-12), from its [README](https://github.com/henrygd/beszel#readme), [notification docs](https://beszel.dev/guide/notifications/) and [release notes](https://github.com/henrygd/beszel/releases). The version in brackets is the release that added the feature.


| Beszel feature | Farranest | Notes |
|---|---|---|
| Hub plus one agent per system | Yes | |
| CPU, memory, swap, disk usage, network, load, temperature | Yes | The temperature is the CPU's, each GPU's and each disk's, not every sensor on the board. On Linux, memory pressure too. |
| Disk I/O | No | |
| Per-container CPU, memory and network with history | Partial | Live figures only, no history. |
| Docker **and Podman** | Partial | Docker only. |
| NVIDIA and AMD GPU (usage, power) | Yes | NVML for NVIDIA, sysfs for AMD, including APUs with shared memory. |
| Intel GPU | No | |
| S.M.A.R.T. page with failure alerts (0.17) | Yes | SATA, NVMe and eMMC. Farranest does not read the health of Linux software RAID arrays. |
| ZFS pools: capacity, health, I/O, scrub status and datasets (0.19) | No | A mounted ZFS dataset appears as a disk with its usage. Pool health and scrubs are not read. |
| btrfs filesystems as storage pools (0.20) | No | A mounted btrfs filesystem appears as a disk with its usage. |
| Fan speed (0.18.8) | No | |
| Battery charge and low battery alerts (0.18) | No | |
| Wi-Fi signal strength (0.21) | No | |
| systemd services with their logs, and alerts for failed services (0.16, 0.19, 0.21) | Yes | The agent watches the units listening on a port plus the failed ones, or the globs you give it. |
| Container health alerts with a log excerpt (0.19) | Yes | A failing healthcheck, a stopped container, a restart loop and an out-of-memory kill each open an alert with the last log lines. |
| Container image update flag (0.20) | Yes | Farranest also shows release notes and applies the update. See [What's Up Docker](../wud/). |
| List of pending package updates (0.21) | Partial | apt only. It also shows whether a reboot is pending and what the automatic updates installed. Beszel reads more package managers. |
| Alerts per metric | Partial | Thresholds on a windowed average, with severity, for CPU, memory, memory pressure, swap, disk, CPU and GPU temperature and GPU memory. Beszel also alerts on load, bandwidth, I/O wait and steal time. |
| Quiet hours for alerts (0.17) | Yes | A daily span when only critical notices reach people; the rest arrive as one summary when it ends. |
| Notifications through shoutrrr | Yes | The same library. Plus ntfy and a signed webhook. |
| Network monitors that run from each agent, compared across systems (0.20, 0.21) | Partial | HTTP, TCP, ping and DNS checks, with TLS certificate expiry alerts and a DNS server of your choice, and each runs from the hub or from one machine you choose. Results are not compared across systems. |
| Several users with their own systems | Partial | Permissions per user and per key, but a user cannot be limited to certain systems. |
| OAuth / OIDC | Yes | |
| Automatic backup of the hub to disk or S3 | Partial | [Automatic copies](../../farranest-backup/) of the database to a folder. No S3. |
| Metric retention | Yes | 1 min for 48 hours, 15 min for 30 days, 1 hour for a year. |

## Using both

Run Beszel for container history and hardware readings, and Farranest for uptime checks, updates and backups. Each has its own agent.

## What Farranest adds

Start, stop and restart of containers and of the systemd units you allow, update management with release notes, scheduled scripts, a restic view and a scan of the LAN, on the same pages as the metrics. Uptime checks need no agent, and they include push and Docker checks, with failures confirmed by retries before an alert opens.
