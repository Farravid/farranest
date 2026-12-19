---
title: Farranest and WatchYourLAN
description: Farranest covers the core of WatchYourLAN. What matches, and what does not.
---

**Covers the core of [WatchYourLAN](https://github.com/aceberg/WatchYourLAN).** Farranest finds devices on your network and alerts you to ones it has not seen. It does not export to InfluxDB or Prometheus, and it does not keep an online and offline timeline.

| WatchYourLAN feature | Farranest | Notes |
|---|---|---|
| Alert when a new host appears | Yes | One alert per device. |
| History of online and offline | Partial | Current state, first seen and last seen. No timeline of outages. |
| List of all hosts | Yes | |
| Export to InfluxDB2 or Prometheus | No | |
| Scan by interface or subnet | Yes | Its own ARP sweep with configurable subnets. No `arp-scan`. |
| Custom name, group and notes per host | Yes | |
| Configurable scan interval | Yes | 1 to 60 minutes, 5 by default (*Settings → Network scanner*). |
| Notifications through shoutrrr | Yes | Plus ntfy and a webhook. |
| PostgreSQL as the database | No | SQLite. |
| Built-in authentication | Yes | WatchYourLAN relies on an external SSO. |

## What Farranest adds

Vendor names from the MAC address, names from mDNS, NetBIOS and reverse DNS, and the link to the rest of your inventory.
