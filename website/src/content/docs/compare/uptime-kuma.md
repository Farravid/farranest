---
title: Farranest and Uptime Kuma
description: Farranest covers the core of Uptime Kuma. What matches, and what does not.
---

**Covers the core of [Uptime Kuma](https://github.com/louislam/uptime-kuma).** Farranest checks that services answer, confirms failures before alerting and keeps a history. It has one public status page, and lacks monitor types for databases and message queues, or Kuma's number of notification services.

| Uptime Kuma feature | Farranest | Notes |
|---|---|---|
| HTTP(S), TCP, keyword, JSON query, ping, DNS, push and Docker monitors | Yes | |
| Other 2.x monitor types: databases, MQTT, SMTP, SNMP, gRPC, RADIUS, Kafka, WebSocket, Steam | No | The list of check types is closed. |
| 90+ notification services | Partial | ntfy, a signed webhook and the services supported by [shoutrrr](https://github.com/nicholas-fedor/shoutrrr). |
| Intervals as short as 20 s | Yes | Minimum 10 s. |
| Retries before alerting | Yes | Three by default, with a retry interval that doubles. |
| Several status pages with your own domain | Partial | [One page](../../status-page/), on its own port, under any domain you point to it. No announcements written by hand, custom styles or password. |
| Latency chart | Yes | |
| Certificate information and expiry alerts | Yes | |
| Proxy for monitors | No | Checks always go direct, by design. |
| Two-factor login | Yes | TOTP, plus OIDC. |
| Many languages | Partial | English and Spanish. |
| Maintenance windows | Partial | Once, daily and weekly. Kuma also has cron and monthly. |
| Groups and tags | Yes | |
| HTTP checks with your own method, headers, body and auth | Yes | Basic and bearer authentication; no NTLM, mTLS or OAuth2. |
| Push monitors with a URL and token | Yes | |

## What Farranest adds

Checks come from discovery rather than typing, and Farranest ties them to machines, containers and updates: a failing check shows the container's logs and the machine's state next to it. See [Introduction](../../introduction/).

## Moving from Kuma

Farranest imports Kuma 2's database: the monitors, notification channels and maintenance windows it has an equivalent for, with a list of what it leaves out and why. See [Migrate from Uptime Kuma](../../migrate-uptime-kuma/).
