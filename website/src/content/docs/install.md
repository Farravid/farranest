---
title: Install
description: Run Farranest with Docker Compose, add machines with the agent, and put a reverse proxy in front.
---

## Requirements

- A Linux host with Docker and the `compose` plugin. amd64 and arm64 are supported, including a 64-bit Raspberry Pi.
- A reverse proxy with HTTPS in front of Farranest (Caddy, Traefik or Nginx Proxy Manager, below). For a first look on `localhost` you can skip it.

## Run the hub

```sh
git clone https://github.com/Farravid/farranest.git
cd farranest
openssl rand -base64 32 > secrets/farranest_secret_key.txt
chmod 600 secrets/farranest_secret_key.txt
sudo chown 65532:65532 secrets/farranest_secret_key.txt
docker compose up -d --build
```

The key encrypts the secrets Farranest stores (ntfy tokens, AI keys, TOTP seeds). Keep a copy of it (a password manager is fine): without it the stored secrets cannot be read. The container runs as user 65532 and reads the file through a bind mount, so that user must own it. The `chown` plus `chmod 600` keeps every other user on the host out of the file; after the `chown` you need `sudo` to read it yourself. Without the `chown`, Farranest fails to start with `permission denied`.

The compose file publishes Farranest on `127.0.0.1:8080` only. It starts the hub, three small socket proxies (read, container actions, prune) and the network scanner, all with dropped capabilities and read-only filesystems.

Open `http://127.0.0.1:8080`. The setup wizard asks for:

1. **An admin account.** Passwords need at least 10 characters.
2. **Docker.** It is already pointed at the read-only socket proxy. Your containers show up in the *Detected* tray to accept with one click.
3. **Alerts.** An ntfy server and topic (your own, or `https://ntfy.sh` with a topic nobody can guess), with a button to send a test. More channels are under *Settings → Alerts*.
4. **AI (optional).** Skip it, or see [AI](../ai/).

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

## Add machines with the agent

`farranest-agent` is a single static binary for Linux (amd64, arm64) that needs glibc: Debian, Ubuntu, Fedora and similar, not Alpine. It measures its machine and answers a closed list of commands. It cannot run programs on request because it has no code for that.

### On the host that runs the hub

The agent runs natively, so it can see systemd and the journal. It pairs with the hub through a Unix socket that both share (`/run/farranest`, which the compose file already mounts):

```sh
sudo sh deploy/agent/install.sh --local
```

### On another machine

In Farranest, open *Machines → Add machine*. It gives you a one-time token (valid for 24 hours) and a command like this:

```sh
curl -fsSL https://farranest.example.com/api/v1/agent/install.sh | sudo sh -s -- \
  --hub https://farranest.example.com --hub-key ed25519:... --token ...
```

The script downloads `farranest-agent-linux-<arch>` and `checksums.txt` from the GitHub release and checks the SHA-256. `--hub-key` pins the hub's key so the agent trusts nobody else from the first contact. It is required: without it the script stops, and an agent with no pinned key does not connect over the network. The enrollment token travels encrypted, only after the hub has proved that key.

If the Farranest address in Settings starts with `http://`, Add machine does not offer the `curl … | sudo sh` command, because anyone on your network could swap the script for their own. Fetch `deploy/agent/install.sh` from the GitHub repository over https, or copy it from the hub's host, and run the `sudo sh install.sh …` command it shows in the folder where you saved it.

Other options:

| Option | Effect |
|---|---|
| `--version v1.2.3` | Install a given release instead of the latest. |
| `--from-hub` | Download the binary from the hub, for machines without internet access. |
| `--binary ./farranest-agent` | Use a binary you already have. |
| `--smart` | Read disk health (SMART). Needs `smartmontools`. |
| `--tasks` | Let Farranest create scheduled tasks and backup plans on this machine. They run as root, so this is root for Farranest on that machine. Off by default. |

`checksums.txt` is signed with cosign. To check it by hand:

```sh
cosign verify-blob --bundle checksums.txt.sigstore.json \
  --certificate-identity-regexp '^https://github.com/farravid/farranest/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  checksums.txt
```

An agent that arrives without a token waits as *pending* with its fingerprint. Approve it only if the fingerprint matches what `sudo -u farranest-agent farranest-agent fingerprint` prints on that machine.

