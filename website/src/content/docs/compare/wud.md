---
title: Farranest and What's Up Docker
description: Farranest covers the core of What's Up Docker (WUD). What matches, and what does not.
---

**Covers the core of [What's Up Docker](https://github.com/getwud/wud).** For a host that runs Docker and Compose, Farranest watches and updates containers the same way. It does not cover other orchestrators, WUD's 30-plus triggers, registry webhooks or Prometheus metrics.

| WUD feature | Farranest | Notes |
|---|---|---|
| Watch local and remote Docker containers | Yes | Remote hosts through the agent. |
| Swarm, Kubernetes, Nomad | No | |
| Registries: Docker Hub, GHCR, GCR, ECR, ACR, Quay, GitLab, Gitea/Forgejo, Codeberg, LSCR, custom | Partial | Docker Hub, GHCR, lscr, Quay, Codeberg and generic v2 registries. No dedicated ECR, GCR or ACR. |
| 30+ notification and automation triggers | Partial | ntfy, webhook, shoutrrr services and runbooks. |
| Automatic update (pull and recreate) | Yes | Through a commit, the host's compose file, or in place. |
| Registry webhooks that trigger a check | No | |
| Tag filters: semver, regex, include/exclude, pinning | Yes | `semver`, `pattern`, `pinned` and `digest` strategies. |
| Reads `wud.*` labels | Yes | |
| Web UI and REST API | Yes | |
| Prometheus metrics, Grafana | No | |
| Authentication with roles and OIDC | Yes | |
| One-shot CLI mode for CI or cron | No | |

## What Farranest adds

A minimum age before an update applies on its own, release notes, a risk estimate, verification after the update and an automatic revert, and a commit or pull request to your Gitea, Forgejo or GitHub repository so git stays in step with what runs.

## Moving from WUD

Farranest reads `wud.watch`, `wud.tag.include`, `wud.tag.transform` and `wud.trigger.include`, so containers keep their settings. Update checking is off until you turn it on under *Settings → Update policy*.
