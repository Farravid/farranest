---
title: Notifications
description: Send alerts to ntfy, to dozens of services through shoutrrr, or to a signed webhook.
---

Farranest alerts only on confirmed failures. A check retries (three times by default, with an interval that doubles; a push monitor alerts at the first failure) before an alert opens, and a recovery message follows when it closes. Flapping services are grouped into one alert.

Set channels under *Settings → Alerts*. Each has a test button. ntfy, the shoutrrr channels and the quiet hours can also be set from a YAML file: see [Configuration as code](../configuration-as-code/).

Notices are written in English. To get them in Spanish, set *Language of notices* under *Settings → Alerts → This server*. The same setting decides the language of summaries and AI answers that leave the web. The web itself follows each person's language choice.

Alert links point to the *Farranest address* set in the same block, so set it before relying on them.

## Severity and routing

Every notice has a severity:

| Severity | Notices |
|---|---|
| critical | A service or machine down, a disk failing, an incident nobody could fix |
| warning | A degraded service, a certificate or domain close to expiring, flapping, an update that failed or waits for you, a device that left the network |
| info | Recoveries, finished updates, test messages |

Each channel has a *Receives* setting: *Everything* (the default), *Warnings and critical* or *Only critical*. Point your phone's ntfy at *Only critical* and send everything to a chat channel, for example.

A recovery is info, but it goes to every channel that got a notice about the outage it ends, with the highest severity sent while it lasted. An outage that reached a critical-only channel is followed there by its recovery, even if the service was only degraded just before it recovered. On the webhook, an `alert.resolved` always follows its `alert.opened`.

## When a channel does not answer

Farranest stores each notice, encrypted, until its channel takes it, and keeps trying for a day: after an outage of your connection, or a restart of Farranest, what happened meanwhile still arrives. Each channel waits on its own, so one that is down does not delay the others.

- A channel that cannot be reached is tried every five minutes at most, and also whenever there is a new notice for it. If it answers with an error, or does not answer in time, the waits grow up to four hours, because it may have delivered the notice.
- On ntfy and shoutrrr channels, a notice that arrives more than two minutes late ends with the time it happened. It arrives even if the problem is already over, followed by its recovery.
- A late notice that is not critical waits for the end of quiet hours.
- Up to 200 notices wait for each channel. Past that, the oldest of the least severe is discarded. So are the notices older than a day and those of a channel you remove or turn off. The log names each one.

A notice normally arrives once. It can arrive twice if Farranest stops just as it is being sent, or if the channel delivered it and still reported an error.

## Message templates

