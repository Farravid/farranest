---
title: Monitors
description: The check types Farranest runs, and how domain expiry is watched.
---

A monitor checks one thing on a schedule. Create one in *Monitors → New monitor*. A failure is confirmed with retries before it opens an incident and sends a notice, and the incident closes with a recovery notice when the check passes again.

Monitors can also come from a YAML file kept in git: see [Configuration as code](../configuration-as-code/). Those are marked **From file** and are changed in the file.

*Group* sets the heading a monitor appears under in the list. Without one, it goes under its service or container app.

## Types

| Type | What it checks |
|---|---|
| HTTP | The address answers with an expected status code. The request can carry its own method, headers, body and authentication. It can also look for a keyword, read a value from a JSON answer, and warn before the certificate expires. Login pages of common auth proxies count as a failure unless you say the login page is the expected answer. |
| TCP | A port accepts connections. |
| Ping | The host answers ICMP echo. |
| DNS | A name resolves, optionally to an expected value and through a DNS server you choose. |
| Container | A Docker container is running and healthy. |
| Certificate | Days left on a server's TLS certificate. |
| Domain expiry | Days left on a domain's registration. |
| Push signal | A job calls Farranest on time. See [Watch a cron job or a backup](../configuration/#watch-a-cron-job-or-a-backup). |

### Monitors Farranest creates

Some monitors come from what an agent, Docker or Proxmox reports. Farranest creates them, and *New monitor* does not offer them:

| Monitor | What it checks |
|---|---|
| Machine | The machine's agent is connected. |
| Threshold | A reading, such as CPU or disk, is over its limit. See [Thresholds](../configuration/#thresholds). |
| Disk (SMART) | What the disk says about its own health. The agent needs [`--smart`](../add-machines/). |
| systemd units | No unit of the machine has failed. |
| Backup or system update | The last run went well and the next one is not late. See [Backups](../backups/). |
| Proxmox | The Proxmox VE API answers, and the guests and storage you watch are well. See [Proxmox](../proxmox/). |
| Docker proxy permissions | The Docker socket proxies allow only what Farranest needs. |

### When Farranest loses its network

If the router is off or the server loses its network, many monitors fail at once. Farranest then sends one notice, "Farranest has lost its network", and does not count those failures. To tell, it pings the router:

- **With [the agent](../install-with-agent/) on the server that runs Farranest**, the agent says which router that server uses. There is nothing to set up, as long as the router answers pings.
- **Without that agent**, Farranest in Docker sees only Docker's own gateway, which answers even with the router off. Set a target yourself.

To set a target, write an address that always answers while the network works, such as your router's DNS (`192.0.2.1:53`), in *Settings → Alerts → Own-network check target*. Do it too if your router ignores pings. The target replaces the ping: when Farranest cannot connect to it, it takes the problem as its own.

## HTTP requests

By default an HTTP monitor sends a plain `GET`. In the monitor's *Request* section you can change:

- **Method**: GET, HEAD, POST, PUT, PATCH, DELETE or OPTIONS. Redirects are followed as browsers do (a `POST` answered with 301 or 302 continues as `GET`).
- **Headers**: any name and value, each name once (names are not case sensitive). A header named `Host` sets the virtual host to ask for, which is useful to check one site behind a reverse proxy by its IP address.
- **Body**: up to 64 KB, for methods other than GET and HEAD. GET and HEAD never send one, and switching to them clears it. A body that is valid JSON goes with `Content-Type: application/json` unless you add your own `Content-Type` header.
- **Authentication**: basic (user and password) or a bearer token.

The password, the token and the headers you mark as **secret** (API keys, cookies) are stored encrypted with `FARRANEST_SECRET_KEY`, like every other secret Farranest keeps. They are never sent back to the browser, the API or the MCP server, and they do not appear in logs, heartbeats or notices. When you edit the monitor, leave a secret blank to keep the saved value. If you change the address to another server (another scheme, host or port), or add, remove or change the `Host` header, Farranest asks you to type the secrets again instead of sending the saved ones to the new service. When a check is redirected to another scheme, host or port, the password, the token and the secret headers are not sent there.

A user and password written in the address (`https://user:password@host/`) are moved to basic authentication when you save, so the password is stored encrypted and the address shown keeps no credentials. Monitors saved that way by an earlier version are moved at the next start.

If `FARRANEST_SECRET_KEY` changes without the old key in `FARRANEST_SECRET_KEY_PREVIOUS`, Farranest does not start (see [Configuration](../configuration/#changing-the-secret-key)). If a saved secret still can't be read, the monitor shows unknown, with that reason, until you enter it again.

## Check from another machine

Farranest makes the checks itself by default. An HTTP, TCP, Ping or DNS monitor can instead be checked from a machine with [the agent](../add-machines/): choose it in *Check from*. Use it for what Farranest cannot reach, such as a port that listens only on `127.0.0.1`, a separate network or a machine in another house. The address is then the one that machine would use, so `http://127.0.0.1:8080` is its own port 8080.

The machine has to allow it. Set `checks.enabled: true` in its `/etc/farranest/agent.yml` and restart the agent, or install the agent with `--checks`. It is off by default because whoever controls Farranest could use it to send requests of their choice to that machine's loopback and networks. *Check from* lists the machines that can check and says what is missing on the others: the permission, a newer agent or the connection.

- **The rest stays the same.** Farranest still decides when to check, retries, confirms and opens incidents. The agent makes one check at a time for each monitor and sends back whether it passed, the time it took, a short message and the certificate's expiry date, never the response.
- **Not being able to check is not an outage.** If the machine is off, its agent is disconnected or old, the permission is removed or no answer arrives in time, the monitor opens no incident and keeps its last state. Its page says what is wrong. The machine has its own monitor, which warns you when it goes down.
- **Passwords and headers travel to that machine** over the encrypted connection of its agent, which uses them for the check and does not store or log them. If you change *Check from*, Farranest asks you to type the saved secrets again.
- **Deleting or rejecting the machine pauses its monitors**, with the reason on their page. They are not deleted and Farranest does not check them from somewhere else, because the same address there may be another service. Choose another machine, or Farranest, to resume them.
- **Ping** uses unprivileged ICMP sockets, as Farranest does. If the machine's `net.ipv4.ping_group_range` leaves the agent's group out, the monitor says that it cannot ping.
- **The agent's Docker proxies are out of reach**, and so are Farranest's own, because their answers carry the passwords in your containers' environment. The port of a proxy on the machine is refused on all of its addresses.
- **Going back to an older Farranest** that does not have this option makes it ignore *Check from*: it checks the address from itself, with the saved passwords and headers. Pause those monitors first.

## Monitors that depend on another

*Depends on* names what a monitor needs to work, such as the machine or the router in front of it. While that is down, the monitor's own failure is recorded without a notice.

When it comes back, Farranest checks again the monitors that were failing and gives them about two minutes to start. Those that work by then send nothing. Those that still fail arrive together in one notice. If a check cannot tell, or a maintenance window opens in the meantime, the notice waits until a check fails again. A monitor that depends on something else that is still down stays silent until that comes back too.

## Domain expiry

A domain expiry monitor asks the domain's registry when the registration ends. Write the domain name, such as `example.com`. A hostname or an address also works: `https://photos.example.com/` is read as `example.com`, the name the registry knows. Shared hosting names are read the same way: `files.s3.amazonaws.com` is read as `amazonaws.com`. IP addresses are not accepted.

The registry is asked over RDAP, the protocol that replaces WHOIS. Farranest finds the registry's RDAP server in IANA's list (`https://data.iana.org/rdap/dns.json`), keeps that list for a day and reads the `expiration` event of the registry's answer.

- **Notices.** The monitor turns degraded, with one notice, when the domain enters the warning window: 30 days before expiry by default, adjustable from 1 to 365 days. A second notice goes out 7 days before expiry; with a window of 7 days or less, that first notice is the only one. If the domain expires, the monitor is down. When the domain is renewed, a recovery notice says so.
- **How often.** Each registry is asked about a domain at most every 12 hours, whatever the monitor's interval. New domain monitors check every 12 hours. If the registry cannot be reached or limits the requests, Farranest asks again an hour later. Registry redirects are followed only over HTTPS and never to an address in your network.
- **Unknown, not down.** Some registries have no RDAP service yet, and some do not publish the expiry date. Farranest does not fall back to WHOIS. The monitor then stays unknown, with the reason on its page, and sends no notice. A registry that answers that the domain does not exist makes the monitor down, after asking it again the monitor's number of retries, so a passing error does not become a false notice.
- **Outgoing connections.** These requests leave your network, so they are listed on *Settings → Outgoing connections*, go through the outgoing proxy if one is set, and stop while air-gapped mode is on (the monitor is unknown in the meantime).

Domain expiry is about the registration, not the certificate. To watch a certificate, use an HTTP or Certificate monitor.

## Removed, archived and ignored

**Deleting** a monitor deletes its check history. If other monitors depend on it, the confirmation names them and they stop depending on it, so none is left pointing at a monitor that is gone. Undoing the deletion brings back the monitor and those dependencies. Monitors defined in the configuration file keep theirs: the file says what they depend on.

An **archived** monitor stops checking and alerting and keeps its history. The *Archived* filter of *Monitors* lists them, and there you can unarchive or delete them. Archived services are under *Show archived*, at the end of the services on Overview.

When you remove something Farranest had added on its own (with **Remove** where Overview tells what it added, or a threshold you delete from its machine), Farranest remembers it and does not add it again. The notice that confirms **Remove** for a service or a container has a *See ignored* button that takes you to the list. *Show ignored*, next to the archived services, lists what it is ignoring. **Stop ignoring** lets Farranest add it again: a container or a threshold comes back with the machine's next report, and a service with the search that starts at that moment, if it is still there. The history of the removed monitor does not come back. Only an administrator can stop ignoring something, and it can be undone.

A threshold that Farranest named says its machine and limit, and the name follows them when you change them. One you named keeps your name.

When you mark a machine that is not responding as on now and then, its alert ends without a “Responding again” notice.

You can also ask [the assistant](../ai-assistant/): "why does grafana have no monitor?" finds it in either place.
