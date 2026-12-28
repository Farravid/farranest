---
title: Farranest and Cronicle
description: Farranest and Cronicle. What matches, and what does not.
---

[Cronicle](https://github.com/jhuckaby/Cronicle) schedules jobs on several servers. Farranest runs scripts on a schedule, but lacks most of Cronicle's features, so it is not listed as a replacement. Cronicle v1 reaches end of life on 2026-12-31 according to its README; its successor is [xyOps](https://github.com/pixlcore/xyops).

This page compares against Cronicle 0.9.150 (2026-12-23), from its [README](https://github.com/jhuckaby/Cronicle#readme).


| Cronicle feature | Farranest | Notes |
|---|---|---|
| One server or several | Yes | An agent on each machine. |
| Failover to backup servers | No | |
| Auto-discovery of nearby servers | Partial | The hub's own host pairs by itself; other agents use a token. |
| Live status and log viewer | Partial | Unit logs, and live logs for containers. |
| Plugins in any language | Partial | The bash script is the plugin. No reusable plugins. |
| Schedule in several time zones | No | One time zone setting. |
| Queue for long events | No | `Requires`, `RequiresMounts` and a lock. |
| CPU and memory per job | No | |
| Historical stats with charts | Partial | Duration and streak per task. |
| Webhooks when a job starts and finishes | Partial | A signed webhook for alerts, such as a failed task. |
| REST API to schedule and run | Partial | The API runs manual tasks. |
| API keys | Yes | |
| Categories and server groups | No | |

## What Farranest adds

Tasks run as systemd timers, so they survive a restart of Farranest and use tools you already know. Besides calendars they can run after another task, at boot or when a folder stops being empty.
