---
title: Install
description: Run Farranest with Docker Compose, add machines with the agent, and put a reverse proxy in front.
---

## Requirements

- A Linux host with Docker and the `compose` plugin. amd64 and arm64 are supported, including a 64-bit Raspberry Pi.
- A reverse proxy with HTTPS in front of Farranest (Caddy, Traefik or Nginx Proxy Manager, below). For a first look on `localhost` you can skip it.
- A private network to reach it from: your LAN, or a VPN such as WireGuard or Tailscale. Farranest must not be reachable from the internet; see [Security](../security/).

## Run the hub

```sh
git clone https://github.com/Farravid/farranest.git
cd farranest
openssl rand -base64 32 > secrets/farranest_secret_key.txt
chmod 600 secrets/farranest_secret_key.txt
sudo chown 65532:65532 secrets/farranest_secret_key.txt
docker compose up -d
```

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

## Add machines with the agent

There is an agent for Linux, described here, and one for Windows that [only measures](#on-a-windows-machine).

On Linux, `farranest-agent` is a single binary (amd64, arm64) for systems with systemd and glibc: Debian, Ubuntu, Fedora and similar, not Alpine. It measures its machine and answers a closed list of commands. It runs scripts for Farranest only if you allow it on the machine: scheduled tasks with `--tasks` (below), and [commands that you approve one by one](#running-commands-you-approve).

`deploy/agent/install.sh` installs it as the `farranest-agent` systemd service, running as its own user, with its configuration in `/etc/farranest/agent.yml`. It never overwrites an existing `agent.yml`, so running it again updates the binary and keeps your settings.

### On the host that runs the hub

The agent runs natively, so it can see systemd and the journal. It pairs with the hub through a Unix socket that both share (`/run/farranest`, which the compose file already mounts), with no token. From the `farranest` folder:

```sh
sudo sh deploy/agent/install.sh --local
```

This downloads the agent from the latest GitHub release. If that download fails, the script prints the commands below. To install the agent that came with your hub image instead, for example on a host without internet access, copy it out of the container and pass it with `--binary` (use `linux-arm64` on an arm64 host):

```sh
docker compose cp farranest:/usr/local/share/farranest/agents/farranest-agent-linux-amd64 ./farranest-agent
sudo sh deploy/agent/install.sh --local --binary ./farranest-agent
```

Until the agent is installed, the hub's log says `local agent socket not available; retrying in the background`: on the first `docker compose up` Docker creates `/run/farranest` owned by root, and the hub keeps trying until `install.sh --local` gives the folder its owner (Farranest) and group (the agent). Nothing to restart.

Before the agent connects, *Infrastructure → Machines* already lists the host, named after the hub's container ID and without metrics: Farranest knows it from Docker. Within a minute of the install the agent connects, the entry takes the host's name and its metrics appear. To choose the name yourself, set `FARRANEST_HOSTNAME` in `docker-compose.yml`.

### On another machine

The agent connects to the Farranest address you set under *Settings → Alerts → This server*, so that address must be reachable from the machine: normally your reverse proxy's `https://` address. The compose file publishes Farranest only on the hub's loopback, which other machines cannot reach. If your proxy asks for a sign-in or limits addresses, [open the agents' path](#put-a-proxy-in-front).

In Farranest, open *Infrastructure → Machines → Add machine*. It gives you a one-time token (valid for 24 hours) and, on the *Linux* tab, a command like this:

```sh
curl -fsSL https://farranest.example.com/api/v1/agent/install.sh | sudo sh -s -- \
  --hub https://farranest.example.com --hub-key ed25519:... --token ...
```

The real command is longer: it also says which agent to install and its SHA-256 (`--sha256`), one hash per architecture. On a released version of Farranest the script downloads that same version from the GitHub release (`--version`); on a hub you built yourself or on the `edge` image, which have no release, it downloads the agent from the hub (`--from-hub`). If the file is not the one the command names, nothing is installed. For a machine that cannot reach GitHub, replace `--version vX.Y.Z` with `--from-hub`: the hash is the same.

The token is part of the command, so other users of that machine can see it in the process list while the script runs, and it stays in your shell history. It works once and only for 24 hours.

`--hub-key` pins the hub's key so the agent trusts nobody else from the first contact. It is required: without it the script stops, and an agent with no pinned key does not connect over the network. The enrollment token travels encrypted, only after the hub has proved that key.

If the Farranest address in Settings starts with `http://`, Add machine does not offer the `curl … | sudo sh` command, because anyone on your network could swap the script for their own. Fetch `deploy/agent/install.sh` from the GitHub repository over https, or copy it from the hub's host, and run the `sudo sh install.sh …` command it shows in the folder where you saved it.

Other options:

| Option | Effect |
|---|---|
| `--name NAME` | Name Farranest shows for the machine. Default: its hostname. |
| `--version v1.2.3` | Install a given release instead of the latest. |
| `--from-hub` | Download the binary from the hub, for machines without internet access. |
| `--sha256 amd64:HEX,arm64:HEX` | Install only a binary with this hash, wherever it comes from. |
| `--binary ./farranest-agent` | Use a binary you already have. |
| `--smart` | Read disk health (SMART). Needs `smartmontools`. The agent gets `CAP_SYS_ADMIN`, `CAP_SYS_RAWIO` and access to the raw disks, so anyone who took over its process would be practically root there. Off by default. Disks behind a RAID controller need [one more line](#disks-behind-a-raid-controller). |
| `--tasks` | Let Farranest create scheduled tasks and backup plans on this machine. They run as root, so this is root for Farranest on that machine. Off by default. |
| `--checks` | Let Farranest check monitors [from this machine](../monitors/#check-from-another-machine), for what only it reaches. Off by default. |
| `--yes` | Ask nothing. It allows nothing either: what the script would ask stays off. |

The first time, in a terminal, the script asks two questions: whether Farranest may [change the apps' files](#changing-the-apps-files) and whether it may [run commands you approve](#running-commands-you-approve). The default answer is no. With `--yes`, without a terminal, or on a machine that already has an `agent.yml`, it does not ask and both stay as they were, which is off unless you turned them on. Only `agent.yml`, on the machine, changes them later: Farranest cannot.

`checksums.txt` is signed with cosign. To check it by hand:

```sh
cosign verify-blob --bundle checksums.txt.sigstore.json \
  --certificate-identity-regexp '^https://github.com/Farravid/farranest/\.github/workflows/release\.yml@' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  checksums.txt
```

An agent that arrives without a token waits as *pending* with its fingerprint. Approve it only if the fingerprint matches what `sudo -u farranest-agent farranest-agent fingerprint` prints on that machine.

If the agent uses the name of a machine you already approved, the approval says so. That is expected when you have just reinstalled that machine's agent, because it has a new key; otherwise reject it. At most 20 machines wait at once. When there is no room, a new agent takes the place of one that has not tried to connect for 10 minutes; a sign-up token always works. The Machines page warns when the list is full: reject the ones you do not recognize, or add your machine with a token from *Add machine*, which skips the list.

When you remove a machine in Farranest, its agent is refused from then on and does not come back as pending. To add the same machine again, give its agent a new sign-up token. The hub's own host, connected through the local socket, is the exception: it is never refused, so removing it does not lock it out and it is added again when its agent reconnects.

To see and act on that machine's containers, run two `lscr.io/linuxserver/socket-proxy` proxies bound to loopback there (read-only with `CONTAINERS=1`, `IMAGES=1`, `NETWORKS=1`, `ALLOW_LOGS=1`, `EVENTS=1` and `POST=0` on `127.0.0.1:2375`, and one with only `ALLOW_START`, `ALLOW_STOP` and `ALLOW_RESTARTS` on `127.0.0.1:2376`) and set them as `docker.endpoint` and `docker.actions` in `agent.yml`. `agent.example.yml` has the full command. Any user on the machine can reach those ports, so use linuxserver's proxy rather than tecnativa's: with `CONTAINERS=1`, tecnativa's also lets anyone copy files out of any container through `/archive` and `/export`. The install script does not add the agent to the `docker` group, which is equivalent to root; only updating apps through their compose file on that machine needs it (`compose.roots`). The [agent options](../configuration/#agentyml) are listed on the configuration page.

`IMAGES=1` lets Farranest know the digest of the image a container runs, which it needs to notice a new image under the same tag (`latest`, `stable`). It also lets any user on the machine download its images through that port. If you set up the proxy without it, add it and recreate the proxy; if you leave it out, those apps show "the digest of the running image is unknown".

`EVENTS=1` lets Farranest show what happened to a container in the last day. Without it everything else works. If you set up the proxy before this version, add it and recreate the proxy.

From then on Farranest can also [look inside the machine](../security/#what-farranest-reads-inside-a-machine) when something fails. Set `allow.look: false` in `agent.yml` to refuse it.

#### Changing the apps' files

Farranest can [change an app's compose file, `.env` or configuration](../security/#changing-an-apps-files), but not until you allow it on the machine. The agent needs Docker, which is equivalent to root, and permission to write in the folders of your apps and to leave each file with the owner it had:

1. Add the agent to the Docker group: `sudo usermod -aG docker farranest-agent`.
2. Run `sudo systemctl edit farranest-agent` and add these lines, with your folders:

   ```ini
   [Service]
   SupplementaryGroups=docker
   ReadWritePaths=/opt/appdata
   CapabilityBoundingSet=CAP_CHOWN CAP_FOWNER CAP_DAC_OVERRIDE
   AmbientCapabilities=CAP_CHOWN CAP_FOWNER CAP_DAC_OVERRIDE
   ```

3. In `/etc/farranest/agent.yml`, set the same folders and allow it. If the file already has an `allow` or a `compose` section, change it there instead of adding another one:

   ```yaml
   allow:
     edit: true
   compose:
     roots: [/opt/appdata]
   ```

4. Run `sudo systemctl restart farranest-agent`.

Without the write permission the agent refuses the change and says which file it could not write. It needs Docker Compose version 2.

To run the agent in a container instead, use the *Docker Compose* tab of *Add machine*, which gives a compose block with the hub address, key and token already filled in. A containerized agent cannot see or restart systemd units or read the journal.

#### Running commands you approve

Farranest can [run a command that you approve](../security/#commands-you-approve) on this machine, but not until you allow it here. The command runs as root, so whoever controls Farranest could then become root on this machine. The other users of the machine can read a command while it runs, so do not write secrets in one.

1. In `/etc/farranest/agent.yml`, allow it. If the file already has an `allow` section, change it there instead of adding another one:

   ```yaml
   allow:
     commands: true
   ```

2. Write the polkit rule again, which lets the agent start the command, and restart the agent:

   ```sh
   sudo farranest-agent polkit -config /etc/farranest/agent.yml \
     | sudo tee /etc/polkit-1/rules.d/50-farranest-agent.rules >/dev/null
   sudo systemctl restart farranest-agent
   ```

   With `allow.commands`, that rule lets the agent's user manage every systemd unit of the machine, as `--tasks` does.

To turn it off, set `commands: false` and repeat step 2. The machine's page in Farranest shows whether it is allowed, and cannot change it.

#### Disks behind a RAID controller

`--smart` opens disks (`/dev/sd*`, `/dev/mmcblk*`) and NVMe drives, and keeps every other device closed. If `smartctl` reads your disks through a RAID controller's own device, add that device to `/etc/systemd/system/farranest-agent.service.d/smart.conf`, using its name in the *Character devices* list of `/proc/devices`:

```ini
DeviceAllow=char-NAME rw
```

Then run `systemctl daemon-reload` and `systemctl restart farranest-agent`. Running `install.sh` again keeps your changes to that file.

### On a Windows machine

The Windows agent measures the machine and does nothing else. It needs 64-bit Windows 10, 11 or Server on an amd64 (x64) processor.

1. Set the Farranest address under *Settings → Alerts → This server*, as for [any other machine](#on-another-machine).
2. In Farranest, open *Infrastructure → Machines → Add machine* and choose the *Windows* tab.
3. On the Windows machine, open PowerShell as administrator and run the command it shows.

The command carries a one-time token, the hub's key and the SHA-256 of the agent, as on Linux: if the downloaded file is not the one the command names, nothing is installed. If the Farranest address starts with `http://`, the page asks you to get `install.ps1` from GitHub over https instead.

What it measures:

| Metric | Measured |
|---|---|
| Processor use, memory, disk space, network traffic | Yes |
| NVIDIA GPU: use, memory, temperature and power | Yes, with NVIDIA's driver installed |
| Processor temperature | No. Windows needs a separate driver to read it. |
| Disk activity, disk health (SMART), system load | No |

Farranest does not offer tasks, backups, checks from this machine, file editing, service restarts, logs or system updates there, and the agent refuses them if the hub asks.

The agent runs as the `farranest-agent` service, under its own account, `NT SERVICE\farranest-agent`. The account has no password and is not an administrator. Everything is in `C:\Program Files\Farranest`: the program, and a `data` folder with `agent.yml` and the agent's identity, which only administrators, the system and the service can read.

Desktops and laptops start as *Sometimes off*: turning one off is not a failure and raises no alert. You can change it on the machine's page.

The options are those of the Linux script that apply here: `-Name`, `-Version`, `-FromHub`, `-Sha256` (a single hash) and `-Binary`.

To update the agent, copy a new command from *Add machine*, delete `-Token` and its value, and run the rest. It keeps `agent.yml` and the machine stays the same one. If the update fails, the previous agent starts again. The exception is a link (a junction or a symbolic link) inside the `data` folder: the agent never makes one, so the script says where it is and leaves the service stopped.

These commands, in PowerShell as administrator, show the agent's messages and its fingerprint:

```powershell
Get-WinEvent -ProviderName farranest-agent -MaxEvents 20
& "$env:ProgramFiles\Farranest\farranest-agent.exe" fingerprint
```

To uninstall it, remove the service and then the folder:

```powershell
& "$env:ProgramFiles\Farranest\farranest-agent.exe" uninstall
Remove-Item -Recurse "$env:ProgramFiles\Farranest"
```

## Put a proxy in front

Serve Farranest only on your LAN or VPN. If your proxy also publishes sites to the internet, give Farranest a route that only answers private addresses, or a separate entry point that is not port-forwarded. The [status page guide](../status-page/#let-people-reach-it) has an example of each for Caddy, Traefik and Nginx Proxy Manager.

Whatever proxy you use, these things apply:

- Set `FARRANEST_TRUSTED_PROXIES` to the proxy's IP, so Farranest sees the real client address for rate limiting, the session list and the audit log. Give the proxy a fixed address in its Docker network rather than trusting the whole network: every address you trust can set `X-Forwarded-For`, so any container in a trusted network could pose as another client. Farranest warns at start when a trusted entry is a network rather than a single IP.
- Set *Farranest address* in *Settings → Alerts*, under *This server*, to the proxy's `https://` address. Alert links, OIDC and the agent install command use it.
- The live event stream is Server-Sent Events. Turn off response buffering for `/api/v1/events` if your proxy buffers. When a page has been without the stream for ten seconds, a notice at the top says that there is no connection and how old the data on screen is.
- Agents on other machines connect over a WebSocket at `/api/v1/agent/ws`. Caddy and Traefik pass WebSockets through without extra settings.
- If the proxy asks for a sign-in (Authelia, Authentik, basic auth, Cloudflare Access) or only lets some addresses in, deal with `/api/v1/agent/`. An agent has no browser to sign in with, so take that path out of the sign-in. Farranest serves it without a login anyway: the channel checks keys and tokens itself. If the limit on addresses is what keeps Farranest off the internet, keep it and add the addresses of your machines. The install script, the agent download and the channel are all under that path, so a `403` while installing an agent, or in its log when it connects, comes from the proxy.

### Certificates from your own CA

If your proxy uses certificates from a certificate authority of your own (`step-ca`, `mkcert`, Caddy's `tls internal`), Farranest and its agents have to trust that CA too. Otherwise HTTPS monitors fail with a certificate error and agents cannot connect. You need the CA's certificate in PEM format, never its key.

For Farranest, copy the certificate next to `docker-compose.yml`, readable by everyone (`chmod 644 my-ca.crt`), and add it to the volumes of the `farranest` service. The public CAs stay trusted:

```yaml
    volumes:
      - ./my-ca.crt:/etc/ssl/certs/my-ca.crt:ro
```

An agent in a container needs the same line in its own service.

On each machine with a native agent, add the CA to the system before you run the install command, because `curl` needs it as well. On Debian and Ubuntu:

```sh
sudo cp my-ca.crt /usr/local/share/ca-certificates/my-ca.crt
sudo update-ca-certificates
```

On Fedora, copy it to `/etc/pki/ca-trust/source/anchors/` and run `sudo update-ca-trust`. If the agent was already installed, restart it with `sudo systemctl restart farranest-agent`.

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

Create a proxy host with the scheme `http`, forward host `farranest` (or `127.0.0.1`) and port `8080`, enable *Websockets Support*, and request a certificate. Live events need nothing else: Farranest tells nginx not to buffer them.

:::caution[Remove the old events block]
Earlier versions of this page asked for a `location /api/v1/events` block in *Advanced*. Delete it if you have it. Nginx Proxy Manager does not apply the proxy host's access list to locations written there, so that path skips the list. Farranest still asks for a session or an API key on it. If you sign in through a trusted header, use the [example for the sign-in service](#nginx-proxy-manager-with-a-sign-in-service) too.
:::

### The public status page

The [public status page](../status-page/) is off by default and listens on its own port, `8081`. Its page has the route for each of these proxies. If you open it to the internet, send the public route to `8081` and keep `8080` private.

### Let Farranest read your proxy

Farranest can read the routes your proxy serves and offer them as services: a Caddyfile, `caddy-docker-proxy` labels, Traefik's API or its Docker labels, or Nginx Proxy Manager's API. Turn each one on under *Settings → Discovery*. Nginx Proxy Manager accounts with two-factor authentication are not supported; use a dedicated account without it.

On Overview, a small padlock next to a service's name means that you sign in to it with a service such as Authelia. Hover it, tap it or move to it with the keyboard to read who asks:

- «Authelia asks you to sign in before it opens. The app may ask you too.» The proxy asks before the front page opens. Farranest reads this from the proxy. If you are already signed in there, you may only see the app's own sign-in.
- «You sign in with Authelia». The app itself sends you to the sign-in service, for example with OIDC. Farranest cannot see this from outside, so [you say it](#say-how-an-app-signs-you-in).

An app with its own username and password, and no sign-in service, has no padlock.

Farranest recognizes Authelia, Authentik, Tinyauth, oauth2-proxy, Pomerium, Keycloak and Cloudflare Access by the address the proxy asks. For any other, and for a password or an access list of the proxy itself, it says that the proxy controls who can open the service.

The proxy's mark goes with the link of the card, so it also appears on services you added by hand, and a link straight to `http://address:port` has none because it does not go through the proxy. It follows the proxy's configuration at each discovery pass. When the proxy cannot be read, the last known mark stays for a day.

What Farranest looks for in each proxy:

- **Caddy**, in a Caddyfile or in labels: `forward_auth` and `basic_auth`, also inside `handle` and `route` blocks and in snippets.
- **Traefik**, through its API or its labels: the `forwardAuth`, `basicAuth` and `digestAuth` middlewares, also inside a `chain`.
- **Nginx Proxy Manager**: an access list, and `auth_request` in the advanced configuration of the host or of its `/` location, written there or through Authelia's `authelia-authrequest.conf` snippet.

The proxy's padlock is about the front page (`/`) only. A service that asks for a sign-in just under `/admin` has none. Farranest also leaves it out when it cannot be sure, so a missing padlock does not prove that a service is open:

- The sign-in depends on who is asking, for example when it is skipped for the addresses at home.
- Traefik's labels name a middleware defined somewhere else, such as `authelia@file`. Read Traefik through its API to see those.
- The Caddyfile imports the sign-in from another file, or labels import a snippet that is not in the labels of any container.
- The sign-in is a `reverse_proxy` written by hand instead of `forward_auth`, or comes from another Caddy or Traefik plugin.

Farranest reads the proxy's configuration, not the rules of the sign-in service. If Authelia has a `bypass` rule for a host, the service still shows the padlock although it opens without signing in. Take it off as described below.

#### Say how an app signs you in

There are two ways, and neither changes what opens or how the service is monitored:

- **On the container**, the `farranest.login` label: the name of the sign-in service, such as `"Authelia"`, or `"none"` for no padlock. Put it on the container the card is about, or on a helper of the same compose project that publishes no port and has no address of its own. Farranest reads it again every 30 seconds, so adding, changing or removing it is enough, also when the service is already on Overview.
- **On the card**, *Edit* → *Sign-in*: *With a sign-in service* and its name, *None*, or *Automatic* to go by the label and the proxy.

The card wins over the label, and the label over the proxy. There is one exception: when the proxy already asks for a sign-in, a label with a name changes nothing, because the proxy asks first.

### Single sign-on

*Settings → Users & sign-in* lists the users, adds and deletes them, and accepts OIDC (Authentik, Authelia, Keycloak, Pocket ID and others; the redirect URI is `https://<your-farranest>/api/v1/auth/oidc/callback`) or a trusted header such as `Remote-User`, accepted only from the exact IP of your proxy. With OIDC on, the page shows the redirect URI to copy into your provider.

Accounts that sign in through OIDC or the header have no password in Farranest, and they cannot set one: removing someone from your provider removes their access. Add each person's account here before they first sign in, with their username in your provider, the role you want and the password left empty.

With OIDC, an identity without an account is refused, and the sign-in page tells the person to ask an administrator for one; Farranest's log has the exact username to add. Turn on *Create accounts on first sign-in* if you prefer that anyone your provider lets into its Farranest app gets a viewer account. That was the only behavior before this setting existed, so it stays on in an install that updates, and the page shows a warning while it is on. Accounts that already signed in once keep working either way. The trusted header always creates the account, as a viewer.

With OIDC the username is the provider's `preferred_username`, or its subject ID if it sends none; Farranest does not use the email address. A username longer than 64 bytes, with control or invisible characters, with a comma, ending in `)`, equal to `system`, or starting with `key:` or `agent:` is refused for a new account, local ones too. An account that already has such a name keeps signing in, and Farranest names it in a warning at start. Make sure your provider does not let people pick or change their own `preferred_username`, and limit which of its users may open Farranest, because the first identity to sign in with the username of an account you prepared gets that account. Upper and lower case count as the same name, and accounts created by the trusted header can be claimed this way too.

The header never signs in an account that has a password, such as the admin you created during setup. If your proxy runs on the same host as Farranest, its IP is `127.0.0.1` or the Docker network gateway, and any program on that host can send the header from there too; the page warns about it. Set a proxy secret to close that.

#### Proxy secret

With a proxy secret, the header only signs in requests that also carry the secret in `X-Farranest-Proxy-Secret`, so being able to connect from the proxy's IP is no longer enough. It is optional, and *Settings → Users & sign-in* warns while the header is on without one.

1. Generate it: `openssl rand -hex 32`. Farranest asks for at least 32 characters, without spaces.
2. Make the proxy send it on every request to Farranest, as below, and reload the proxy. Until you do step 3, Farranest ignores it.
3. Paste it in *Proxy secret* and save. From then on, requests without it are not signed in by the header. Pages already open keep receiving live events until they reconnect. If you signed in through the header yourself, Farranest refuses a secret that your proxy is not sending yet, so to change an existing secret sign in with a password, or remove the old one first. If you get it wrong, sign in with an account that has a password, such as the admin you created during setup; Farranest's log says when the proxy's secret is missing or wrong.

The secret is as good as a password to every account that signs in through the header: keep the proxy's configuration readable only by its administrator. Farranest stores it encrypted and never shows it again.

The examples below use Authelia as the sign-in service, at `authelia:9091`, and `Remote-User` as the header. With another service, change its address and the header's name. They have two parts:

- Agents and push monitors cannot sign in to Authelia, so `/api/v1/agent/` and `/api/v1/push/` skip it. Those requests go without the user header and without the secret. Farranest checks them with the agent's key or the monitor's token.
- Everything else goes through Authelia first, and the proxy replaces any user header or secret that the visitor sends.

API keys and the approval buttons in ntfy do not pass Authelia either, so they stop working through this address.

#### Caddy with a sign-in service

```
farranest.example.com {
    @machines path /api/v1/agent/* /api/v1/push/*
    handle @machines {
        reverse_proxy farranest:8080 {
            header_up -Remote-User
        }
    }
    handle {
        forward_auth authelia:9091 {
            uri /api/authz/forward-auth
            copy_headers Remote-User
        }
        reverse_proxy farranest:8080 {
            header_up X-Farranest-Proxy-Secret "your-secret"
        }
    }
}
```

Use Caddy 2.11.6 or later. Before 2.11.2, `copy_headers` keeps the `Remote-User` that the visitor sent when the sign-in service answers without one. Before 2.11.6, with many requests at once, Caddy can send some of the sign-in checks to Farranest instead of the sign-in service, and those requests fail with a 404.

Caddy's admin API, on `localhost:2019` by default, shows its whole configuration, secret included, to any program on the same host or in the same container. If Caddy runs on the host, move the API to a socket only Caddy can open, in the global options at the top of the Caddyfile:

```
{
    admin "unix//var/lib/caddy/admin.sock|0600"
}
```

Restart Caddy instead of reloading it that first time, because the reload looks for the API at its new address. The folder must be one Caddy can write to; `/var/lib/caddy` is the one its Linux packages use. Then run `chown root:caddy /etc/caddy/Caddyfile && chmod 640 /etc/caddy/Caddyfile`, because the packages leave that file readable by everyone. If Farranest reads that Caddyfile to discover your routes, let its user read it too: `setfacl -m u:65532:r /etc/caddy/Caddyfile`.

#### Traefik with a sign-in service

Put the middlewares in a [file provider](https://doc.traefik.io/traefik/providers/file/) file rather than in labels, because anyone who can list containers can read their labels:

```yaml
http:
  middlewares:
    authelia:
      forwardAuth:
        address: http://authelia:9091/api/authz/forward-auth
        authResponseHeaders:
          - Remote-User
    farranest-secret:
      headers:
        customRequestHeaders:
          X-Farranest-Proxy-Secret: "your-secret"
    farranest-no-user:
      headers:
        customRequestHeaders:
          Remote-User: ""
```

Traefik's API shows the secret to whoever can reach it, so do not use `api.insecure`: serve the API through a router with a sign-in, as Traefik's documentation describes. Restrict the file too, for example with `chmod 600`.

Then add the middlewares to Farranest's router, and a second router for agents and push monitors, in the labels of the `farranest` service:

```yaml
    labels:
      traefik.http.routers.farranest.middlewares: authelia@file,farranest-secret@file
      traefik.http.routers.farranest-machines.rule: Host(`farranest.example.com`) && (PathPrefix(`/api/v1/agent/`) || PathPrefix(`/api/v1/push/`))
      traefik.http.routers.farranest-machines.entrypoints: websecure
      traefik.http.routers.farranest-machines.tls: "true"
      traefik.http.routers.farranest-machines.middlewares: farranest-no-user@file
      traefik.http.routers.farranest-machines.service: farranest
```

#### Nginx Proxy Manager with a sign-in service

In the proxy host's *Advanced* tab, add the address where nginx asks Authelia about each request:

```
location = /authelia {
    internal;
    proxy_pass http://authelia:9091/api/authz/auth-request;
    proxy_pass_request_body off;
    proxy_set_header Content-Length "";
    proxy_set_header X-Original-Method $request_method;
    proxy_set_header X-Original-URL https://$http_host$request_uri;
    proxy_set_header X-Forwarded-For $remote_addr;
}
```

Then, in *Custom locations*, add three locations with the same scheme, host and port as the proxy host, and write their lines in each one's gear menu. For `/`:

```
auth_request /authelia;
auth_request_set $user $upstream_http_remote_user;
auth_request_set $login $upstream_http_location;
error_page 401 =302 $login;
proxy_set_header Remote-User $user;
proxy_set_header X-Farranest-Proxy-Secret "your-secret";
```

For `/api/v1/agent/`, and the same again for `/api/v1/push/`:

```
proxy_set_header Remote-User "";
```

Do not write these locations in *Advanced*. There, Nginx Proxy Manager does not apply the proxy host's access list to them. Also, a location that sends requests to Farranest without the lines for `/` passes on whatever user header the visitor sends. If you set no secret in Farranest, or that location adds it, anyone who reaches the proxy can use Farranest on that path under any name, except those of accounts with a password. The events block in earlier versions of this page left the live events open that way.

Leave *Cache Assets* off in this proxy host. With it on, Nginx Proxy Manager serves the paths that end in `.js`, `.css`, `.png` and the like through a location of its own, which has neither the sign-in nor the access list.

With any proxy, check that every route to Farranest replaces or removes the user header the visitor sends. The secret proves that a request came through the proxy, not that the proxy checked the user.

## Update Farranest

```sh
git pull
docker compose pull
docker compose up -d
```

If you build from source, run `git pull` and `docker compose up -d --build` instead.

`git pull` also brings the compose file's changes. If you keep your own copy of `docker-compose.yml`, compare it with the new one. Since 1.0 the `socket-proxy-prune` service runs `deploy/socket-proxy/prune.cfg`, which allows only pruning: copy that file next to your compose file, in the same `deploy/socket-proxy/` folder, before `docker compose up -d`. Without it Docker creates an empty directory in its place and the prune proxy does not start. The *Docker proxy permissions* monitor fails while that proxy still allows more.

The database is migrated on start. Back up the `farranest-data` volume and `secrets/farranest_secret_key.txt` first if you want a way back.

Version 1.0 also reseals every stored secret in a new format that older versions cannot read. To go back to a version before 1.0, restore the copy made before the update, with the same secret key; starting the old version on the migrated database does not work. If you do start it, it makes a new agent identity, and 1.0 then refuses to start with a message that says so. Restore the copy at that point.

To update an agent, copy a new command from *Add machine*, delete `--token` and its value, and run the rest on the agent's machine. An agent that is already installed needs no token, and one that nobody uses would stay valid for 24 hours in the shell history. It replaces the binary, keeps `/etc/farranest/agent.yml`, `--smart` and `--tasks`, and restarts the service; the machine stays the same one. The command you used the first time names the agent of that day, so it would install the old version again, or stop if it takes the binary from the hub. On Windows, delete `-Token` and its value instead.
