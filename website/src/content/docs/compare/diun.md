---
title: Farranest and Diun
description: Farranest covers the core of Diun. What matches, and what does not.
---

**Covers the core of [Diun](https://github.com/crazy-max/diun).** Farranest tells you when a container has a newer image, for Docker. It does not read the other providers Diun supports.

| Diun feature | Farranest | Notes |
|---|---|---|
| Watch tags or digests and report changes | Yes | |
| Include and exclude tag filters | Yes | `farranest.update.pattern` and semver constraints. |
| Scheduled checks without an external cron | Yes | Time window and cycles. |
| Providers: Docker, Containerd, Kubernetes, Swarm, Nomad, Dockerfile, file | Partial | Docker only. |
| Override the image's OS and architecture | No | |
| Notifications: Gotify, mail, Slack, Telegram, Discord, Matrix, MQTT, AMQP, Pushover, Teams, Rocket.Chat, script, webhook | Partial | ntfy, webhook and shoutrrr services. No MQTT, AMQP or script. |
| Healthchecks integration to watch the watcher | Partial | Farranest calls a heartbeat URL of your choice, so an external service notices if it stops. |
| Registries with their own credentials | Partial | |

## What Farranest adds

Diun only notifies. Farranest can also apply the update, verify it and revert it. Set `farranest.update.auto: none` on a container to get Diun's behavior: notify and do nothing.
