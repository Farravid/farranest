---
title: Farranest and Backrest
description: Farranest covers the core of Backrest. What matches, and what does not.
---

**Covers the core of [Backrest](https://github.com/garethgeorge/backrest).** Farranest schedules, monitors and restores restic backups across your machines.

| Backrest feature | Farranest | Notes |
|---|---|---|
| Web UI | Yes | |
| Import existing restic repositories | Yes | |
| Create new repositories | Yes | With restic 0.17 or newer on the machine. |
| Scheduled backups and maintenance (prune, check, forget) | Yes | Plans with a systemd calendar, retention, `check` and `prune`. |
| Browse snapshots and restore files | Yes | Restores go into a new folder, never over the originals. |
| Notifications (Discord, Slack, shoutrrr, Gotify, Healthchecks) | Partial | Through a monitor on each task: ntfy, webhook and shoutrrr services. |
| Pre and post backup hooks | Partial | A hook before. None after. |
| Backends: S3, B2, Azure, GCS, SFTP, rclone | Partial | Local folders, SFTP and rclone. S3, B2, Azure and GCS through rclone. |
| Linux, macOS, Windows, FreeBSD, Docker | Partial | Backups need the Linux agent. The Windows agent only measures. |

## What Farranest adds

It shows the backups already running on your machines (restic, borg, kopia, rclone, vzdump and Proxmox Backup Server jobs) with a 35-day strip, and alerts when one fails, does not run or hangs. See [Backups with restic](../../backups/).
