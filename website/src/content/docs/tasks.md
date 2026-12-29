---
title: Scheduled tasks
description: Run bash scripts on your machines on a schedule, as systemd timers.
---

Farranest runs bash scripts on your machines and shows when each one ran and how it ended. It writes a systemd service and timer for each task, so tasks keep running while Farranest is stopped.

The machine's agent must accept tasks, which is the `--tasks` option of the [install script](../add-machines/#on-another-machine). Tasks run as root.

## Create a task

Open **Tasks**, add a task, choose the machine, write the script and choose when it runs:

- On a calendar, such as every day at 03:00.
- Every so often.
- At boot.
- When a folder stops being empty.
- Only by hand.

**Run now** starts it at once. The task's page shows its log and past runs.

It also detects timers you wrote by hand and can adopt them.

## systemd coverage

Farranest does not replace systemd's scheduler and does not cover every option.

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
