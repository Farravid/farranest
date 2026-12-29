---
title: Security
description: Do not expose Farranest to the internet. The threat model in brief, and how to report a vulnerability.
---

:::danger[Do not expose Farranest to the internet]
Farranest can restart containers, apply updates and run scripts as root on your machines. It is designed for a trusted home network, behind HTTPS, reachable from your LAN or over a VPN such as WireGuard or Tailscale. Do not forward a port to it, and do not publish it through a public tunnel or a public reverse proxy route.
:::

The one part made for people outside is the [public status page](../status-page/). It is off by default and has its own port, which serves that page and nothing of the panel. If you publish it, publish only that port.

The panel's login has argon2id passwords, TOTP, rate limiting and OIDC, and it is written with care. That is not enough to put a tool with this much reach on the open internet: one bug, or one leaked password, would be a way into your whole network. Keep it private:

- The example compose file publishes Farranest on `127.0.0.1:8080` only. Keep it that way and reach it through your reverse proxy.
- Give the proxy route for Farranest a name that resolves only inside your network (for example under `home.arpa`), and do not port-forward the entry point it uses.
- From outside your home, connect to your network over a VPN first.

## What it protects

| Asset | Why it matters |
|---|---|
| Docker access | Whoever controls the Docker socket controls the machine. |
| API keys | An agent usually drives Farranest. A stolen key acts with its permissions. |
| Accounts and sessions | They reach your network inventory and, with the right permission, start, stop, update and restart. |
| Agent identities | Each agent has an ed25519 key, and so does the hub. |
| Stored secrets | ntfy tokens, webhook secrets, OIDC and AI keys, TOTP seeds. |
| Alert integrity | A false or silenced alert hides a real outage. |
| Privacy | Farranest must not tell third parties what you run or when you use it. |

## Who it defends against

1. A device on your LAN that has been compromised.
2. A compromised container on the same host.
3. **Hostile text inside the data Farranest reads**: container names and labels, service pages, release notes, logs. This matters most for AI agents and the chat.
4. A user with a read-only role who tries to change things.
5. An AI agent tricked by hostile text into using its key for something nobody asked for.

Out of scope: an attacker with root on the host, a compromised OIDC provider or reverse proxy that you configured, and physical attacks.

## How the design answers

- **No Docker socket in the hub.** It reads Docker through a proxy that allows only `GET`. Start, stop and restart go through a second proxy, pruning through a third, and in-place updates through a fourth that is off by default. Read-only mode removes all of them.
- **Unprivileged containers.** The hub runs as user 65532 with a read-only filesystem, no capabilities and `no-new-privileges`. The scanner has only `NET_RAW`.
- **Agents that cannot run commands.** `farranest-agent` answers a closed list of messages. It restarts only the units you list in `units.restartable`, enforced by a polkit rule as well as by the agent. Hub and agent pin each other's keys, and the channel is encrypted and signed.
- **Scoped keys.** Each API key and MCP tool list is limited to the permissions you gave it. Destructive actions requested by a key wait for a person.
- **Data is not instructions.** Logs, names and release notes reach AI models wrapped as data and are marked untrusted in MCP.
- **Login limits.** Five wrong passwords in 15 minutes block the account and the address, for longer each time. The account block does not apply from a computer where that person has signed in before, so someone else on the LAN cannot lock the admin out on purpose. Changing the password and turning off two-step verification have the same limit.
- **A separate public page.** The status page, off by default, is a server of its own: read-only, no sign-in, cookies, scripts or API, and only the names you wrote for the monitors you chose. Its answers are cached and its connections limited, so strangers cannot load the panel through it.
- **Secrets at rest.** Stored secrets are encrypted with `FARRANEST_SECRET_KEY`. Passwords are hashed with argon2id.
- **No telemetry.** Farranest connects only to what you configure, and shows every destination under *Settings → Outgoing connections*. Air-gapped mode cuts the optional ones.
- **New-version check, off by default.** *Settings → Outgoing connections → Check for new Farranest versions* asks `api.github.com` once a day for the latest release and shows a note next to the version. The request carries no token and nothing about your install. Air-gapped mode and demo mode never make it, and without network it fails quietly.

## What Farranest reads inside a machine

To find out why something fails, you, an API key with permission or an AI agent can ask a machine's agent for:

- **Logs** between two moments, by severity and text: of a container, any systemd unit, the kernel, or the time before the last restart.
- **Processes** using most CPU and memory, with their command line.
- **Disks**: every mount with its space and inodes, the ones that do not answer, and which folders and files take the space (names and sizes, never their content).
- **systemd units and timers**, with their state, dependencies and definition, and the **ports** the machine listens on.
- **Containers**: mounts, command, user, restart policy, health check output and the last day's events. Of their variables, only the names, and the host and port of those that point to another service.
- **Configuration files of an app**: its compose file, its `.env`, and the configuration files in the folders it mounts. The agent leaves out files named after a secret (keys, certificates, `secrets` folders), network mounts, folders that hold more than the app, such as `/var/lib`, Docker's own files, and links that lead outside. An agent installed as a service cannot open files under `/home`, so it says so for an app kept there.

