---
title: Farranest and Scrutiny
description: Farranest works alongside Scrutiny. What each one does with SMART data.
---

**Works alongside [Scrutiny](https://github.com/AnalogJ/scrutiny).** Scrutiny judges disks with thresholds taken from real-world failure rates, which Farranest does not have. Farranest uses a short list of fixed rules and shows the disk next to the machine and services that depend on it.

This page compares against Scrutiny 0.11.0 (2026-12-16), from its [README](https://github.com/AnalogJ/scrutiny#readme) and [release notes](https://github.com/AnalogJ/scrutiny/releases).

| Scrutiny feature | Farranest | Notes |
|---|---|---|
| Automatic detection of drives | Yes | SATA, SAS, NVMe and eMMC. Linux only. |
| Thresholds based on real-world failure rates | No | |
| Alert when SMART reports a failure | Yes | |
| Alert when attributes get worse | Partial | Fixed rules: a rise within 24 hours in reallocated, pending or uncorrectable sectors, media errors or CRC errors; wear of 90 % or more on NVMe and eMMC; a failed self-test. |
| Thresholds you can change per drive | No | |
| History of SMART attributes | Partial | One year of temperature and of the counters that signal damage. The web UI charts only the temperature. |
| Temperature history | Yes | No alert on disk temperature. |
| Total bytes read and written | Partial | NVMe drives only, as the data units the drive reports. |
| RAID controllers supported by smartctl | Partial | Only the drives that `smartctl --scan-open` finds by itself. You cannot add one by hand. |
| Several machines reporting to one hub | Yes | Through the Farranest agent, installed with `--smart`. |
| Mute one drive | Yes | Each drive is a monitor, and you can pause it. |
| Alert when a drive stops reporting | No | After 6 hours without a reading the monitor shows as inconclusive, without an alert. |
| Notifications to many services | Yes | ntfy, a signed webhook and the services supported by [shoutrrr](https://github.com/nicholas-fedor/shoutrrr). |
| Your own script as a notification | No | |
| Collectors for FreeBSD, macOS and Windows | No | Farranest reads SMART on Linux only. |

## When to pick Scrutiny

Pick Scrutiny if you have many disks or older ones, and want to know which to replace first. Its thresholds can warn about a drive that its maker still reports as healthy. Pick it too if your disks are behind a RAID controller that needs its own settings, or if you want to set the thresholds for each drive.

Scrutiny describes itself as a work in progress. A separate [fork by Starosdev](https://github.com/Starosdev/scrutiny) (2.4.0, 2026-12-28) lists ZFS pools, Prometheus metrics and Home Assistant support among its additions. Farranest does not check the health of ZFS pools either.

## Using both

Both only read SMART data, so they can run on the same machine. Scrutiny collects once a day by default and Farranest every 5 minutes, so Farranest sees a sudden failure sooner and Scrutiny gives the better long-term judgement.

A failing disk can alert you twice. To avoid that, pause the disk monitors in Farranest and keep Scrutiny's notifications.
