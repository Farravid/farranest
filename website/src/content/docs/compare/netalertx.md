---
title: Farranest and NetAlertX
description: Farranest works alongside NetAlertX. What each one does to watch your network.
---

**Works alongside [NetAlertX](https://github.com/netalertx/NetAlertX).** NetAlertX finds devices in many more ways, including your router and DHCP server, and draws how they connect. Farranest does the common part, finding devices and alerting you to new ones, next to your services and machines.

This page compares against NetAlertX 26.12.0 (2026-12-17), from its [README](https://github.com/netalertx/NetAlertX#readme) and [documentation](https://docs.netalertx.com).

| NetAlertX feature | Farranest | Notes |
|---|---|---|
| ARP scan of the network | Yes | IPv4 subnets that you configure, up to a /22 each. |
| IPv6 devices | No | |
| SNMP discovery | No | |
| Import devices from UniFi, Omada, OpenWrt, MikroTik, FRITZ!Box, Pi-hole or DHCP leases | No | |
| Device names from mDNS, NetBIOS and DNS | Yes | |
| Port scan of devices with Nmap | No | |
| Alert on a new device | Yes | |
| Alert when a device disconnects or comes back | Yes | For the devices you choose to watch. |
| Alert when a device changes IP address | No | The change is recorded in the device's timeline. |
| History of each device | Yes | 90 days. |
| Network diagram of what connects to what | No | Farranest's [map](../../homelab-map/) shows services, containers and machines, not switches and ports. |
| Several sites sent to one instance | No | |
| Workflows that change devices automatically | No | |
| Your own plugins | No | |
| Home Assistant and MQTT | No | |
| 80+ notification services through Apprise | Partial | ntfy, a signed webhook and the services supported by [shoutrrr](https://github.com/nicholas-fedor/shoutrrr). |
| Website checks | Yes | See [Monitors](../../monitors/). |
| Internet speed test | No | |
| Wake-on-LAN | No | |
| Detection of unknown DHCP servers and rogue Wi-Fi access points | No | |
| API | Yes | |
| Prometheus metrics | Yes | Farranest exports [its own metrics](../../prometheus/), not one per network device. |

## When to pick NetAlertX

Pick NetAlertX if the network itself is what you want to watch: several VLANs or sites, IPv6, a managed router that already knows every client, or a diagram with switches and access points. It has many more ways to find a device, and you can write your own.

Its login is off by default and uses a single password, so turn it on before you open it to others. See its [security page](https://docs.netalertx.com/SECURITY/).

## Using both

Let NetAlertX scan the network and send the alerts about devices, and use Farranest for services, machines, containers and backups. In that case do not start `farranest-scanner`, which is a separate container, so that you do not get two alerts for each new device.

Farranest can check that the NetAlertX page answers, and shows a link to it on the Overview page.
