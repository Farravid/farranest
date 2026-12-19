---
title: Monitors
description: The check types Farranest runs, and how domain expiry is watched.
---

A monitor checks one thing on a schedule. Create one in *Monitors → New monitor*. A failure is confirmed with retries before it opens an incident and sends a notice, and the incident closes with a recovery notice when the check passes again.

## Types

| Type | What it checks |
|---|---|
| HTTP | The address answers with an expected status code. It can also look for a keyword, read a value from a JSON answer, and warn before the certificate expires. Login pages of common auth proxies count as a failure unless you say the login page is the expected answer. |
| TCP | A port accepts connections. |
| Ping | The host answers ICMP echo. |
| DNS | A name resolves, optionally to an expected value and through a DNS server you choose. |
| Container | A Docker container is running and healthy. |
| Certificate | Days left on a server's TLS certificate. |
| Domain expiry | Days left on a domain's registration. |
| Push signal | A job calls Farranest on time. See [Watch a cron job or a backup](../configuration/#watch-a-cron-job-or-a-backup). |

## Domain expiry

A domain expiry monitor asks the domain's registry when the registration ends. Write the domain name, such as `example.com`. A hostname or an address also works: `https://photos.example.com/` is read as `example.com`, the name the registry knows. Shared hosting names are read the same way: `files.s3.amazonaws.com` is read as `amazonaws.com`. IP addresses are not accepted.

The registry is asked over RDAP, the protocol that replaces WHOIS. Farranest finds the registry's RDAP server in IANA's list (`https://data.iana.org/rdap/dns.json`), keeps that list for a day and reads the `expiration` event of the registry's answer.

- **Notices.** The monitor turns degraded, with one notice, when the domain enters the warning window: 30 days before expiry by default, adjustable from 1 to 365 days. A second notice goes out 7 days before expiry; with a window of 7 days or less, that first notice is the only one. If the domain expires, the monitor is down. When the domain is renewed, a recovery notice says so.
- **How often.** Each registry is asked about a domain at most every 12 hours, whatever the monitor's interval. New domain monitors check every 12 hours. If the registry cannot be reached or limits the requests, Farranest asks again an hour later. Registry redirects are followed only over HTTPS and never to an address in your network.
- **Unknown, not down.** Some registries have no RDAP service yet, and some do not publish the expiry date. Farranest does not fall back to WHOIS. The monitor then stays unknown, with the reason on its page, and sends no notice. A registry that answers that the domain does not exist makes the monitor down, after asking it again the monitor's number of retries, so a passing error does not become a false notice.
- **Outgoing connections.** These requests leave your network, so they are listed on *Settings → Outgoing connections*, go through the outgoing proxy if one is set, and stop while air-gapped mode is on (the monitor is unknown in the meantime).

Domain expiry is about the registration, not the certificate. To watch a certificate, use an HTTP or Certificate monitor.
