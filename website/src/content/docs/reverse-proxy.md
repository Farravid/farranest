---
title: Reverse proxy
description: Serve Farranest over HTTPS with Caddy, Traefik or Nginx Proxy Manager, and let it read the routes of your proxy.
---

Serve Farranest only on your LAN or VPN. If your proxy also publishes sites to the internet, give Farranest a route that only answers private addresses, or a separate entry point that is not port-forwarded. The [status page guide](../status-page/#let-people-reach-it) has an example of each for Caddy, Traefik and Nginx Proxy Manager.

Whatever proxy you use, these things apply:

- Set `FARRANEST_TRUSTED_PROXIES` to the proxy's IP, so Farranest sees the real client address for rate limiting, the session list and the audit log. Give the proxy a fixed address in its Docker network rather than trusting the whole network: every address you trust can set `X-Forwarded-For`, so any container in a trusted network could pose as another client. Farranest warns at start when a trusted entry is a network rather than a single IP.
- Set *Farranest address* in *Settings → Alerts*, under *This server*, to the proxy's `https://` address. Alert links, OIDC and the agent install command use it.
- The live event stream is Server-Sent Events. Turn off response buffering for `/api/v1/events` if your proxy buffers. When a page has been without the stream for ten seconds, a notice at the top says that there is no connection and how old the data on screen is.
- Agents on other machines connect over a WebSocket at `/api/v1/agent/ws`. Caddy and Traefik pass WebSockets through without extra settings.
- If the proxy asks for a sign-in (Authelia, Authentik, basic auth, Cloudflare Access) or only lets some addresses in, deal with `/api/v1/agent/`. An agent has no browser to sign in with, so take that path out of the sign-in. Farranest serves it without a login anyway: the channel checks keys and tokens itself. If the limit on addresses is what keeps Farranest off the internet, keep it and add the addresses of your machines. The install script, the agent download and the channel are all under that path, so a `403` while installing an agent, or in its log when it connects, comes from the proxy.

## Certificates from your own CA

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

## Caddy

```
farranest.example.com {
    reverse_proxy farranest:8080
}
```

If Caddy runs on the host rather than in Docker's network, use `reverse_proxy 127.0.0.1:8080`.

## Traefik

With the Docker provider, add labels to the `farranest` service and join Traefik's network:

```yaml
    labels:
      traefik.enable: "true"
      traefik.http.routers.farranest.rule: Host(`farranest.example.com`)
      traefik.http.routers.farranest.entrypoints: websecure
      traefik.http.routers.farranest.tls: "true"
      traefik.http.services.farranest.loadbalancer.server.port: "8080"
```

## Nginx Proxy Manager

Create a proxy host with the scheme `http`, forward host `farranest` (or `127.0.0.1`) and port `8080`, enable *Websockets Support*, and request a certificate. Live events need nothing else: Farranest tells nginx not to buffer them.

:::caution[Remove the old events block]
Earlier versions of these instructions asked for a `location /api/v1/events` block in *Advanced*. Delete it if you have it. Nginx Proxy Manager does not apply the proxy host's access list to locations written there, so that path skips the list. Farranest still asks for a session or an API key on it. If you sign in through a trusted header, use the [example for the sign-in service](../sign-in/#nginx-proxy-manager-with-a-sign-in-service) too.
:::

## The public status page

The [public status page](../status-page/) is off by default and listens on its own port, `8081`. Its page has the route for each of these proxies. If you open it to the internet, send the public route to `8081` and keep `8080` private.

## Let Farranest read your proxy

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

### Say how an app signs you in

There are two ways, and neither changes what opens or how the service is monitored:

- **On the container**, the `farranest.login` label: the name of the sign-in service, such as `"Authelia"`, or `"none"` for no padlock. Put it on the container the card is about, or on a helper of the same compose project that publishes no port and has no address of its own. Farranest reads it again every 30 seconds, so adding, changing or removing it is enough, also when the service is already on Overview.
- **On the card**, *Edit* → *Sign-in*: *With a sign-in service* and its name, *None*, or *Automatic* to go by the label and the proxy.

The card wins over the label, and the label over the proxy. There is one exception: when the proxy already asks for a sign-in, a label with a name changes nothing, because the proxy asks first.
