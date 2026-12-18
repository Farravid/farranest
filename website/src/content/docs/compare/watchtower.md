---
title: Farranest and Watchtower
description: Farranest covers the core of Watchtower, which is archived. What matches, and what does not.
---

**Covers the core of [Watchtower](https://github.com/containrrr/watchtower).** Farranest updates containers on its own, like Watchtower, but does not copy all of its arguments. The Watchtower repository is archived and no longer maintained.

| Watchtower feature | Farranest | Notes |
|---|---|---|
| Pull a new image and recreate the container with the same options | Yes | |
| Periodic and scheduled checks | Yes | Time window, 03:00 to 06:00 by default. |
| Monitor only | Yes | `farranest.update.auto: none`. |
| Select containers by label, name or scope | Partial | Labels and pinning. No `scope`. |
| Clean up old images | Partial | Dangling images and build cache can be pruned with approval, not after every update. |
| Rolling restart | Partial | Up to 3 at a time, from different compose projects. |
| Lifecycle hooks before and after updates | Partial | A hook before, through runbooks. |
| Notifications through shoutrrr and templates | Partial | The same shoutrrr library, without custom templates. |
| HTTP API to trigger updates, metrics | Partial | A REST API with keys. No Prometheus metrics. |
| Run once and exit | No | |
| Remote hosts and private registries | Yes | |

## What Farranest adds

Watchtower does not undo an update that breaks a service. Farranest verifies the container after 10 minutes and reverts if it did not come back, and it can make the change through git instead of changing the host behind your back.
