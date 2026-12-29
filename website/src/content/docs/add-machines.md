---
title: Add machines
description: Install the Farranest agent on Linux and Windows machines, and choose what it may do there.
---

There is an agent for Linux, described here, and one for Windows that [only measures](#on-a-windows-machine).

On Linux, `farranest-agent` is a single binary (amd64, arm64) for systems with systemd and glibc: Debian, Ubuntu, Fedora and similar, not Alpine. It measures its machine and answers a closed list of commands. It runs scripts for Farranest only if you allow it on the machine: scheduled tasks with `--tasks` (below), and [commands that you approve one by one](#running-commands-you-approve).

`deploy/agent/install.sh` installs it as the `farranest-agent` systemd service, running as its own user, with its configuration in `/etc/farranest/agent.yml`. It never overwrites an existing `agent.yml`, so running it again updates the binary and keeps your settings.

## On the host that runs the hub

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

## On another machine

The agent connects to the Farranest address you set under *Settings → Alerts → This server*, so that address must be reachable from the machine: normally your reverse proxy's `https://` address. The compose file publishes Farranest only on the hub's loopback, which other machines cannot reach. If your proxy asks for a sign-in or limits addresses, [open the agents' path](../reverse-proxy/).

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

## Changing the apps' files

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

## Running commands you approve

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

## Disks behind a RAID controller

`--smart` opens disks (`/dev/sd*`, `/dev/mmcblk*`) and NVMe drives, and keeps every other device closed. If `smartctl` reads your disks through a RAID controller's own device, add that device to `/etc/systemd/system/farranest-agent.service.d/smart.conf`, using its name in the *Character devices* list of `/proc/devices`:

```ini
DeviceAllow=char-NAME rw
```

Then run `systemctl daemon-reload` and `systemctl restart farranest-agent`. Running `install.sh` again keeps your changes to that file.

## On a Windows machine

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
