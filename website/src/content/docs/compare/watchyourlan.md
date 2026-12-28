---
title: Farranest and WatchYourLAN
description: Farranest replaces WatchYourLAN. What matches, and what does not.
---

**Replaces [WatchYourLAN](https://github.com/aceberg/WatchYourLAN).** Farranest finds devices on your network, alerts you to ones it has not seen and keeps their history. Keep WatchYourLAN if you send the data of each device to InfluxDB or Prometheus, or store it in PostgreSQL.

This page compares against WatchYourLAN 2.1.4 (2025-09-10), from its [README](https://github.com/aceberg/WatchYourLAN/tree/2.1.4#readme) and [source code](https://github.com/aceberg/WatchYourLAN/tree/2.1.4).


| WatchYourLAN feature | Farranest | Notes |
|---|---|---|
| Alert when a new host appears | Yes | One alert per device. |
| History of online and offline | Yes | A timeline per device of present and away periods and IP changes, kept 90 days. |
| List of all hosts | Yes | |
| Export to InfluxDB2 or Prometheus | Partial | A [Prometheus endpoint](../../prometheus/) with device counts, not one series per device. No InfluxDB. |
| Several interfaces and VLANs, with your own `arp-scan` arguments | Partial | Its own ARP sweep of the subnets you configure. |
| Name a host and mark it as known | Yes | Plus groups and notes. |
| Configurable scan interval | Yes | 1 to 60 minutes, 5 by default (*Settings → Network scanner*). |
| Notifications through shoutrrr | Yes | Plus ntfy and a webhook. |
| PostgreSQL as the database | No | SQLite. |
| REST API | Yes | |

## What Farranest adds

Built-in sign-in, an alert when a device you watch goes away or comes back, vendor names from the MAC address, names from mDNS, NetBIOS and reverse DNS, and the link to the rest of your inventory.
