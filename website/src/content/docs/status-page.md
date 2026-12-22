---
title: Public status page
description: A read-only page that tells your family or friends whether something is down, without an account. Off by default, on its own port.
---

The status page answers one question for people who have no Farranest account: is it broken, or is it just me? It shows the services you choose, under names they understand, and nothing else.

It is off by default. When it is on, it has its own port, separate from the panel's.

## Turn it on

1. Open *Settings → Status page*.
2. Under *Monitors on the page*, choose the monitors to show.
3. Under *What visitors read*, write the public name of each one, such as "Photos" instead of `immich_server`. Give several the same group to show them together, and use the arrows to change the order.
4. Turn on *Publish the page* and save.

The page opens on the address in `FARRANEST_STATUS_ADDR`: `127.0.0.1:8081`, or port `8081` inside the container with the Docker image. The same settings page says whether the port is open and, if it is not, why. Only an administrator with a session can change these settings; an API key cannot.

## What it shows

- The overall state, computed from the chosen monitors only. It reads "Everything is working" only when every one of them is; with one stopped, switched off, paused or without recent data, it says so instead.
- Each service with its state now, one bar for each of the last 30 days, and its availability in that time. Bars differ in height as well as color.
- Problems that are open, and up to 20 that ended in the last 30 days, with their times.
- Maintenance in progress, or planned for the next 14 days, for the chosen monitors.

A day is marked when Farranest confirmed a problem on it. One failed check that never became an incident does not count, although it does lower the percentage a little. "Some downtime on 1 day" means that there was an outage on that day, however short; the list of incidents has how long each one lasted.

A service reads "No data" when Farranest has not been able to tell how it is for a while: more than two of its check intervals and ten minutes. That happens when its checks end without a result, for example because Farranest has lost its network.