To see and act on that machine's containers, run two `lscr.io/linuxserver/socket-proxy` proxies bound to loopback there (read-only with `CONTAINERS=1`, `NETWORKS=1`, `ALLOW_LOGS=1` and `POST=0` on `127.0.0.1:2375`, and one with only `ALLOW_START`, `ALLOW_STOP` and `ALLOW_RESTARTS` on `127.0.0.1:2376`) and set them as `docker.endpoint` and `docker.actions` in `agent.yml`. `agent.example.yml` has the full command. Any user on the machine can reach those ports, so use linuxserver's proxy rather than tecnativa's: with `CONTAINERS=1`, tecnativa's also lets anyone copy files out of any container through `/archive` and `/export`. The agent is never in the `docker` group. The [agent options](../configuration/#agentyml) are listed on the configuration page.

There is also a compose profile that runs the agent in a container (`docker compose --profile agent up -d`). A containerized agent cannot see or restart systemd units or read the journal.

## Put a proxy in front

Whatever proxy you use, three things apply:

- Set `FARRANEST_TRUSTED_PROXIES` to the proxy's IP or network, so Farranest sees the real client address for rate limiting and the session list.
- Set the public URL in *Settings → Alerts*, under *This server*. Alert links and OIDC use it.
- The live event stream is Server-Sent Events. Turn off response buffering for `/api/v1/events` if your proxy buffers.

### Caddy

```
farranest.example.com {
    reverse_proxy farranest:8080
}
```

If Caddy runs on the host rather than in Docker's network, use `reverse_proxy 127.0.0.1:8080`.

### Traefik

With the Docker provider, add labels to the `farranest` service and join Traefik's network:

```yaml
    labels:
      traefik.enable: "true"
      traefik.http.routers.farranest.rule: Host(`farranest.example.com`)
      traefik.http.routers.farranest.entrypoints: websecure
      traefik.http.routers.farranest.tls: "true"
      traefik.http.services.farranest.loadbalancer.server.port: "8080"
```

### Nginx Proxy Manager

Create a proxy host with the scheme `http`, forward host `farranest` (or `127.0.0.1`) and port `8080`, enable *Websockets Support*, and request a certificate. In *Advanced*, add:

```
location /api/v1/events {
    proxy_pass http://farranest:8080;
    proxy_buffering off;
}
```

### Let Farranest read your proxy

Farranest can read the routes your proxy serves and offer them as services: a Caddyfile, `caddy-docker-proxy` labels, Traefik's API or its Docker labels, or Nginx Proxy Manager's API. Turn each one on under *Settings → Discovery*. Nginx Proxy Manager accounts with two-factor authentication are not supported; use a dedicated account without it.

### Single sign-on

*Settings → Users & sign-in* lists the users, adds and deletes them, and accepts OIDC (Authentik, Authelia, Keycloak, Pocket ID and others; the redirect URI is `https://<your-farranest>/api/v1/auth/oidc/callback`) or a trusted header such as `Remote-User`, accepted only from the exact IP of your proxy. With OIDC on, the page shows the redirect URI to copy into your provider.

Accounts that sign in through OIDC or the header have no password in Farranest, and they cannot set one: removing someone from your provider removes their access. The first sign-in creates the account as a viewer. To give someone more than that, add their account here before they first sign in, with their username in your provider and the password left empty. With OIDC the username is the provider's `preferred_username`, or its subject ID if it sends none; Farranest does not use the email address. Make sure your provider does not let people pick or change their own `preferred_username`, and limit which of its users may open Farranest, because anyone who can sign in to the provider's Farranest app gets at least a viewer account.

The header never signs in an account that has a password, such as the admin you created during setup. If your proxy runs on the same host as Farranest, its IP is `127.0.0.1` or the Docker network gateway, and any program on that host can send the header from there too; the page warns about it. In that case, keep admin accounts on a password, or run the proxy in Docker with a fixed IP on Farranest's network.

## Update Farranest

```sh
git pull
docker compose up -d --build
```

The database is migrated on start. Back up the `farranest-data` volume and `secrets/farranest_secret_key.txt` first if you want a way back.
