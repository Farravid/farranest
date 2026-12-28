---
title: Farranest and Healthchecks
description: Farranest works alongside Healthchecks. What each one does to watch scheduled jobs.
---

**Works alongside [Healthchecks](https://github.com/healthchecks/healthchecks).** Healthchecks knows cron schedules, measures how long each job takes and keeps its output. Farranest has simpler push monitors, and also reads the results of systemd timers and backups by itself.

This page compares against Healthchecks 5.1 (2026-12-14), from its [README](https://github.com/healthchecks/healthchecks#readme) and its documentation on [run times](https://healthchecks.io/docs/measuring_script_run_time/) and [failures](https://healthchecks.io/docs/signaling_failures/).

| Healthchecks feature | Farranest | Notes |
|---|---|---|
| Alert when a job does not ping in time | Yes | A [push monitor](../../monitors/) with a URL and token. |
| Period and grace time | Yes | |
| Cron expression as the expected schedule | No | A push monitor only has a period. |
| Pings by HTTP | Yes | |
| Pings by email | No | |
| Report a failure right away | Yes | `status=down` in the push URL, with a message of up to 200 characters. |
| Exit code in the ping URL | No | Your script has to turn it into `status=down`. |
| Start signal and job duration | No | For push monitors. Farranest does record the duration of its own tasks. |
| Job output stored with the ping | No | The body of a push is not read. |
| 25+ notification integrations | Partial | ntfy, a signed webhook and the services supported by [shoutrrr](https://github.com/nicholas-fedor/shoutrrr). |
| Weekly and monthly reports | Yes | A weekly summary of alerts and changes, when there is something to tell, and a monthly availability report, off by default. |
| Hourly or daily reminders while a check is down | No | |
| Public status badges | No | Farranest has a [status page](../../status-page/) instead. |
| Projects with their own team members | No | Farranest has users with permissions, but one shared set of monitors. |
| Two-factor sign-in with WebAuthn | No | Farranest uses TOTP codes. |
| Sign-in through a proxy header | Yes | |
| Management API | Yes | |
| PostgreSQL or MySQL as the database | No | SQLite only. |

## When to pick Healthchecks

Pick Healthchecks if you have many cron jobs, if they run at irregular times that need a cron expression, or if you want to see each run's duration and output. It also suits a team that splits its checks into projects.

There is a hosted version at [healthchecks.io](https://healthchecks.io). It runs outside your home, so it can tell you when the whole homelab is offline.

## Using both

Keep your cron jobs on Healthchecks, and use Farranest for services, machines and containers. Healthchecks only receives pings, so Farranest can check that Healthchecks itself is up.

Farranest can also ping an outside address regularly. Point that heartbeat at a check on healthchecks.io, or on a Healthchecks instance on another machine, and you get an alert when Farranest itself stops. See [Notifications](../../notifications/).

For new scripts you can use [Farranest's own tasks](../../tasks/), which run on a schedule and keep their output without any ping.
