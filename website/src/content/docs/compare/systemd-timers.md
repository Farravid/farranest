---
title: Farranest and systemd timers
description: Farranest generates and manages systemd timers. It does not replace them.
---

**Front end for systemd timers.** Farranest does not replace systemd's scheduler. It writes timers and services for you and shows their state. It is useful if you would rather not edit unit files by hand. It makes no claim to cover every option.

| systemd feature | Farranest | Notes |
|---|---|---|
| `OnCalendar` | Yes | |
| `OnUnitActiveSec`, `OnUnitInactiveSec` | Yes | As `every` and `after`. |
| `OnBootSec` | Partial | `boot` uses a service in `multi-user.target`, not a timer. |
| `Persistent` | Yes | |
| `.path` units (`DirectoryNotEmpty`) | Yes | As `path <dir>`. |
| `RandomizedDelaySec`, `AccuracySec`, `FixedRandomDelay`, `WakeSystem` | No | |
| `OnStartupSec`, `OnActiveSec`, `OnClockChange`, `OnTimezoneChange` | No | |
| Status, last result, run now, timeouts | Yes | |
| Dependencies (`After=`, `Wants=`, `RequiresMountsFor=`) | Yes | |

It also detects timers you wrote by hand and can adopt them, on machines whose agent accepts tasks (`--tasks`).
