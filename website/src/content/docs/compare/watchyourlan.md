---
title: Farranest and WatchYourLAN
description: Farranest covers the core of WatchYourLAN. What matches, and what does not.
---

**Covers the core of [WatchYourLAN](https://github.com/aceberg/WatchYourLAN).** Farranest finds devices on your network, alerts you to ones it has not seen, and can alert you when a device you watch goes away and comes back. It does not export to InfluxDB or Prometheus.

| WatchYourLAN feature | Farranest | Notes |
|---|---|---|
| Alert when a new host appears | Yes | One alert per device. |
| History of online and offline | Yes | A timeline per device of present and away periods and IP changes, kept 90 days. |
| Alert when a known host goes offline or comes back | Yes | Per device, after a wait you set (30 minutes by default). |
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
