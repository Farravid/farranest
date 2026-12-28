---
title: Farranest and Watchtower
description: Farranest replaces Watchtower, which is archived. What matches, and what does not.
---

**Replaces [Watchtower](https://github.com/containrrr/watchtower).** Farranest updates containers on its own too, and undoes the update if the container does not come back. The original repository was archived on 2025-12-17; a [maintained fork](https://github.com/nicholas-fedor/watchtower) (1.26.0, 2026-12-23) adds per-container schedules, image signature verification and git monitoring.

This page compares against Watchtower 1.7.1, from its [documentation](https://containrrr.dev/watchtower/arguments/).


| Watchtower feature | Farranest | Notes |
|---|---|---|
| Pull a new image and recreate the container with the same options | Yes | |
| Periodic and scheduled checks | Yes | Time window, 03:00 to 06:00 by default. |
| Monitor only | Yes | `farranest.update.auto: none`. |
| Select containers by label, name or scope | Partial | Labels and pinning. No `scope`. |
| Clean up old images | Partial | Dangling images and build cache can be pruned by hand, on Farranest's own host only. Not after every update. |
| Rolling restart | Partial | Up to 3 at a time, from different compose projects. |
| Lifecycle hooks before and after updates | No | |
| Notifications through shoutrrr and templates | Yes | The same library, with [your own title and body](../../notifications/). |
| HTTP API to trigger updates | Yes | With an API key. |
| Prometheus metrics of update runs | Partial | Only the count of pending updates. |
| Restart linked containers | No | Only the updated service is recreated. Containers that share its network would be left without one, so Farranest does not update such a container on its own. |
| Run once and exit | No | |
| Remote hosts and private registries | Yes | |

## What Farranest adds

Watchtower does not undo an update that breaks a service. Farranest verifies the container after 10 minutes and reverts if it did not come back, and it can make the change through git instead of changing the host behind your back.
