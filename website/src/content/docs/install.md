---
title: Install
description: Run Farranest with Docker Compose, try the demo, and update it.
---

This page is about the hub. To go from the installation to a first alert, backup and update, follow [Your first hour](../first-hour/). To have an AI agent do it with you, see [Install and run Farranest with an agent](../install-with-agent/).

## Requirements

- A Linux host with Docker and the `compose` plugin. amd64 and arm64 are supported, including a 64-bit Raspberry Pi.
- A reverse proxy with HTTPS in front of Farranest (Caddy, Traefik or Nginx Proxy Manager; see [Reverse proxy](../reverse-proxy/)). For a first look on `localhost` you can skip it.
- A private network to reach it from: your LAN, or a VPN such as WireGuard or Tailscale. Farranest must not be reachable from the internet; see [Security](../security/).

## Run the hub

```sh
git clone -b main https://github.com/Farravid/farranest.git
cd farranest
openssl rand -base64 32 > secrets/farranest_secret_key.txt
chmod 600 secrets/farranest_secret_key.txt
sudo chown 65532:65532 secrets/farranest_secret_key.txt
docker compose up -d
```

The `main` branch is the last release, the same version as the published images; `dev`, the default branch on GitHub, is ahead of them.

`docker compose up -d` pulls the published images (`ghcr.io/farravid/farranest` and `ghcr.io/farravid/farranest-scanner`). To build them from the checkout instead, for example to run a branch, use `docker compose up -d --build`.

The key encrypts the secrets Farranest stores (ntfy tokens, AI keys, TOTP seeds). Keep a copy of it (a password manager is fine): without it the stored secrets cannot be read. The container runs as user 65532 and reads the file through a bind mount, so that user must own it. The `chown` plus `chmod 600` keeps every other user on the host out of the file; after the `chown` you need `sudo` to read it yourself. Without the `chown`, Farranest fails to start with `permission denied`.

The compose file publishes Farranest on `127.0.0.1:8080` only. It starts the hub, three small socket proxies (read, container actions, prune) and the network scanner, all with dropped capabilities and read-only filesystems.

Open `http://127.0.0.1:8080` on the host. From another computer, before you have a proxy, use an SSH tunnel (`ssh -L 8080:127.0.0.1:8080 <host>`) and open the same address. The setup wizard asks for:

1. **An admin account.** Passwords need at least 10 characters.
2. **Docker.** It is already pointed at the read-only socket proxy (`tcp://socket-proxy:2375`); press *Test connection*, then *Continue*. The test counts the containers that could become services: Farranest itself is one, but its helpers and containers without a published port are not. The services Farranest finds in your containers wait for you under *Overview › Waiting for you*, where you accept or dismiss them.
3. **Alerts.** An ntfy server and topic (your own, or `https://ntfy.sh` with a topic nobody can guess), with a button to send a test. *Skip for now* leaves alerts off; you can add ntfy and other channels later under *Settings → Alerts*.
4. **AI (optional).** Press *Not now* to skip it, or see [AI](../ai/).

Finish with *Go to Overview*. If you reload the page before that, the wizard comes back on the step you were on.

Then open *Settings → Alerts* and, under *This server*, fill in **Farranest address**: the URL you and your other machines use to reach Farranest, normally `https://` through your reverse proxy. Alert links, single sign-on and the agent install command use it. Set the time zone there too.

New installs start with the autopilot paused (*Automation → Pilot*): Farranest proposes what it would do and waits for you, until you switch a rule to automatic. Among the first items in *Overview › Waiting for you* is **Check for updates?**: approving it lets Farranest ask image registries (Docker Hub, ghcr.io and others) about new versions of your containers, an outgoing connection that is off until you say yes. You can change it later in *Settings → Update policy*.

:::note
Browsers drop `Secure` cookies on plain `http://`, except on `localhost`. To try Farranest from another computer over `http://`, set `FARRANEST_COOKIE_SECURE: "false"` in `docker-compose.yml` and remove it afterwards. Farranest warns on the login page when it sees this.
:::

### Try it with demo data

```sh
docker run --rm -p 127.0.0.1:8080:8080 \
  -e FARRANEST_DEMO=1 -e FARRANEST_COOKIE_SECURE=false \
  ghcr.io/farravid/farranest:latest
```

Sign in with `admin` and `farranest-demo`. Every screen is filled with simulated services, machines and incidents, the checks are simulated and nothing leaves the container.

## After the installation

