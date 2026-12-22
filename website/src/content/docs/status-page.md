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

- The overall state, computed from the chosen monitors only.
- Each service with its state now, one bar for each of the last 30 days, and its availability in that time. Bars differ in height as well as color.
- Problems that are open, and up to 20 that ended in the last 30 days, with their times.
- Maintenance in progress, or planned for the next 14 days, for the chosen monitors.

A day is marked when Farranest confirmed a problem on it. One failed check that never became an incident does not count, although it does lower the percentage a little.

The page is in English or Spanish, following the visitor's browser, with a link to switch. It follows the browser's light or dark theme, uses the time zone of your Farranest, and refreshes by itself every minute. It can be up to 20 seconds behind the panel; saving its settings updates it at once.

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

Give the page a hostname of its own, different from the panel's. Browsers send cookies to every port of the same hostname, so sharing one would send the panel's session cookie to the public route too.

### Caddy

```
status.example.com {
    reverse_proxy farranest:8081
}
```

If Caddy runs on the host, use `reverse_proxy 127.0.0.1:8081`.

### Traefik

Add a second router and service to the labels of the `farranest` service. With two services, each router has to name its own:

```yaml
    labels:
      traefik.enable: "true"
      traefik.http.routers.farranest.rule: Host(`farranest.example.com`)
      traefik.http.routers.farranest.service: farranest
      traefik.http.services.farranest.loadbalancer.server.port: "8080"
      traefik.http.routers.farranest-status.rule: Host(`status.example.com`)
      traefik.http.routers.farranest-status.entrypoints: websecure
      traefik.http.routers.farranest-status.tls: "true"
      traefik.http.routers.farranest-status.service: farranest-status
      traefik.http.services.farranest-status.loadbalancer.server.port: "8081"
```

Keep the entry point and TLS labels you already have on the `farranest` router. If one of your entry points is reachable from the internet, only `farranest-status` should use it.

### Nginx Proxy Manager

Create a proxy host for `status.example.com` with the scheme `http`, forward host `farranest` (or `127.0.0.1`) and port `8081`, and request a certificate. It needs neither *Websockets Support* nor anything in *Advanced*.

## How it stays apart from the panel

The port has its own server, which knows this page, its style sheet, two fonts and an icon. It has no sign-in, sets no cookies, and answers 404 to the panel's API. It accepts only `GET` and `HEAD`, without a body, with short time limits and at most 100 connections at once. The page has no scripts, and its content security policy forbids them.

Farranest prepares the page once every 20 seconds at most for each language, however many people open it. If the page cannot be prepared, visitors read that the status is not available, without the reason; the reason is in Farranest's log.

The page is served by Farranest itself, so when Farranest or its server is down the page is down too. It asks search engines not to index it, which is not a way to keep it private: anyone with the address can read it. To limit who sees it, leave it on your LAN or VPN, or ask for a password in your proxy.
