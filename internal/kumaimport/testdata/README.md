# Test fixtures

`kuma-2.5.13.db` is a real Uptime Kuma 2.5.13 SQLite database (schema created by
`louislam/uptime-kuma:2.5.13`, SQLite mode). Rows were created through Kuma's own
socket.io API (`setup`, `addNotification`, `add`, `addTag`, `addMaintenance`, ...),
then heartbeats and stats were deleted, the WAL was checkpointed and the file was
vacuumed (journal mode `delete`, no `-wal`/`-shm` needed).

All data is invented: `example.com`, `home.arpa`, `192.0.2.x`, fake tokens.

## Monitors

| id | type | name | notes |
|----|------|------|-------|
| 1 | http | Website | interval 60, retry 30, retries 2, timeout 48, codes `200-299`,`301`; tags prod, team=web |
| 2 | keyword | Login page | keyword `Sign in`, interval 120 |
| 3 | keyword | No error banner | keyword `Error`, inverted |
| 4 | json-query | API health | JSONata `status` `==` `ok` |
| 5 | json-query | API complex | JSONata `$count(items)` `>` `3` |
| 6 | ping | Router | 192.0.2.1, interval 30 |
| 7 | port | SSH | nas.home.arpa:22; tag prod |
| 8 | dns | DNS example | AAAA via 192.0.2.53:53 |
| 9 | docker | Nextcloud container | container `nextcloud`, docker_host 1 (socket) |
| 10 | push | Backup job | 32-char token, interval 86400 |
| 11 | group | Home lab | |
| 12 | http | Media server | child of 11, paused |
| 13 | http | POST API | POST, body, headers, basic auth |
| 14 | real-browser | Browser check | unsupported type |
| 15 | mqtt | MQTT broker | unsupported type |
| 16 | http | Fast check | interval 5, retry 5, timeout 4 |
| 17 | tailscale-ping | Tailnet node | unsupported type |

Tags: 1 `prod` (#ff0000), 2 `team` (#00ff00).

## Notifications

1 ntfy (access token), 2 telegram, 3 discord, 4 slack, 5 smtp (587, no implicit TLS),
6 gotify, 7 pushover, 8 webhook (json), 9 PagerDuty (no shoutrrr equivalent),
10 matrix (inactive), 11 mattermost.

Monitor -> notification links: 1:1,2 / 2:3 / 6:4 / 7:5 / 10:8 / 12:1 / 14:9.
Monitors 3, 4, 8 have none. Notifications 6, 7, 10 and 11 are unassigned.

## Maintenance

| id | title | strategy | monitors |
|----|-------|----------|----------|
| 1 | Router firmware | single, 2027-01-10 02:00-04:00, Europe/Berlin | 6, 7 |
| 2 | Nightly backup | recurring-interval, 03:00-03:30, from 2026-01-01, UTC | 1 |
| 3 | Weekly patching | recurring-weekday `[0]` (Sunday), 04:00-05:00, SAME_AS_SERVER | 7 |
| 4 | Monthly | recurring-day-of-month `[1,15,"lastDay1"]`, 01:00-02:00, UTC | 1 |
| 5 | Cron thing | cron `0 5 * * 1`, 60 min, UTC | 1 |
| 6 | Manual | manual, inactive | 2 |
| 7 | Status page only | single, 2027-02-01 00:00-01:00 | none |

The `user` table holds a throwaway `admin` account.
