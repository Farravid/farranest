---
title: Farranest and Backrest
description: Farranest covers the core of Backrest. What matches, and what does not.
---

**Covers the core of [Backrest](https://github.com/garethgeorge/backrest).** Farranest schedules, monitors and restores restic backups across your machines. It does not create repositories and does not browse the file tree of a snapshot.

| Backrest feature | Farranest | Notes |
|---|---|---|
| Web UI | Yes | |
| Import existing restic repositories | Yes | |
| Create new repositories | No | Run `restic init` yourself. |
| Scheduled backups and maintenance (prune, check, forget) | Yes | Plans with a systemd calendar, retention, `check` and `prune`. |
| Browse snapshots and restore files | Partial | Lists snapshots and restores into a new folder. It does not browse the tree. |
| Notifications (Discord, Slack, shoutrrr, Gotify, Healthchecks) | Partial | Through a monitor on each task: ntfy, webhook and shoutrrr services. |
| Pre and post backup hooks | Partial | A hook before. None after. |
| Backends: S3, B2, Azure, GCS, SFTP, rclone | Yes | Those restic supports. |
| Linux, macOS, Windows, FreeBSD, Docker | Partial | Linux agent. |

## What Farranest adds

It shows the backups already running on your machines (restic, borg, kopia, rclone, vzdump and Proxmox Backup Server jobs) with a 35-day strip, and alerts when one fails, does not run or hangs. See [Backups with restic](../../backups/).
