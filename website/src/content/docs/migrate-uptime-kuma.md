---
title: Migrate from Uptime Kuma
description: Import the monitors, notification channels and maintenance windows of an Uptime Kuma 2 database.
---

Farranest reads the database of Uptime Kuma 2 and creates the monitors, notification channels and maintenance windows it has an equivalent for. Before anything is created you see the full list, including what will be left out and why.

Uptime Kuma 2 has no JSON backup (it was removed in 2.0), so the importer reads Kuma's SQLite file, `kuma.db`.

## What you need

- Uptime Kuma 2.x with its default SQLite database. A Kuma that stores its data in MariaDB can't be imported in this version.
- A Kuma 1.x database must be opened once with Kuma 2 first, which migrates it.
- An administrator account in Farranest.

## Get `kuma.db`

The file is in Kuma's data folder: `/app/data/kuma.db` inside the container, so the volume or folder you mounted on `/app/data`.

Stop Kuma before you copy it, or copy it from a stopped container. Kuma writes recent changes to a separate `kuma.db-wal` file while it runs, and a copy taken from a running Kuma can miss them.

```sh
docker stop uptime-kuma
docker cp uptime-kuma:/app/data/kuma.db ./kuma.db
docker start uptime-kuma
```

The upload limit is 256 MiB. The check history usually makes up most of the file; if yours is larger, clear the history in Kuma (*Settings → Monitor History*) before you copy it.

## Import

1. Open *Settings → Import* in Farranest.
2. Choose the `kuma.db` file. Farranest reads it and shows what it would create, nothing changes yet.
3. Check the list. Each skipped item says why, and each imported item lists what changed on the way (for example an interval raised to Farranest's minimum).
4. Select *Import*. The result page links to every monitor it created.

Importing the same file again creates nothing new: monitors with the same name, type and target, and channels with the same name, are skipped as already there.

## What is imported

### Monitors

| Uptime Kuma type | Becomes | Notes |
|---|---|---|
| HTTP(s) | HTTP | URL, accepted status codes and "ignore TLS errors" are kept. |
| HTTP(s) - Keyword | HTTP with a keyword | "Invert keyword" becomes "the keyword must be absent". |
| HTTP(s) - Json Query | HTTP with a JSON check | Only a plain path (`data.status`, `items[0].state`) compared with `==`. Other JSONata expressions and operators are skipped. |
| TCP Port | TCP | `host:port`. |
| Ping | Ping | |
| DNS | DNS | Record type and resolver; a resolver port other than 53 is kept. |
| Docker Container | Docker | Checked through Farranest's own Docker connection, not Kuma's Docker host. |
| Push | Push | The token is kept. Point the sender at Farranest's push URL, `/api/v1/push/<token>`, instead of Kuma's `/api/push/<token>`. The `status`, `msg` and `ping` parameters work the same. |
| Group | Tags | A group is not a monitor in Farranest. Its members get the group's name as a tag (and the names of the groups above it). |

For every monitor, Farranest also brings over:

- The interval, retry interval and timeout, raised or lowered to Farranest's limits when needed (interval 10 s to 24 h, retry interval at least 5 s, timeout 1 to 120 s). Farranest doubles the retry interval on each retry.
- Retries. Kuma counts the retries after the first failure, Farranest counts the failures that open an incident, so Kuma's 2 retries become 3 failures.
- The pause state.
- Tags, as `name` or `name:value`.

Skipped monitors:

- Monitor types Farranest has no check for: real browser, databases, MQTT, gRPC, SNMP, RADIUS, Kafka, game servers, Tailscale ping and the rest.
- Monitors in "upside down" mode, which alert when the service answers.

An HTTP monitor keeps its method, request body, headers and basic or bearer authentication (see [HTTP requests](../monitors/#http-requests)). The password, the token and headers that look like credentials (names with `auth`, `cookie`, `token`, `secret`, `key`, `pass`, `session` or `signature`) are stored encrypted as secrets, and the report lists them on the monitor. Kuma's body encoding becomes a `Content-Type` header when the monitor has none.

What is dropped from an HTTP monitor, and listed on it: NTLM, mTLS and OAuth2 authentication, methods other than GET, HEAD, POST, PUT, PATCH, DELETE and OPTIONS, a body over 64 KB, headers that are not a JSON object, the proxy and the client certificate.

### Notifications

Kuma notifications become shoutrrr channels in *Settings → Alerts*. Their tokens, passwords and webhook URLs are encrypted with the rest of Farranest's secrets.

| Uptime Kuma | shoutrrr |
|---|---|
| ntfy | `ntfy` (token or user and password) |
| Telegram | `telegram` (topic and silent sending too) |
| Discord | `discord` |
| Slack | `slack` (webhook; the channel override is dropped) |
| Email (SMTP) | `smtp` (CC and BCC become plain recipients) |
| Gotify | `gotify` |
| Pushover | `pushover` |
| Webhook | `generic` (with the extra headers; the body is Farranest's JSON, not Kuma's, and a custom body is dropped) |
| Matrix | `matrix` |
| Mattermost | `mattermost` |
| Google Chat | `googlechat` |
| Pushbullet | `pushbullet` |

Any other provider is skipped with "no equivalent". A notification that was off in Kuma is imported off.

Channels in Farranest are global: every enabled channel receives every alert. Kuma's choice of notifications per monitor becomes the monitor's alert switch, on if it had at least one notification in Kuma and off if it had none.

### Maintenance windows

| Kuma strategy | Becomes |
|---|---|
| Single maintenance window | A one-off window. Already ended ones are skipped. |
| Recurring, every 1 day | A daily window. |
| Recurring, every 7 days | A weekly window. |
| Recurring on weekdays | One weekly window per weekday, or a daily window when all seven are chosen. |
| Cron, day of month, manual, every N days | Skipped: Farranest repeats daily or weekly only. |

Times are read in the maintenance's time zone. Kuma's "same as server" is read in the time zone Farranest runs in (its `TZ`). An end date on a recurring window is not kept: the window repeats until you delete it. Paused maintenance, and maintenance that affects no imported monitor, is skipped (in Farranest a window with no monitors would cover every monitor).

## What is not imported

- The check history (heartbeats), uptime percentages and incidents.
- Status pages (choose the monitors again in *Settings → Status page*; see [Public status page](../status-page/)), users, API keys, proxies and Kuma's settings.

## Security

Only an administrator, signed in as a person (not with an API key), can import. The uploaded file is treated as untrusted: Farranest copies it to a private temporary file, opens it read-only, reads named columns from Kuma's tables only, and deletes the copy when the request ends. Imported monitors are ordinary monitors, so the rule that no check may connect to Farranest's Docker socket proxies applies to them as to any other.
