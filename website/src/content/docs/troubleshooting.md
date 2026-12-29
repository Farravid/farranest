---
title: Common problems
description: Messages you may see in the first week with Farranest, what causes them and what to do.
---

Look for the message you see. The hub's log is `docker compose logs farranest`, from the `farranest` folder. The agent's log is `sudo journalctl -u farranest-agent` on its machine. If your problem is not here, [ask for help](../support/).

## Farranest does not start

| Message | What to do |
|---|---|
| `FARRANEST_SECRET_KEY_FILE: … permission denied` | The container runs as user 65532 and cannot read the key. Run `sudo chown 65532:65532 secrets/farranest_secret_key.txt` and `docker compose up -d`. |
| `FARRANEST_SECRET_KEY or FARRANEST_SECRET_KEY_FILE is required` | There is no key. Create the file as [Install](../install/#run-the-hub) shows. |
| `FARRANEST_SECRET_KEY is too short` | A new installation needs a key of at least 32 characters. Create one with `openssl rand -base64 32`. |
| `FARRANEST_SECRET_KEY does not open the secrets of this database` | The key is not the one this database was made with. Put the old key back. If you wanted to change it, follow [Changing the secret key](../configuration/#changing-the-secret-key). |
| `another Farranest process is using the data directory` | Two containers share the same data volume. Find the other one with `docker ps` and stop it. |
| `this database was opened by a Farranest older than 1.0` | An older version started on data that a newer one had migrated. Restore the copy you made before going back. See [Update Farranest](../install/#update-farranest). |
| `port is already allocated` | Another program uses port 8080. Change the first `8080` in the `ports` line of `docker-compose.yml`, for example `127.0.0.1:8090:8080`. |

## You cannot sign in

- **The login page warns about plain `http://`, or you sign in and the login page comes back.** Browsers do not keep Farranest's session cookie over `http://`, except on `localhost`. Use `https://` through [your proxy](../reverse-proxy/), or an SSH tunnel. For a test on a trusted network, set `FARRANEST_COOKIE_SECURE: "false"` and remove it afterwards.
- **"Too many attempts. Wait a bit before trying again."** Failed sign-ins are limited. If this happens to people who did not fail, Farranest may see every visitor with your proxy's address: set [`FARRANEST_TRUSTED_PROXIES`](../configuration/#hub) to the proxy's IP.
- **"The request has no valid CSRF token; reload the page."** The page is from an earlier session. Reload it.
- **The two-step code is refused.** The code depends on the time. Check the clock of the phone and of the server.

## Docker is "Not answering"

Farranest talks to Docker through the `socket-proxy` container. Run `docker compose ps` and `docker compose logs socket-proxy`. If a network or a volume of the compose file failed the first time, `docker compose up -d` creates what is missing.

## Installing the agent

| Message | What to do |
|---|---|
| `this script needs systemd` | The script only installs on systems with systemd. On others, use the *Docker Compose* tab of *Add machine*. |
| `--hub-key is missing` | The command was not copied whole. Copy it again from *Add machine*. |
| `--tasks needs polkit` | Run `sudo apt install polkitd` and the same command again. |
| `could not download the release` | The machine cannot reach GitHub. Take the agent from your hub, as [Add machines](../add-machines/) explains. |
| `SHA-256 of … does not match checksums.txt` | The download is incomplete or is not the published file. Nothing was installed. Try again, and do not skip the check. |
| `403` from `curl` | It comes from your proxy, not from Farranest. See the next section. |

## A machine does not appear or does not connect

Look at the agent's log on that machine:

- **`the hub has not approved this machine yet`**: approve it in Farranest, under *Overview › Waiting for you*, after you check that the fingerprint is the same.
- **`no connection to the hub`** with `expected handshake response status code 101 but got …`: your proxy answers instead of Farranest. `403` means it does not let the agent's address in; `200` is usually its sign-in page. Leave `/api/v1/agent/` out of the sign-in. See [Reverse proxy](../reverse-proxy/).
- **`no connection to the hub`** with `x509` or `certificate`: the machine does not trust your certificate authority. See [Certificates from your own CA](../reverse-proxy/#certificates-from-your-own-ca).
- **`agent.yml does not say where the hub is`**: on the hub's own host, the hub is not running, so its socket does not exist. Start it; the agent tries again by itself.
- **`This machine was removed in Farranest`**: use a new command from *Add machine*.
- **`could not read the configuration`**: the message names the line of `/etc/farranest/agent.yml`. `mapping key … already defined` means that a section such as `compose` or `allow` is there twice. Join them in one.
- **`status=226/NAMESPACE`** from systemd: a folder in `ReadWritePaths` does not exist. Create it, or take it out with `sudo systemctl edit farranest-agent`, and restart the agent.

The hub's own log also says `local agent socket not available; retrying in the background` until you install the agent on the same host. It is not an error.

## Alerts do not arrive

- *Send test* only works after *Save*, and it shows the error the server gave.
- The topic in the ntfy app must be written as in *Settings → Alerts*, and the app must use the same server.
- An alert goes out only after several failed checks in a row, so a short failure sends none. The channel's *Receives* setting may also leave it out. See [Notifications](../notifications/#severity-and-routing).
- If the links in alerts open nothing, fill in *Farranest address* in *Settings → Alerts*.

## Backups

- **`restic is …, too old to create a repository safely`**: Farranest uses `/usr/bin/restic` and needs 0.17 or newer there. See [Create a repository](../backups/#create-a-repository).
- **The repository cannot be created or read, and the message names the password file**: the path must be absolute and the file must exist on that machine, not on yours.
- **The new backup says it is not on the machine yet**: it takes a few seconds. If it stays, the machine is not connected, or its agent was installed without `--tasks`.

## AI

- **"AI chat is turned off in Settings → AI"** when you press *Test*: turn on *Enable AI* first.
- **The connection is refused**: with `127.0.0.1` or `localhost` in the address, Farranest looks inside its own container. Use `host.docker.internal` for a model on the same server, and make the model listen beyond `127.0.0.1`.
- **The model answers but does not use tools, or loses the thread**: choose a model that supports tool calling and give it enough context. See [AI](../ai-connections/#what-a-connection-can-be).

## The page says there is no connection

If the notice comes and goes while Farranest is running, your proxy holds back the live events. Turn off response buffering for `/api/v1/events`. See [Reverse proxy](../reverse-proxy/).