It only reads, and each read has a time and size limit. The agent replaces secrets with `‹hidden›` before anything leaves the machine: every value of a `.env`, values whose name looks like a password, token or key, `Authorization` and `Cookie` headers, passwords in addresses and command lines, private keys and well-known token formats. It goes by names and shapes, so **a password stored under an ordinary name gets through**. An AI agent that reads it sends it to the AI provider you chose.

Reading logs, processes, folder sizes, unit definitions, container details and files needs the `logs` permission. The rest needs `read`. This is on by default. To refuse it on a machine, set `allow.look: false` in its `agent.yml` and restart the agent: Farranest cannot change that.

## Changing an app's files

An AI agent, or an API key with the `admin` permission, can change an app's compose file, its `.env` or its configuration files, for example to raise a memory limit that is too low. This is **off by default**. You turn it on for each machine, in the machine itself, with `allow.edit: true` and the folders of your apps in `compose.roots`: Farranest cannot turn it on. The agent needs Docker for it, so on that machine it is equivalent to root.

- **What it does without asking**: limits of memory, CPU and processes, the restart policy, and the times of the healthcheck, in the compose file of the app the conversation is about, [within some ranges](../ai-assistant/#what-an-agent-changes-in-a-compose-file-by-itself). Farranest compares what Docker Compose understands before and after, so another change hidden in an anchor or in a second file is found.
- **What waits for you**: everything else, with the settings and the lines that change on the card, and the services that restart. That includes ports, networks, volumes, images, users, commands, environment variables, any setting Farranest does not know, and every `.env` or file of the app itself. When nobody is there, any change waits. If it is too long for a notice on your phone, the notice has no button to approve and takes you to Farranest, which shows it whole. If the app's files change before you answer, the change is not made and has to be asked for again.
- **What it refuses**: a change that has Docker Compose read a file outside `compose.roots`, an address, or a path with a variable; and one that also reaches another app of the same file, which has to be asked for from that app. A project that already includes something from git or a registry cannot be changed from Farranest.
- **Secrets**: the AI sees them as `‹hidden›`, and a change that touches, moves or copies one is refused. So is one that writes a new password: you have to do that yourself.
- **If it goes wrong**: the previous file is kept for 30 days. If the container does not stay up, or its healthcheck or monitors fail, the file goes back and the app is brought up with it again. If that is not possible, you get a notice. You can also undo a change from *Activity* or from the chat. If someone changed the file later, Farranest leaves it alone.
- **Files in git**: when the file is in a repository Farranest knows, it opens a pull request instead. The pull request makes the change you approved, in the same place of the file. If that part of the file, or what surrounds it, is not the same in git as on the machine, no pull request is opened and Farranest tells you.

## Commands you approve

When no other tool can do what is needed, the assistant can propose a command for one of your Linux machines. So can the [watchdog](../ai-watchdog/#what-the-watchdog-can-do) and the [house review](../ai-house-review/) when nobody is there: the command then waits for you. It never runs without you, not even a command that only reads. It is **off by default**: you turn it on for each machine, [on the machine itself](../add-machines/#running-commands-you-approve), and Farranest cannot turn it on. **An approved command runs as root.**

- **What the card shows**: the whole command, the user that runs it, the machine and what is [marked as hands off](../ai-agents/#hands-off) there, since a command can touch anything. Of the machine you see its name in Farranest, the hostname it reports itself and the beginning of its fingerprint, which nobody can change by giving it another name. What the assistant says the command is for appears apart, in 500 characters at most, because Farranest cannot check it. Characters that cannot be seen that change the direction of the text or that look like a sign of the shell are written out, as `⟨U+202E⟩`, with a warning. Read the command, not the explanation.
- **What you approve**: that exact text, on that machine, once. In the chat the card is valid for 15 minutes. A command proposed when nobody was there waits for as long as its problem lasts, and has 15 minutes to run from when you approve it. Farranest keeps a SHA-256 of the machine and the text, and the agent on the machine checks it again. It refuses a command that was changed, meant for another machine, expired or already used. If the machine gets another name or hostname, or a hands off mark there changes, after the card appeared, nothing runs and you need a new card.
- **When nobody was there**: the notice says on which machine, without the command, and its link takes you to the card in Farranest, where you sign in. Neither the notice nor the link approves anything. When you open the card and when you approve it, Farranest looks at the problem again. If it is gone, it tells you and nothing runs. There is one command per incident or finding. If the machine stopped allowing commands, is running another one, or Farranest is in read-only mode, nothing runs and the proposal goes on waiting, with the command still in view. Farranest accepts your approval only from the card with the whole command: from a page that does not show it, nothing runs.
- **Who approves**: an administrator with a session, in the chat or on the card of a command that waits. The autopilot does not, even with everything on *automatic*, and neither does an API key, an AI agent or the MCP server. An API key and the MCP server cannot propose a command either.
- **How it runs**: with `/bin/sh`, for 5 minutes at most, one at a time on each machine. While it runs, the card has a **Stop** button. In the chat, the **Stop** button next to the text box stops the answer and its command. When its time ends or you stop it, everything it started stops too, except what it asked systemd, cron or Docker to run. On a machine without systemd, where the agent runs as root in a container, a process that leaves its group with `setsid` also goes on, even past the 5 minutes. Farranest keeps the start and the end of a long output, 64 KiB in all.
- **What comes back**: the agent hides the secrets it recognises in the output before sending it, and the AI gets it marked as data. The AI provider you chose receives that output. You see the same text on the card, with the exit code.
- **Secrets**: a command that seems to carry a password or a token is refused, since it would stay in the conversation and the audit log. So is one that runs `chpasswd`, or `passwd` with an input that is not the terminal, unless it plainly takes the password from a file or a variable, as in `cat /root/users | chpasswd`. The same goes for a password written as an argument, as in `htpasswd -b`, `useradd -p` or `openssl passwd`, or sent with `echo` or `printf` to a program that reads it, as in `docker login --password-stdin` or `sudo -S`. Take those from a file or a variable too. Farranest refuses the ones it is not sure about. Farranest does not recognise every secret, so never write one in a command: while it runs, the other users of that machine can also read it in the list of processes.
- **What is recorded**: who asked for it, who approved it, the command, and the code it ended with, in the audit log. The output stays only in the conversation. Of a command proposed when nobody was there, only its code is kept: the output is shown to whoever follows it on the card, stays in memory until Farranest restarts or 20 more commands have run, and is not in the database or in any notice. The incident keeps who approved the command, its text and how it ended. Only an administrator sees the text there. When an administrator asks the assistant about that incident, the AI provider also receives the text, so that the assistant knows what was already tried. An API key and the AI agents do not receive it. The *Activity* of the agents does not show the command.
- **There is no undo.** If the connection with the machine is lost halfway, the command goes on until it ends or its time runs out, and Farranest says that it does not know how it went. It is never sent again.

The agent's checks protect you from a mistaken or misled AI. They do not protect that machine from someone who has taken control of Farranest itself. That is why only the machine can allow it.

## Network checks from a machine

A one-off network check from a machine needs the `admin` permission and `checks.enabled` on that machine. It never follows a redirect. In the chat, a check of a private IPv4 address or of the machine itself runs without asking: a port, a ping, or the front page of a web address. Any other shows you a card first, because an address outside could carry away what the AI has read, and opening a path such as `/reboot` does something on some devices.

## Known and accepted risks

- Whoever reads the public status page learns when the services you chose fail and when you plan maintenance. Farranest cannot tell whether a public name you wrote gives something away.
- Plain HTTP (`FARRANEST_COOKIE_SECURE=false`) sends the session cookie in clear text. Use it only to try Farranest on a LAN.
- The demo mode has a publicly known password and API key. Never expose it.
- If people sign in through your reverse proxy, signing out there does not cut a page that was already open: it keeps receiving that person's chat until it is closed or reloaded.
- Push check URLs carry their token. Treat them as passwords.
- The ntfy buttons on an API key's request approve without a login. Use a private topic with a token.
- Anyone in the `farranest-agent` group on the hub's host can present itself as "this host" over the local socket. Keep the group empty.
- `--tasks` lets Farranest run scripts as root on that machine. Enable it only where you want that.
- `allow.commands` lets Farranest run as root the commands that you approve. Whoever controls Farranest could run others. It is off by default.
- `checks.enabled` in a machine's `agent.yml` (`--checks`) lets Farranest send HTTP, TCP, ping and DNS checks from that machine. Whoever controls Farranest could use it to find out what listens on its loopback and networks, and to send requests to it. It is off by default.
- The agent records which processes and containers on its machine connect to public internet addresses (address, port, protocol and owner, never content), so you can see what talks to the outside. The hub keeps this for 7 days and sends it nowhere.
- The native agent has `CAP_SYS_PTRACE` and `CAP_DAC_READ_SEARCH` to see which process listens on each port; the `ptrace` call itself is blocked by a system call filter. Together they let the agent read any file on its machine, so anyone who took over its process could too. The unit hides `/etc/shadow`, SSH keys and home folders only from a read by their usual path. Remove both capabilities from the unit if you prefer to lose that link.
- `--smart` also gives the agent `CAP_SYS_ADMIN`, `CAP_SYS_RAWIO` and the raw disks. Anyone who took over its process would be practically root on that machine. Enable it only where disk health is worth that.
- Claude Code runs as Farranest's user in the same container with your token in its environment, restricted by its flags and killed when the answer ends. Do not use a personal token to serve other people.

The complete model, with each measure listed per feature, is in [`docs/threat-model.md`](https://github.com/Farravid/farranest/blob/main/docs/threat-model.md) in the repository.

## Report a vulnerability

Please do not open a public issue. Use GitHub's **private vulnerability reporting**: on the repository, open *Security → Report a vulnerability*. See [`SECURITY.md`](https://github.com/Farravid/farranest/blob/main/SECURITY.md).
