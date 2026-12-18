---
title: Compare
description: How Farranest compares with Uptime Kuma, Beszel, What's Up Docker, Diun, Watchtower, WatchYourLAN, Backrest, Cronicle and systemd timers.
---

Farranest overlaps with several tools you may already run. These pages compare feature by feature, from each project's own documentation and from what Farranest's code does, as of December 2026.

We use two labels, and we are strict about them:

- **Replaces** means Farranest does everything the project's main features do. No tool earns this label yet.
- **Covers the core of** means Farranest does the main job but not every feature, and the page lists what is missing.

If you rely on something the page lists as missing, keep the other tool. Mixing them is fine: Farranest can watch what they do.

| Tool | What it does | Verdict |
|---|---|---|
| [Uptime Kuma](uptime-kuma/) | Uptime monitoring and status pages | Covers the core of |
| [Beszel](beszel/) | Server and container metrics | Covers the core of |
| [What's Up Docker](wud/) | Container image update watcher | Covers the core of |
| [Diun](diun/) | Image update notifications | Covers the core of |
| [Watchtower](watchtower/) | Automatic container updates (archived) | Covers the core of |
| [WatchYourLAN](watchyourlan/) | New devices on the LAN | Covers the core of |
| [Backrest](backrest/) | Web UI for restic | Covers the core of |
| [Cronicle](cronicle/) | Scheduled jobs on several servers | Covers the core of |
| [systemd timers](systemd-timers/) | The scheduler Farranest builds on | Front end, not a replacement |

Found a mistake, or a feature Farranest has gained since? Please [open an issue](https://github.com/Farravid/farranest/issues) or a pull request against the page.
