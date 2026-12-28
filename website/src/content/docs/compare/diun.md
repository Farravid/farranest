---
title: Farranest and Diun
description: Farranest replaces Diun. What matches, and what does not.
---

**Replaces [Diun](https://github.com/crazy-max/diun).** Farranest tells you when a container has a newer image, for Docker. Keep Diun if you watch images from containerd, Kubernetes, Swarm, Nomad, Dockerfiles or a file list.

This page compares against Diun 4.34.0 (2026-11-19), from its [documentation](https://crazymax.dev/diun/) and [release notes](https://github.com/crazy-max/diun/releases).


| Diun feature | Farranest | Notes |
|---|---|---|
| Watch tags or digests and report changes | Yes | |
| Include and exclude tag filters | Partial | `farranest.update.pattern` and semver constraints say which tags to include. There is no exclude filter. |
| Scheduled checks without an external cron | Yes | Time window and cycles. |
| Providers: Docker, Containerd, Kubernetes, Swarm, Nomad, Dockerfile, file | Partial | Docker only. |
| Override the image's OS and architecture | No | |
| Notifications: Gotify, mail, Slack, Telegram, Discord, Matrix, MQTT, AMQP, Pushover, Teams, Rocket.Chat, script, webhook | Partial | ntfy, webhook and shoutrrr services. No MQTT, AMQP or script. |
| Healthchecks integration to watch the watcher | Yes | Farranest calls a heartbeat URL of your choice, so an external service notices if it stops. |
| Registries with their own credentials | Yes | |
| Report newer versions than the running tag (4.34) | Yes | |
| Notify without applying anything | Yes | `farranest.update.auto: none`. |
| Prometheus metrics (4.32) | Partial | Only the count of pending updates. |

## What Farranest adds

Diun only notifies. Farranest can also apply the update, verify it and revert it. Set `farranest.update.auto: none` on a container to get Diun's behavior: notify and do nothing.
