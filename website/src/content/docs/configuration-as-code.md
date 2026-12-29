---
title: Configuration as code
description: Keep monitors, alert channels and quiet hours in a YAML file, for example in git. Farranest applies it and reloads it without a restart.
---

Farranest can read monitors, their groups and part of the alert settings from a YAML file, so you can keep them in git, review changes and rebuild them on another server. The file is optional. Without one, nothing changes: everything is managed from the web.

The file and the web work together:

- What the file declares is marked **From file** in the web and is read only there, in the API and for MCP clients. A request to change it answers `409` with the code `managed`. *Check now*, incidents and maintenance windows work as usual.
- What you create in the web stays yours to edit, and the file never touches it.

## Start using a file

1. Write the file. Start from the [example](#full-example), or [export the monitors you have](#start-from-the-monitors-you-have).
2. Mount the folder that holds it in the container, read only, and set `FARRANEST_CONFIG_PATH`:

   ```yaml
   services:
     farranest:
       environment:
         FARRANEST_CONFIG_PATH: /config/farranest.yaml
       volumes:
         - ./config:/config:ro
   ```

   Mount the folder and not the file: git and many editors replace a file instead of writing into it, and a container that mounts the file keeps seeing the old one. The container runs as user 65532, which needs permission to read it.
3. Recreate the container with `docker compose up -d`. From then on, changes to the file need no restart.

*Settings → Configuration file* shows the path, whether the file is in use, when it was last applied, what it manages and any problem it has.

## Full example

```yaml title="farranest.yaml"
# Checked in git, mounted read only in the Farranest container.
version: 1

# Keys that start with x- are ignored: keep shared settings here.
x-website: &website
  type: http
  group: Websites
  interval: 120
  tags: [public]

monitors:
  router:
    name: Router
    type: ping
    target: 192.0.2.1
    group: Network

  blog:
    <<: *website
    name: Blog
    target: https://blog.example.com
    keyword: Latest posts
    dependsOn: router

  shop-api:
    <<: *website
    name: Shop API
    target: https://shop.example.com/api/health
    jsonPath: $.status
    jsonExpected: ok
    headers:
      Accept: application/json
      X-Api-Key: {env: SHOP_API_KEY}

  git:
    name: Git server
    type: http
    target: https://git.home.arpa
    group: Tools
    expectedStatus: 200-299,401
    auth:
      type: basic
      user: farranest
      password: {file: /run/secrets/git_password}
    dependsOn: router

  dns:
    name: Home DNS
    type: dns
    target: nas.home.arpa
    dnsServer: 192.0.2.53
    dnsExpected: 192.0.2.10
    group: Network

  domain:
    name: example.com
    type: domain
    target: example.com
    domainWarnDays: 45

  nightly-export:
    name: Nightly export
    type: push
    interval: 86400
    grace: 3600

notifications:
  quietHours: {from: "22:30", to: "07:00"}
  ntfy:
    server: https://ntfy.example.com
    topic: {env: NTFY_TOPIC}
    token: {file: /run/secrets/ntfy_token}
    minSeverity: warning
  channels:
    family:
      name: Family chat
      url: {env: FAMILY_CHAT_URL}
      minSeverity: critical
```

`version: 1` is required. Top-level keys that start with `x-` are ignored, so they are a place for YAML anchors such as `&website` above.

## Monitors

Each entry under `monitors` has a key you choose (`blog`, `git`): 1 to 64 letters, digits, dots, hyphens or underscores. **The key is the monitor's identity.** Change the name, the address or anything else and the monitor keeps its history. Change the key and Farranest sees one monitor gone and a new one; to rename a key and keep the history, see [`adopt`](#start-from-the-monitors-you-have).

| Field | Types | Default | What it is |
|---|---|---|---|
| `type` | | required | `http`, `tcp`, `ping`, `dns`, `docker`, `tls`, `domain` or `push`. See [Monitors](../monitors/). |
| `name` | all | required | The name in the web and in notices. |
| `target` | all but push | required | The address, host, `host:port`, container or domain to check. |
| `group` | all | none | Heading in the monitor list. |
| `tags` | all | none | List of tags. |
| `interval` | all | `60` (domain: `43200`) | Seconds between checks, 10 to 86400. |
| `timeout` | all | `10` | Seconds, 1 to 120. |
| `retries` | all | `3` (push: `1`) | Failures in a row before an alert, 1 to 20. A push monitor created when its default was also 3 keeps 3 until you write another number. |
| `retryInterval` | all | `20` | Seconds before the first retry, at least 5. |
| `dependsOn` | all | none | One key or a list. `machine:NAME` depends on a machine. |
| `notify` | all | `true` | Whether it sends alerts. |
| `paused` | all | `false` | Keeps the monitor without checking. |
| `adopt` | all | none | Number of an existing monitor to take over. |
| `expectedStatus` | http | `200-299` | Codes and ranges that count as up. |
| `degradedCodes` | http | `[429, 503]` | Codes that count as degraded. |
| `keyword`, `keywordMode` | http | none, `present` | Text to look for; `absent` fails when it appears. |
| `jsonPath`, `jsonExpected` | http | none | A value to read from a JSON answer and what it must be. |
| `method`, `headers`, `body`, `auth` | http | `GET` | The [request](../monitors/#http-requests). `auth` has `type: basic` with `user` and `password`, or `type: bearer` with `token`. |
| `allowLoginPage` | http | `false` | The expected answer is a login page. |
| `ignoreTls` | http | `false` | Accept invalid certificates. |
| `tlsWarnDays` | http, tls | `14` | Days before the certificate expires. |
| `dnsRecordType`, `dnsServer`, `dnsExpected` | dns | `A` | Record type, server to ask and expected value. |
| `checkFrom` | http, tcp, ping, dns | Farranest | Name of the machine whose agent makes the [check](../monitors/#check-from-another-machine). |
| `machine` | docker | the hub's own | Name of the machine that runs the container. |
| `domainWarnDays` | domain | `30` | Days before the registration expires. |
| `grace` | push | `300` | Seconds a signal may be late. |

An unknown field, or one that does not belong to the type, is an error and not a silent no-op. The address of a push monitor contains a token that Farranest creates; copy it from the monitor's page.

## Alerts

`notifications` covers three settings. Each one is optional: leave it out and it stays in the web.

- `quietHours`: `from` and `to` as `"HH:MM"`, quoted, in the time zone of *Settings → Alerts*.
- `ntfy`: `topic`, and optionally `server` (`https://ntfy.sh` by default), `token`, `clickBaseUrl`.
- `channels`: [shoutrrr](../notifications/#other-services-shoutrrr) channels, each under its own key, with `url` and optionally `name`.

All three accept `enabled: false`. `ntfy` and the channels also accept `minSeverity` (`info`, `warning` or `critical`), `titleTemplate` and `bodyTemplate`, as in [Notifications](../notifications/).

The rest of the settings, users, API keys, tasks, backup plans and AI connections are not read from the file.

## Secrets

Do not write passwords in the file. Point to them instead:

- `{env: NAME}` reads an environment variable of the Farranest container.
- `{file: /run/secrets/name}` reads a file, such as a Docker secret. The path is absolute.

`password`, `token`, the `url` of a channel and headers that usually carry a credential (`Authorization`, `Cookie`, `X-Api-Key` and similar) only accept a reference. Any other header, and the ntfy `topic`, accept either. Values are stored encrypted, except the ntfy topic, which is stored as it is and shown in *Settings → Alerts* like one you type there. No secret value appears in errors or logs. If a secret's value changes, Farranest applies the new one. Docker mounts each secret as a single file, so write the new value into the same file; if a tool replaces the file instead, run `docker compose restart farranest`. Farranest's own variables (`FARRANEST_*`) and secret files cannot be referenced, nor can anything under `/proc`, `/sys` or `/dev`.

:::caution
A monitor's `target` and `body` are not secret: anyone who can sign in to Farranest sees them. Send credentials in `auth` or in a header with a reference.
:::

## Changes and errors

Farranest looks at the file every 10 seconds and applies a change once two looks in a row read the same content, so allow up to 20 seconds. The same holds when Farranest starts: until the second look it works with the last good version. It checks the whole file first and applies all of it or nothing.

If the file is invalid, empty, unreadable or missing, or a secret it names is not set, **nothing is changed or removed**: the last good version stays in use. The web shows a warning on *Monitors*, with every problem and its line in *Settings → Configuration file*. The log lists them too, and one notice goes to your alert channels. Another notice says when the file is valid again. This also holds across restarts.

A file can be up to 1 MB, with 1000 monitors and 50 values in each list. Aliases count each time they are used, so a file whose aliases multiply is refused.

## Remove something

- **A monitor** you delete from the file is archived: it stops checking and alerting, and its history is kept. The *Archived* filter of *Monitors* lists it; there you can unarchive it, which makes it a normal monitor, or delete it. Put the same key back in the file and the same monitor returns with its history.
- **All of them**: write `monitors: {}`. A file that loses its `monitors` section while it manages some is treated as an error, because that is more often a mistake than a decision.
- **A channel** is turned off and kept. To remove the last one, write `channels: {}`: as with monitors, losing the section is an error. **ntfy** and **quiet hours** keep their last values. All of them can be edited in the web again.
- **The file itself**: remove `FARRANEST_CONFIG_PATH` and recreate the container. Every monitor and setting stays as it is and can be edited in the web. Deleting the file while the variable is still set counts as an error, as above.

## Check the file before applying it

`farranest config validate` checks a file without a running Farranest. It prints each problem as `file:line: entry: reason` and exits with `1` if there are any. It does not need the secrets, only checks that they are referenced correctly, so it suits a CI job:

```sh
docker run --rm -v "$PWD:/work:ro" ghcr.io/farravid/farranest:latest \
  config validate /work/farranest.yaml
```

It cannot know what is in your Farranest, so machine names and `adopt` numbers are checked only when the file is applied.

## Start from the monitors you have

*Settings → Configuration file → Download YAML* writes every monitor of the web to a file. The API gives the same at `GET /api/v1/config-file/export`, for an admin. Monitors that Farranest creates by itself for machines are not included.

- Each entry carries `adopt` with the monitor's number, so the first time the file is applied the entry takes over that monitor with its history instead of creating a second one. After that you can delete the `adopt` lines.
- Secrets are not exported. Each one becomes an `{env: NAME}`, and the top of the file lists the variables to set.
- Keep only the entries you want in the file. The others stay in the web.

`adopt` also renames a key: change the key, add `adopt` with the monitor's number (it is in the address of its page), and the history follows. As a safeguard, the monitor must have the same type, and the same name or target, as the entry. If the key already had another monitor, that one is archived. On a Farranest without that monitor, `adopt` is ignored and the entry keeps its own monitor or gets a new one.
