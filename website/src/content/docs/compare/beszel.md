---
title: Farranest and Beszel
description: Farranest covers the core of Beszel. What matches, and what does not.
---

**Covers the core of [Beszel](https://github.com/henrygd/beszel).** Both use a hub with an agent on each machine. Farranest reports the main metrics, containers, GPUs, SMART health, systemd units and pending packages. It lacks ZFS and btrfs pools, fan, battery and Wi-Fi readings, Intel GPUs, Podman, checks that run from the agents, quiet hours and a backup of the hub's own data.

This page compares against Beszel 0.21.2, from its [README](https://github.com/henrygd/beszel#readme) and [release notes](https://github.com/henrygd/beszel/releases). The version in brackets is the release that added the feature.

| Beszel feature | Farranest | Notes |
|---|---|---|
| Hub plus one agent per system | Yes | |
| CPU, memory, swap, disk, disk I/O, network, load, temperature | Yes | The temperature is the CPU's, each GPU's and each disk's, not every sensor on the board. |
| Per-container CPU, memory and network with history | Yes | |
| Docker **and Podman** | Partial | Docker only. |
| NVIDIA and AMD GPU (usage, power) | Yes | NVML for NVIDIA, sysfs for AMD, including APUs with shared memory. |
| Intel GPU | No | |
| S.M.A.R.T. page with failure alerts (0.17) | Yes | SATA, NVMe and eMMC. Farranest does not read the health of Linux software RAID arrays. |
| ZFS pools: capacity, health, I/O, scrub status and datasets (0.19) | No | A mounted ZFS dataset appears as a disk with its usage. Pool health and scrubs are not read. |
| btrfs filesystems as storage pools (0.20) | No | A mounted btrfs filesystem appears as a disk with its usage. |
| Fan speed | No | |
| Battery charge and low battery alerts (0.18) | No | |
| Wi-Fi signal strength (0.21) | No | |
| systemd services with their logs, and alerts for failed services (0.16, 0.19, 0.21) | Yes | The agent watches the units listening on a port plus the failed ones, or the globs you give it. |
| Container health alerts with a log excerpt (0.19) | Yes | A failing healthcheck, a stopped container, a restart loop and an out-of-memory kill each open an alert with the last log lines. |
| Container image update flag (0.20) | Yes | Farranest also shows release notes and applies the update. See [What's Up Docker](../wud/). |
| List of pending package updates (0.21) | Partial | apt only. It also shows whether a reboot is pending and what the automatic updates installed. Beszel reads more package managers. |
| Alerts per metric | Partial | Thresholds on a windowed average, with severity, for CPU, memory, swap, disk, CPU and GPU temperature and GPU memory. Beszel also alerts on load, bandwidth, I/O wait and steal time. |
| Quiet hours for alerts (0.17) | Partial | No daily quiet period for all alerts. A maintenance window, which can repeat daily or weekly, silences the monitors you put in it. |
| Notifications to many services | Partial | ntfy, a signed webhook and the services supported by shoutrrr. |
| Network monitors that run from each agent, compared across systems (0.20, 0.21) | Partial | HTTP, TCP, ping and DNS checks, with TLS certificate expiry alerts and a DNS server of your choice, but they all run from the hub. |
| Several users with their own systems | Partial | Permissions per user and per key, but a user cannot be limited to certain systems. |
| OAuth / OIDC | Yes | |
| Automatic backup of the hub to disk or S3 | No | Farranest backs up your machines with restic, not its own database. |
| Metric retention | Yes | 1 min for 48 hours, 15 min for 30 days, 1 hour for a year. |

## What Farranest adds

Start, stop and restart of containers and of the systemd units you allow, update management with release notes, scheduled scripts, a restic view and a scan of the LAN, on the same pages as the metrics. Uptime checks need no agent, and they include push and Docker checks, with failures confirmed by retries before an alert opens.
