---
title: Farranest and Docker managers
description: Farranest works alongside Portainer and Dockge. What each one does with your containers.
---

**Works alongside [Portainer](https://github.com/portainer/portainer) and [Dockge](https://github.com/louislam/dockge).** They create and edit stacks, which Farranest does not. Farranest watches what is already running, alerts you when it fails and updates it.

This page compares against Portainer CE 2.45.6 LTS (2026-12-17), from its [README](https://github.com/portainer/portainer#readme) and [documentation](https://docs.portainer.io), and Dockge 1.5.0 (2025-03-30), from its [README](https://github.com/louislam/dockge#readme) and [release notes](https://github.com/louislam/dockge/releases). A "No" for either of them means their documentation does not mention it.

| Feature | Farranest | Portainer CE | Dockge | Notes |
|---|---|---|---|---|
| Create and delete Compose stacks | No | Yes | Yes | |
| Edit a compose file in the browser | Partial | Yes | Yes | Farranest has no editor. Its AI, or an API key with `admin`, changes an existing file, shows the difference and puts the old file back if the app fails. Off until you allow it on each machine. |
| Start, stop and restart | Yes | Yes | Yes | Farranest acts on containers, Dockge on whole stacks. |
| Create, duplicate and remove single containers | No | Yes | No | |
| Container logs | Yes | Yes | Yes | |
| CPU and memory per container | Yes | Yes | No | |
| Shell in the browser | No | Yes | Yes | Dockge's console is off by default since 1.5.0. |
| Pull, build and remove images | Partial | Yes | Partial | Farranest pulls images when it updates, and removes dangling images on its own host only. Dockge pulls a stack's images. |
| Manage volumes and networks | No | Yes | No | |
| Tell you that an image has an update | Yes | No | No | In Portainer this indicator is part of the Business Edition. |
| Update a stack's images | Yes | Yes | Yes | By hand in Portainer and Dockge. Farranest can also do it by itself, according to the policy you set. |
| Several Docker hosts | Yes | Yes | Yes | All three use an agent. |
| Swarm and Kubernetes | No | Yes | No | |
| Podman | No | Yes | Yes | |
| Templates for new apps | No | Yes | No | |
| Convert `docker run` to Compose | No | No | Yes | |
| Deploy stacks from a Git repository | No | Yes | No | Farranest can write an image update to your repository, as a commit or a pull request, but it does not deploy from it. |
| Sign-in with OAuth or LDAP | Partial | Yes | No | Farranest supports OIDC, not LDAP. |

Portainer's documentation describes automatic updates of a stack from Git, but its README lists GitOps among the additions of the Business Edition. Check that it is in the Community Edition before you depend on it.

## When to pick Portainer or Dockge

Pick **Portainer** to manage everything in Docker from the browser, or if you use Swarm or Kubernetes. Pick **Dockge** if you only use Compose and want a simple editor that keeps your files as normal files on disk.

Three newer managers also deserve a look:

- [Komodo](https://komo.do/docs/intro) (2.4.0) builds and deploys from Git across many servers, and can redeploy when an image changes.
- [Arcane](https://getarcane.app/docs) (3.5.1) manages containers, images, volumes and networks, with automatic updates and vulnerability scans.
- [Dockhand](https://dockhand.pro) (1.0.62) adds a file browser, deployment from Git and scheduled updates that scan the new image first. It is free for homelabs; commercial use needs a license.

## Using both

Create and change your stacks in Portainer or Dockge, and let Farranest watch them, alert you and handle updates. Farranest finds the containers by itself.

Choose one tool to apply updates. If your stacks come from Git, or if Komodo, Arcane or Dockhand already updates them, leave automatic updates off in Farranest and use it only to see what is new.
