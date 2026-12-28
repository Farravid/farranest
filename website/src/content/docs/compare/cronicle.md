---
title: Farranest and Cronicle
description: Farranest replaces Cronicle. What matches, and what does not.
---

**Replaces [Cronicle](https://github.com/jhuckaby/Cronicle).** Both run your scripts on a schedule on several machines, with their logs and history. Keep Cronicle if you need failover between servers, a queue for long jobs or the CPU and memory of each job. Cronicle v1 reaches end of life on 2026-12-31 according to its README; its successor is [xyOps](https://github.com/pixlcore/xyops).

This page compares against Cronicle 0.9.150 (2026-12-23), from its [README](https://github.com/jhuckaby/Cronicle#readme).


| Cronicle feature | Farranest | Notes |
|---|---|---|
| One server or several | Yes | An agent on each machine. |
| Failover to backup servers | No | |
| Auto-discovery of nearby servers | Partial | The hub's own host pairs by itself; other agents use a token. |
| Live status and log viewer | Partial | Unit logs, and live logs for containers. |
| Plugins in any language | Partial | The bash script is the plugin. No reusable plugins. |
| Schedule in several time zones | Yes | A systemd calendar can end with a time zone, such as `*-*-* 03:00 Europe/Berlin`. Without one it uses the machine's time. |
| Queue for long events | No | `Requires`, `RequiresMounts` and a lock. |
| CPU and memory per job | No | |
| Historical stats with charts | Partial | Per task: a chart of run durations, the number of failures and the last 35 days. No statistics for all tasks together. |
| Webhooks when a job starts and finishes | Partial | A signed webhook for alerts, such as a failed task. |
| REST API to schedule and run | Yes | With an `admin` key the API creates, schedules and runs tasks. Deleting one waits for approval. |
| API keys | Yes | |
| Categories and server groups | No | |

## What Farranest adds

Tasks run as systemd timers, so they survive a restart of Farranest and use tools you already know. Besides calendars they can run at an interval, at boot or when a folder stops being empty.