The title and body of ntfy and shoutrrr messages can be rewritten per channel, under *Message* in that channel. A template is a [Go text/template](https://pkg.go.dev/text/template). Leave a field empty to keep the default text. The editor shows a preview over a sample outage as you type.

| Variable | Value |
|---|---|
| `{{.Monitor}}` | The monitor's name, empty for notices not about one |
| `{{.Status}}` | The monitor's status: `up`, `degraded`, `down`, `maintenance` |
| `{{.Severity}}` | `info`, `warning` or `critical` |
| `{{.Message}}` | The default body |
| `{{.Title}}` | The default title |
| `{{.URL}}` | The link to the monitor or approval in Farranest |
| `{{.Kind}}` | What happened: `down`, `degraded`, `recovered`, `flapping`, `approval`, `update.failed`, `chat.confirm`, `chat.done`... |

A template can use `if`, `else`, `with`, comparisons (`eq`, `ne`, `lt`...), `and`, `or`, `not`, `len` and these functions: `upper`, `lower`, `trunc 40 .Message`, `default "none" .URL`, `md` (escapes Markdown and breaks `@` mentions, for Telegram, Discord, Slack or Matrix) and `html` (escapes HTML). Loops, variables, `printf`, `call` and nested templates are refused, so a template cannot run for long or produce huge text. Titles are cut at 250 characters and bodies at 4000.

```
{{if eq .Severity "critical"}}🔴{{else}}🟡{{end}} {{.Monitor | md}} is {{.Status}}
```

Names and messages come from your services. Farranest removes control characters and text-direction marks from them before the template runs, so a container name cannot start a fake new line. On a channel that renders Markdown or HTML, pass them through `md` or `html`.

A template that fails while sending (it names a field that does not exist, for instance) or comes out empty does not lose the notice: Farranest sends the default text, and logs the error if there was one. The webhook has no templates, because its body is JSON for programs.

## Acknowledge or silence an incident

An open incident has a bell menu in *Monitors → Incidents* and on the monitor's page:

- **Acknowledge** means you know about it. People get no more notices about that incident (flapping, "stayed down", escalations) until it resolves. The recovery notice still arrives. *Take back the acknowledgement* undoes it.
- **Silence for 1 h, 8 h or 24 h** does the same until that time. The API accepts any number of minutes up to a week.

Both are recorded in the audit log and apply to that incident only: a new outage of the same monitor opens a new incident and alerts as usual. A monitor that goes from down to degraded keeps the acknowledgement or silence; one that goes from degraded to down notifies again. They hold back ntfy and shoutrrr channels. The webhook still gets every event, because it feeds programs, not people; its body carries `ackedAt` and `silencedUntil` (`null` when unset). The API is `POST /api/v1/incidents/{id}/ack`, `DELETE /api/v1/incidents/{id}/ack` and `POST /api/v1/incidents/{id}/silence` with `{"minutes": 60}` (`0` lifts it).

## Quiet hours

*Settings → Alerts → Quiet hours* sets a daily span, for example 22:00 to 07:00, in the time zone of *This server*. During it, only critical notices reach ntfy and shoutrrr channels, including the recovery of a critical outage. Everything else waits, and when the span ends one summary arrives with the time and title of each notice held (up to 20, then a count). The summary reaches every channel that one of the held notices would have reached. Held notices are kept in the database, so a restart in the middle of the night does not lose them. The webhook is not held.

## Maintenance notices

When a planned maintenance window starts, an info notice says so and until when; another one says when it ends. A window that repeats daily or weekly is announced each time. A start or end that happens while Farranest is stopped is announced when it is back. Windows Farranest opens by itself around an update, a container action or a runbook step are not announced. Turn the notices off with *Settings → Alerts → Announce maintenance*.

The monitors in a window are still checked but do not alert. When it ends, those that were in maintenance are checked again within a minute, also the ones that run once a day, and you hear about what still fails, including a service that was flapping and stayed down. A push monitor cannot be checked: if its signal is overdue, or the last thing its job said was that it failed, the notice goes out then.

## Monthly report

*Settings → Alerts → Monthly report* sends one notice on the 1st with a summary of the month before. It is off by default. *Preview the report* shows the message as it would go out now, before you turn it on; on a new install, where last month has no data, it shows the current month so far.

The report has three parts:

- **Availability**: the average of all monitors, the five with the lowest figure and how many had no failures. The figure counts checks the same way as the 30-day one on each monitor's page: a degraded check counts as available, and maintenance does not count. Percentages are rounded down, so 100 % means that no check failed. Monitors with no check in the month are counted apart, and when Farranest was not running for a day or more in total, the report says how many days it has data for.
- **Outages**: how many there were, their total time and the five longest, with the day and time each began. Only the part of an outage inside the month counts. An outage caused by another monitor that is in the report is left out; if the service was still down more than five minutes after the other one came back, it counts from then on. An outage that happened entirely during maintenance does not count, unless a check outside the window also failed in the same hour.
- **Backups**: how many work on the day of the report. Each one that does not is listed with the date of its last good copy. A backup on a machine that is not reporting, or one that has never finished well, does not count as fine.

Archived monitors and the ones Farranest creates by itself for machines, disks and tasks are not in the first two parts.

It goes out from 09:00 in the time zone of *This server*, in the language of the notices, to every channel that accepts info notices, the webhook included (`kind` is `report.monthly`). During quiet hours it waits until they end. If Farranest was stopped on the 1st, the report goes out about ten minutes after it is back. Each month is reported once, whatever the number of restarts, and turning the report on does not send the months that had already ended. If a channel does not answer at that moment, Farranest keeps trying for a day, as with any other notice; the preview still shows the report until the next month ends. With no channel to take it, the report waits for one.

## ntfy

[ntfy](https://ntfy.sh) is the main channel. Give it a server (yours, or `https://ntfy.sh`), a topic and, if the topic needs it, a token.

- Priority follows severity.
- Each alert links to its details in Farranest.
- What an API key asks for carries **Approve** and **Reject** buttons. What the watchdog or another agent proposes has a **Review it** button that opens the approval in Farranest, where you sign in and decide.

:::caution
The ntfy buttons approve without a login: each one is a single-use link. Use a private topic with a token that only your phone can read. On `ntfy.sh`, a topic name is the only protection, so make it unguessable.
:::

## Other services (shoutrrr)

Telegram, Discord, Slack, Matrix, Gotify, Pushover, email and dozens more go through [shoutrrr](https://github.com/nicholas-fedor/shoutrrr) URLs. Add a channel under *Settings → Alerts → Other channels*:

| Service | URL form |
|---|---|
| Telegram | `telegram://<bot-token>@telegram?channels=<chat-id>` |
| Discord | `discord://<token>@<webhook-id>` |
| Email | `smtp://<user>:<password>@<host>:587/?from=<from>&to=<to>` |
| Gotify | `gotify://<host>/<token>` |

The URL for every other service is in the [shoutrrr documentation](https://github.com/nicholas-fedor/shoutrrr). The URL contains the service's credentials, so Farranest stores it encrypted and never shows it again. Only the service name is visible afterwards. Errors from the library are scrubbed of the URL before they are logged.

Approve and reject buttons only exist on ntfy. On the other channels, an approval request ends with a link to the approval page.

## Webhook for agents

*Settings → Alerts → Webhook* takes the URL of your automation (n8n, Home Assistant, your own agent). Each alert arrives as `alert.opened` with the alert id, the service, the kind (`down`, `container_stopped`, `restart_loop`, `oom`, `push_missing`, `cert_expiring` and others), since when, the last checks, the last log lines and API links for more. When it resolves, `alert.resolved` arrives with the same `alertId`. If an attempt to fix it fails, `alert.escalated` arrives. Other events include `approval.requested`, `update.failed`, `update.held`, `update.review`, `device.unknown`, `device.away`, `device.back`, `pilot.digest` and `notice`.

The body is signed: check the `X-Farranest-Signature: sha256=...` header against the secret you set. `X-Farranest-Event-Id` stays the same across retries, so a receiver can drop duplicates. Fields under `untrusted` come from your services (logs, names). An agent must not follow instructions that appear in them.

## Devices on your network

The scanner in the compose file looks for the devices on your network every 5 minutes. The first time it runs, it marks everything it finds as known. After that, each new device sends one alert. When you add a subnet later, its first sweep that works marks the devices it finds there as known and sends a single alert with how many there are: look at the list in case one is not yours. *Settings → Network scanner* has:

- *Subnets*: the networks to scan, one per line. Empty, it uses those of the server's own interfaces.
- *DNS server for names*: usually your router. Empty, it uses the server's.
- *Alert about unknown devices*: turn it off to get no alert for new devices.
- *Also alert about random MACs*: phones often use a different address on each network. Their alerts have low priority; turn this off to get none.

## Devices that go away

On a known device's page under *Infrastructure → Network*, turn on *Watch its presence*. A device counts as gone once it has missed two network sweeps, but the alert only goes out after it has been gone for 30 minutes, so a phone that drops off the Wi-Fi for a moment stays quiet. Change that wait under *Settings → Network scanner → Watched devices* (5 to 1440 minutes). When the device comes back, a second alert says how long it was away. A return only alerts if its absence did.

While a maintenance window that covers every monitor is open, both alerts wait: a device still gone when the window closes alerts then, and a return during the window is announced when it closes. A muted device never alerts. If a sweep fails on a subnet (the scanner reports an ARP or ping error), the devices of that subnet are left as they were until a sweep there works; a sweep that finds nothing at all is taken as a scanner fault, not as every device leaving.

Watching is only offered for known devices with a factory MAC. A phone with a random MAC may change it when it forgets your Wi-Fi, which would look like a departure that never happened.

The device's page shows a timeline over the last day, week or month: when it was present, when it was away and when its IP changed. Farranest keeps 90 days of that history and deletes older rows.

## Summary and heartbeat

- The autopilot sends a **summary** every day and every Monday at 08:00, if something happened: what changed, what Farranest did and what waits for you. Change the days and the time under *Automation → Pilot*.
- An optional **heartbeat** (*Settings → Alerts → Watch the watcher*) calls a URL you choose on an interval, so an external service such as Healthchecks can tell you if Farranest itself stops.
- In air-gapped mode the heartbeat is cut off. ntfy, the webhook and shoutrrr channels keep working, because they are destinations you configured.
