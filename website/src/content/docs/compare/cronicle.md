---
title: Farranest and Cronicle
description: Farranest covers the core of Cronicle. What matches, and what does not.
---

**Covers the core of [Cronicle](https://github.com/jhuckaby/Cronicle).** Farranest runs scripts on a schedule on your machines and shows their results. It has no plugin system, categories, queues or failover. Cronicle v1 reaches end of life on 2026-12-31 according to its own README.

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
| Webhooks | Yes | |
| REST API to schedule and run | Yes | |
| API keys | Yes | |
| Categories and server groups | No | |

## What Farranest adds

Tasks run as systemd timers, so they survive a restart of Farranest and use tools you already know. Besides calendars they can run after another task, at boot or when a folder stops being empty.
