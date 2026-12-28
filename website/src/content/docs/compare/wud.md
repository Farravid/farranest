---
title: Farranest and What's Up Docker
description: Farranest replaces What's Up Docker (WUD). What matches, and what does not.
---

**Replaces [What's Up Docker](https://github.com/getwud/wud).** For hosts that run Docker and Compose, Farranest watches and updates containers. Keep WUD for Swarm, Kubernetes or Nomad, or if you rely on its triggers or registry webhooks.

This page compares against WUD 9.12.0 (2026-12-26), from its [repository](https://github.com/getwud/wud#readme) and [release notes](https://github.com/getwud/wud/releases).


| WUD feature | Farranest | Notes |
|---|---|---|
| Watch local and remote Docker containers | Yes | Remote hosts through the agent. |
| Swarm, Kubernetes, Nomad | No | |
| Registries: Docker Hub, GHCR, GCR, ECR, ACR, Quay, GitLab, Gitea/Forgejo, Codeberg, LSCR, custom | Partial | Docker Hub, GHCR, lscr, Quay, Codeberg and generic v2 registries. No dedicated ECR, GCR or ACR. |
| 30+ notification and automation triggers | Partial | ntfy, webhook, shoutrrr services. |
| Automatic update (pull and recreate) | Yes | Through a commit, the host's compose file, or in place. |
| Registry webhooks that trigger a check | No | |
| Tag filters: semver, regex, include/exclude, pinning | Partial | `semver`, `pattern`, `pinned` and `digest` strategies. A pattern says which tags to include. There is no exclude filter, but you can skip one version by hand. |
| Reads `wud.*` labels | Partial | `wud.watch`, `wud.tag.include` and `wud.trigger.include`. Not `wud.tag.exclude` or `wud.tag.transform`. |
| Web UI and REST API | Yes | |
| Prometheus metrics, Grafana | Partial | The [metrics endpoint](../../prometheus/) counts pending updates. No Grafana dashboard. |
| Authentication with roles and OIDC | Yes | |
| One-shot CLI mode for CI or cron | No | |
| Rollback to the previous version | Yes | By hand, or on its own when the new container does not come back. |
| MCP server | Yes | |
| Cooldown before an update applies | Yes | A minimum age. |
| Update history | Yes | |
| OpenAPI description | Yes | |
| Hooks before and after an update | No | |

## What Farranest adds

A minimum age before an update applies on its own, release notes, a risk estimate, verification after the update and an automatic revert, and a commit or pull request to your Gitea, Forgejo or GitHub repository so git stays in step with what runs.

## Moving from WUD

Farranest reads `wud.watch`, `wud.tag.include` and `wud.trigger.include`, so containers keep those settings. Update checking is off until you turn it on under *Settings → Update policy*.