- [Add machines](../add-machines/): install the agent on this host and on the others.
- [Reverse proxy](../reverse-proxy/): serve Farranest over HTTPS.
- [Users and sign-in](../sign-in/): single sign-on.
- [Common problems](../troubleshooting/): if something fails.

## Update Farranest

```sh
git pull
docker compose pull
docker compose up -d
```

If you cloned the repository before version 1.0, run `git switch main` once before `git pull`: your copy follows `dev`, which is ahead of the published images.

If you build from source, run `git pull` and `docker compose up -d --build` instead.

`git pull` also brings the compose file's changes. If you keep your own copy of `docker-compose.yml`, compare it with the new one. Since 1.0 the `socket-proxy-prune` service runs `deploy/socket-proxy/prune.cfg`, which allows only pruning: copy that file next to your compose file, in the same `deploy/socket-proxy/` folder, before `docker compose up -d`. Without it Docker creates an empty directory in its place and the prune proxy does not start. The *Docker proxy permissions* monitor fails while that proxy still allows more.

The database is migrated on start. Back up the `farranest-data` volume and `secrets/farranest_secret_key.txt` first if you want a way back.

Version 1.0 also reseals every stored secret in a new format that older versions cannot read. To go back to a version before 1.0, restore the copy made before the update, with the same secret key; starting the old version on the migrated database does not work. If you do start it, it makes a new agent identity, and 1.0 then refuses to start with a message that says so. Restore the copy at that point.

To update the agent of the host that runs Farranest, run `sudo sh deploy/agent/install.sh --local` again from the `farranest` folder, after `git pull`. To update an agent on another machine, copy a new command from *Add machine*, delete `--token` and its value, and run the rest on the agent's machine. An agent that is already installed needs no token, and one that nobody uses would stay valid for 24 hours in the shell history. It replaces the binary, keeps `/etc/farranest/agent.yml`, `--smart` and `--tasks`, and restarts the service; the machine stays the same one. The command you used the first time names the agent of that day, so it would install the old version again, or stop if it takes the binary from the hub. On Windows, delete `-Token` and its value instead.

## Moved to other pages

This page used to cover these subjects too.

- <span id="add-machines-with-the-agent"></span>[Add machines with the agent](../add-machines/)
- <span id="on-the-host-that-runs-the-hub"></span>[On the host that runs the hub](../add-machines/#on-the-host-that-runs-the-hub)
- <span id="on-another-machine"></span>[On another machine](../add-machines/#on-another-machine)
- <span id="changing-the-apps-files"></span>[Changing the apps' files](../add-machines/#changing-the-apps-files)
- <span id="running-commands-you-approve"></span>[Running commands you approve](../add-machines/#running-commands-you-approve)
- <span id="disks-behind-a-raid-controller"></span>[Disks behind a RAID controller](../add-machines/#disks-behind-a-raid-controller)
- <span id="on-a-windows-machine"></span>[On a Windows machine](../add-machines/#on-a-windows-machine)
- <span id="put-a-proxy-in-front"></span>[Put a proxy in front](../reverse-proxy/)
- <span id="certificates-from-your-own-ca"></span>[Certificates from your own CA](../reverse-proxy/#certificates-from-your-own-ca)
- <span id="caddy"></span>[Caddy](../reverse-proxy/#caddy)
- <span id="traefik"></span>[Traefik](../reverse-proxy/#traefik)
- <span id="nginx-proxy-manager"></span>[Nginx Proxy Manager](../reverse-proxy/#nginx-proxy-manager)
- <span id="the-public-status-page"></span>[The public status page](../reverse-proxy/#the-public-status-page)
- <span id="let-farranest-read-your-proxy"></span>[Let Farranest read your proxy](../reverse-proxy/#let-farranest-read-your-proxy)
- <span id="say-how-an-app-signs-you-in"></span>[Say how an app signs you in](../reverse-proxy/#say-how-an-app-signs-you-in)
- <span id="single-sign-on"></span>[Single sign-on](../sign-in/#single-sign-on)
- <span id="proxy-secret"></span>[Proxy secret](../sign-in/#proxy-secret)
- <span id="caddy-with-a-sign-in-service"></span>[Caddy with a sign-in service](../sign-in/#caddy-with-a-sign-in-service)
- <span id="traefik-with-a-sign-in-service"></span>[Traefik with a sign-in service](../sign-in/#traefik-with-a-sign-in-service)
- <span id="nginx-proxy-manager-with-a-sign-in-service"></span>[Nginx Proxy Manager with a sign-in service](../sign-in/#nginx-proxy-manager-with-a-sign-in-service)