The page is in English or Spanish, following the visitor's browser, with a link to switch. It follows the browser's light or dark theme, uses the *Time zone* in *Settings → Alerts* (or the server's own, its `TZ`, while that setting is `Etc/UTC`), and refreshes by itself every minute. It can be up to 20 seconds behind the panel; saving its settings updates it at once.

## What it never shows

The name of a monitor in Farranest, its address, port or type, the text of an error, the name or reason of a maintenance window, and anything about the monitors you did not choose, including how many there are.

What you write is public: page title, public names and groups appear as you type them. When you choose a monitor, Farranest suggests its own name, and leaves the field empty if that name looks like an address. Read the names before you save.

If you delete or archive a monitor, it leaves the page. A new monitor never appears until you choose it.

## Let people reach it

The example `docker-compose.yml` does not publish the port. Which change you need depends on where your proxy runs:

- **The proxy runs in Docker**, on a network it shares with the `farranest` service: change nothing. It reaches the page at `farranest:8081`.
- **The proxy runs on the host**: publish the port for the host only.

  ```yaml
      ports:
        - "127.0.0.1:8080:8080"
        - "127.0.0.1:8081:8081"
  ```

- **No proxy, only on your LAN**: publish it with your server's address, for example `"192.0.2.10:8081:8081"`, and open `http://192.0.2.10:8081`.

:::danger[Publish 8081, never 8080]
Port `8081` has only this page. Port `8080` is the panel, which can restart containers and run scripts as root: keep it on your LAN or VPN, as [Security](../security/) explains. If you open the status page to the internet, check that the public route points to `8081`.
:::

:::danger[Opening your proxy to the internet opens every site on it]
If the same proxy also serves the panel, forwarding port 443 for the status page makes the panel reachable too. Its hostname does not protect it: anyone can send your IP a request with the panel's name in the `Host` header, even if that name is not in public DNS. Before you forward the port, give the panel a separate entry point that is not forwarded, or a route that only answers private addresses. The examples below show how.
:::

A separate entry point is the safer of the two. A rule on private addresses depends on the proxy seeing each visitor's real address, and it lets everyone in when it does not: behind a tunnel such as `cloudflared`, behind another proxy, with rootless Docker, or with IPv6 visitors when the proxy's Docker network has only IPv4.

Whichever you use, test it from outside your network, for example with your phone's mobile data. Replace the address with your public one; the answer must not be the panel:

```sh
curl -ki --connect-to ::203.0.113.10:443 https://farranest.example.com/
```

Give the page a hostname of its own, different from the panel's. Browsers send cookies to every port of the same hostname, so sharing one would send the panel's session cookie to the public route too.

### Caddy

```
status.example.com {
    reverse_proxy farranest:8081
}
```

If Caddy runs on the host, use `reverse_proxy 127.0.0.1:8081`.

Keep the panel off the forwarded port by giving it one of its own. Publish `8443` in Caddy's container, do not forward it in your router, and open the panel at `https://farranest.example.com:8443`:

```
farranest.example.com:8443 {
    reverse_proxy farranest:8080
}
```

Or leave it on 443 and answer private addresses only:

```
farranest.example.com {
    @outside not remote_ip private_ranges
    route {
        abort @outside
        reverse_proxy farranest:8080
    }
}
```

Put everything else the site does inside `route`, after `abort`. Caddy runs `handle` blocks before `abort` wherever you write them, and only inside `route` does it follow the written order. Earlier versions of this page had `abort @outside` without `route`. That works in a site with only a `reverse_proxy`, but not in one with `handle` blocks: they answer visitors from outside before `abort` runs. The [sign-in service](../install/#caddy-with-a-sign-in-service) example has such blocks.

If you use Tailscale, whose addresses are not in `private_ranges`, add `100.64.0.0/10` after it.

### Traefik

Add a second router and service to the labels of the `farranest` service. With two services, each router has to name its own:

```yaml
    labels:
      traefik.enable: "true"
      traefik.http.routers.farranest.rule: Host(`farranest.example.com`)
      traefik.http.routers.farranest.entrypoints: lan
      traefik.http.routers.farranest.tls: "true"
      traefik.http.routers.farranest.service: farranest
      traefik.http.services.farranest.loadbalancer.server.port: "8080"
      traefik.http.routers.farranest-status.rule: Host(`status.example.com`)
      traefik.http.routers.farranest-status.entrypoints: websecure
      traefik.http.routers.farranest-status.tls: "true"
      traefik.http.routers.farranest-status.service: farranest-status
      traefik.http.services.farranest-status.loadbalancer.server.port: "8081"
```

Here `websecure` is the entry point your router forwards, and `lan` is one it does not. Add `lan` to Traefik's static configuration, for example `--entrypoints.lan.address=:8443`, publish that port, and open the panel at `https://farranest.example.com:8443`. Always set `entrypoints` on the panel's router: without it, Traefik serves the router on every default entry point, the public one included.

To keep the panel on `websecure`, let its router answer private addresses only:

```yaml
      traefik.http.routers.farranest.entrypoints: websecure
      traefik.http.routers.farranest.middlewares: farranest-lan
      traefik.http.middlewares.farranest-lan.ipallowlist.sourcerange: 10.0.0.0/8,172.16.0.0/12,192.168.0.0/16
```

Add `100.64.0.0/10` for Tailscale, or your IPv6 prefix, if you reach the panel through them.

With the [sign-in service](../install/#traefik-with-a-sign-in-service) example, the panel has a second router, `farranest-machines`, which needs the same restriction. Use the `lan` entry point for both, or put `farranest-lan` first in both:

```yaml
      traefik.http.routers.farranest.middlewares: farranest-lan,authelia@file,farranest-secret@file
      traefik.http.routers.farranest-machines.middlewares: farranest-lan,farranest-no-user@file
```

### Nginx Proxy Manager

Create a proxy host for `status.example.com` with the scheme `http`, forward host `farranest` (or `127.0.0.1`) and port `8081`, and request a certificate. It needs neither *Websockets Support* nor anything in *Advanced*.

Nginx Proxy Manager serves every proxy host on the same ports, so the panel needs a restriction. Under *Access Lists*, create a list with no users, and in its access rules allow `10.0.0.0/8`, `172.16.0.0/12` and `192.168.0.0/16` (and `100.64.0.0/10` for Tailscale); everything else is denied. Then choose that list in the panel's proxy host. The status page's proxy host stays *Publicly Accessible*. The list does not cover `location` blocks written in *Advanced*, so the panel's proxy host must not have any that send requests to Farranest: use *Custom locations*, as in [the installation page](../install/#nginx-proxy-manager-with-a-sign-in-service).

To keep them fully apart, leave the panel out of this Nginx Proxy Manager and open it on your LAN or VPN another way.

## How it stays apart from the panel

The port has its own server, which knows this page, its style sheet, two fonts and an icon. It has no sign-in, sets no cookies, and answers 404 to the panel's API. It accepts only `GET` and `HEAD`, without a body, with short time limits and at most 100 connections at once. There is no limit per visitor, because behind a proxy all of them come from the same address: someone who keeps opening connections can make the page unreachable for others, though never the panel. If that matters to you, limit connections per address in your proxy. The page has no scripts, and its content security policy forbids them.

Farranest prepares the page once every 20 seconds at most for each language, however many people open it. If the page cannot be prepared, visitors read that the status is not available, without the reason; the reason is in Farranest's log.

The page is served by Farranest itself, so when Farranest or its server is down the page is down too. It asks search engines not to index it, which is not a way to keep it private: anyone with the address can read it. To limit who sees it, leave it on your LAN or VPN, or ask for a password in your proxy.
