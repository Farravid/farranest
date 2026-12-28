---
title: Farranest and Uptime Kuma
description: Farranest replaces Uptime Kuma. What matches, and what does not.
---

**Replaces [Uptime Kuma](https://github.com/louislam/uptime-kuma).** Farranest checks that services answer, confirms failures before alerting, keeps a history and publishes a status page. Keep Uptime Kuma if you monitor databases or message queues directly, or need several status pages with hand-written announcements.

This page compares against Uptime Kuma 2.5.13 (2026-12-01), from its [README](https://github.com/louislam/uptime-kuma/blob/2.5.13/README.md) and [source code](https://github.com/louislam/uptime-kuma/tree/2.5.13).


| Uptime Kuma feature | Farranest | Notes |
|---|---|---|
| HTTP(S), TCP, keyword, JSON query, ping, DNS, push and Docker monitors | Yes | |
| Other 2.x monitor types: databases, MQTT, SMTP, SNMP, gRPC, RADIUS, Kafka, WebSocket, Steam | No | The list of check types is closed. |
| 90+ notification services | Partial | ntfy, a signed webhook and the services supported by [shoutrrr](https://github.com/nicholas-fedor/shoutrrr). |
| Intervals as short as 20 s | Yes | Minimum 10 s. |
| Retries before alerting | Yes | Three by default, with a retry interval that doubles. |
| Several status pages with your own domain | Partial | [One page](../../status-page/), on its own port, under any domain you point to it. It lists open and recent incidents. No announcements written by hand or custom styles. |
| Latency chart | Yes | |
| Certificate information and expiry alerts | Yes | |
| Proxy for monitors | No | Checks always go direct, by design. |
| Two-factor login | Yes | TOTP, plus OIDC. |
| Many languages | Partial | English and Spanish. |
| Maintenance windows | Partial | Once, daily and weekly. Kuma also has cron and monthly. |
| Groups and tags | Yes | |
| HTTP checks with your own method, headers, body and basic or bearer auth | Yes | |
| NTLM, mTLS and OAuth2 authentication for HTTP checks | No | |
| Domain expiry alerts | Yes | |
| Repeat the notification while a monitor stays down | No | |
| Status badges | No | |
| Push monitors with a URL and token | Yes | |

## What Farranest adds

Checks come from discovery rather than typing, and Farranest ties them to machines, containers and updates: a failing check shows the container's logs and the machine's state next to it. See [Introduction](../../introduction/).

## Moving from Kuma

Farranest imports Kuma 2's database: the monitors, notification channels and maintenance windows it has an equivalent for, with a list of what it leaves out and why. See [Migrate from Uptime Kuma](../../migrate-uptime-kuma/).
