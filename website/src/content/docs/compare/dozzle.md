---
title: Farranest and Dozzle
description: Farranest works alongside Dozzle. What each one does with container logs.
---

**Works alongside [Dozzle](https://github.com/amir20/dozzle).** Dozzle is a dedicated log viewer, with regex and SQL queries, several logs side by side and alerts on log lines. Farranest shows a container's logs next to its checks, updates and incidents.

This page compares against Dozzle 11.6.7 (2026-12-25), from its [README](https://github.com/amir20/dozzle#readme), [documentation](https://dozzle.dev) and [release notes](https://github.com/amir20/dozzle/releases).

| Dozzle feature | Farranest | Notes |
|---|---|---|
| Live container logs in the browser | Yes | |
| Text search in logs | Yes | The built-in AI and MCP clients can also limit a search to a time range. |
| Regex search | No | |
| SQL queries on logs | No | |
| Several logs on one screen | No | One container at a time. |
| Log level detection | No | |
| Alerts on log lines | No | Farranest alerts on container state, and the alert includes the last log lines. |
| Alerts on container metrics and events | Partial | Farranest alerts when a container is down, unhealthy or restarting. It has no thresholds for a container's CPU or memory. |
| Live CPU and memory per container | Yes | Neither tool is a long-term metrics store. |
| Several Docker hosts through an agent | Yes | |
| Swarm and Kubernetes | No | |
| Podman | No | |
| Start, stop and restart containers | Yes | |
| Update containers, with rollback | Yes | Farranest updates Compose services. |
| Users with roles | Yes | |
| Sign-in through OIDC or a proxy header | Yes | |
| MCP server | Yes | See [MCP](../../mcp/). |

Neither tool keeps its own archive of logs: when a container is removed, its logs go with it. Dozzle Cloud, an optional hosted service with a free plan, adds history.

## When to pick Dozzle

Pick Dozzle if reading logs is the main thing you need. It is a small image (about 7 MB compressed), and its search and split view are better than Farranest's. It is also the one to use on Swarm, Kubernetes or Podman.

Dozzle sends anonymous usage data to Google Analytics by default. Start it with `--no-analytics` to turn that off.

## Using both

Let Farranest tell you that a service is down and show the last log lines. Open Dozzle to search further or to compare several containers. Add Dozzle as a service in Farranest to have its link on the Overview page.

If both can update containers on the same host, use only one of them for that.
