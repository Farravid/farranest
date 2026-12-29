---
title: Users and sign-in
description: Add users, sign in with OIDC or with the sign-in service of your reverse proxy.
---

## Single sign-on

*Settings → Users & sign-in* lists the users, adds and deletes them, and accepts OIDC (Authentik, Authelia, Keycloak, Pocket ID and others; the redirect URI is `https://<your-farranest>/api/v1/auth/oidc/callback`) or a trusted header such as `Remote-User`, accepted only from the exact IP of your proxy. With OIDC on, the page shows the redirect URI to copy into your provider.

Accounts that sign in through OIDC or the header have no password in Farranest, and they cannot set one: removing someone from your provider removes their access. Add each person's account here before they first sign in, with their username in your provider, the role you want and the password left empty.

With OIDC, an identity without an account is refused, and the sign-in page tells the person to ask an administrator for one; Farranest's log has the exact username to add. Turn on *Create accounts on first sign-in* if you prefer that anyone your provider lets into its Farranest app gets a viewer account. That was the only behavior before this setting existed, so it stays on in an install that updates, and the page shows a warning while it is on. Accounts that already signed in once keep working either way. The trusted header always creates the account, as a viewer.

With OIDC the username is the provider's `preferred_username`, or its subject ID if it sends none; Farranest does not use the email address. A username longer than 64 bytes, with control or invisible characters, with a comma, ending in `)`, equal to `system`, or starting with `key:` or `agent:` is refused for a new account, local ones too. An account that already has such a name keeps signing in, and Farranest names it in a warning at start. Make sure your provider does not let people pick or change their own `preferred_username`, and limit which of its users may open Farranest, because the first identity to sign in with the username of an account you prepared gets that account. Upper and lower case count as the same name, and accounts created by the trusted header can be claimed this way too.

The header never signs in an account that has a password, such as the admin you created during setup. If your proxy runs on the same host as Farranest, its IP is `127.0.0.1` or the Docker network gateway, and any program on that host can send the header from there too; the page warns about it. Set a proxy secret to close that.

## Proxy secret

With a proxy secret, the header only signs in requests that also carry the secret in `X-Farranest-Proxy-Secret`, so being able to connect from the proxy's IP is no longer enough. It is optional, and *Settings → Users & sign-in* warns while the header is on without one.

1. Generate it: `openssl rand -hex 32`. Farranest asks for at least 32 characters, without spaces.
2. Make the proxy send it on every request to Farranest, as below, and reload the proxy. Until you do step 3, Farranest ignores it.
3. Paste it in *Proxy secret* and save. From then on, requests without it are not signed in by the header. Pages already open keep receiving live events until they reconnect. If you signed in through the header yourself, Farranest refuses a secret that your proxy is not sending yet, so to change an existing secret sign in with a password, or remove the old one first. If you get it wrong, sign in with an account that has a password, such as the admin you created during setup; Farranest's log says when the proxy's secret is missing or wrong.

The secret is as good as a password to every account that signs in through the header: keep the proxy's configuration readable only by its administrator. Farranest stores it encrypted and never shows it again.

The examples below use Authelia as the sign-in service, at `authelia:9091`, and `Remote-User` as the header. With another service, change its address and the header's name. They have two parts:

- Agents and push monitors cannot sign in to Authelia, so `/api/v1/agent/` and `/api/v1/push/` skip it. Those requests go without the user header and without the secret. Farranest checks them with the agent's key or the monitor's token.
- Everything else goes through Authelia first, and the proxy replaces any user header or secret that the visitor sends.

API keys and the approval buttons in ntfy do not pass Authelia either, so they stop working through this address.

## Caddy with a sign-in service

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

## Traefik with a sign-in service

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

## Nginx Proxy Manager with a sign-in service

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
