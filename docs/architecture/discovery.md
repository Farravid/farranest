# Discovery and reverse proxies

Code: `internal/discovery`, `internal/proxy`, `internal/hostscan`, `internal/catalog`, `internal/httpapi/h_services.go`.

Providers (`internal/discovery`), one status card each in Settings:

| Provider | How | Privileges |
|---|---|---|
| `docker` | Docker API through the read proxy | none |
| `systemd` | Reads `hostscan.json`, written on the host by `farranest hostscan` (systemd timer, root, reads `/proc` only): `.service` units with listening sockets, excluding Docker's processes. Stale after one hour. Loopback-only ports are ignored. | the host timer; the container gains nothing |
| `caddyfile` | A read-only mounted Caddyfile (default `/host/caddy/Caddyfile`; the directory is mounted because deploys replace the file's inode). `forward_auth` marks the route protected. | none |
| `caddy-labels` | caddy-docker-proxy labels, read from Docker | none |
| `traefik-api` | Traefik's API (`api@internal`) | none |
| `traefik-labels` | `traefik.http.*` labels, read from Docker | none |
| `npm` | Nginx Proxy Manager API with a user and sealed secret | NPM credentials |

File providers turn on by themselves when their file exists; label providers
when some container carries their labels (`proxy.HasLabels`). A person can turn
any off; that decision is remembered as `ignored('provider', kind)`.

Rules worth knowing:

- **Where to check.** A Docker service's card links to the host of
  `general.publicUrl`; its check goes to how the hub reaches it from its own
  container: `host.docker.internal:<port>` if published on all interfaces,
  that address if published on one, and nothing if published only on the
  host's loopback (`noCheck` explains why; the container monitor watches it).
  The `farranest.check` label replaces that target, or removes it (`false`).
- **Web port.** The `farranest.url` or `farranest.port` label; else the first
  published of 80, 443, 8080, 8443, 3000, 8000, 8081, 8888; else the first
  published port that is not known non-HTTP (`discovery.NotHTTPPort`: SSH,
  mail, DNS, MQTT, databases, AMQP, Redis, MinIO's S3 port…). With no web port
  the check is TCP under the container monitor, never HTTP.
- **Protected routes.** Behind forward auth, the public URL only returns the
  login page whether the app is alive or not. Such a service is checked by its
  internal upstream; if the hub cannot reach the upstream, no HTTP monitor is
  created and its container monitor watches it.
- **Routes to an agent machine.** A route whose upstream is the IP of a machine
  with an agent depends on that machine's monitor, so a switched-off machine
  makes its routes `off`, not down.
- **Login mark.** An adapter sets `Route.Protected` when the proxy restricts the
  front page (`/`) of a host and `Route.Login` when `catalog.Login` recognizes
  the sign-in service from its address; a password or an access list never has a
  product. Several blocks, routers or containers can serve one host: each
  adapter says whether an entry takes `/` (`tri`: no, maybe, yes) and
  `pickRoutes` keeps the one that does. It is protected only if no other entry
  that may take `/` is open: when in doubt there is no mark, because a false one
  is worse than none. `Runner.Logins()`
  reads the routes once per request and matches a card's link by host and port
  (`LinkHost`), so `GET /services` answers `login` (`{provider, by}` or null)
  for any card, whatever its source. It is computed, not stored: a login taken
  off the proxy goes away at the next pass. Nothing knows the sign-in service's
  own rules (an Authelia `bypass`), nor what an app asks for itself (OIDC).
  Those are said by hand, and `loginOf` puts them in order: the card
  (`services.login`, `loginSet` in the API), the `farranest.login` label of any
  container of the card (`cardOf`, its own first; a container without a card
  that is an app of its own, `ownApp`, says nothing about its neighbour's), the
  proxy. `none` in the
  first two means no mark. A label that names a service gives way to a proxy
  that asks; `by` says who asks, `proxy` or `app`. It is only information: it
  never touches `Protected` or a check, and a change of `loginSet` alone is
  audited as `service.login`, which `serviceEditedByPerson` does not count and
  whose undo puts back only `loginSet`.
- **A card's own image** (`h_serviceimage.go`) lives in `service_images`, apart
  from `services`: the list reads only its hash, which goes in its address
  (`image`), so the browser keeps it for good. It goes with its service by
  cascade; undoing the deletion brings it back from the audit entry. A change
  is audited as `service.image` and, like `service.login`, does not count as an
  edit of the card. It has no MCP tool.
- **Failed reads.** A proxy that does not answer keeps its last routes, also
  when Docker was down and the label adapters could not look for labels. They
  stay until the proxy is switched off, because the pilot archives the card of
  a route that is gone. After 24 hours without a read (`keepLogins`) their
  logins stop counting, and a proxy read since wins for the hosts both serve.
  The last routes, when each proxy
  was read and the hub's own container are kept in `kv` (`discovery.last`) and
  restored at start.
- **Gone candidates.** `List` leaves out a pending row that no scan has found for
  7 days (`listKeep`). The row stays, and comes back when a scan finds it.
- **Farranest itself.** `findHub` picks one container: the one whose ID starts
  with this process's host name (or, when that is a sidecar, the Farranest in its
  network), else the only one with `farranest.self` and the `farranest` image.
  It is a candidate like any other; the other `farranest.self` containers are
  not. Its link is the proxy route, `farranest.url` or `general.publicUrl`, in
  that order, and follows them until a person edits the card. A route is
  Farranest's when it is `general.publicUrl` (host and port), leads to its
  container, or sends to its published port by an address of this host: one its
  agent reports or Docker publishes on. Without either and without a
  `publicUrl`, only a route named after Farranest counts. Its card shows the
  update of that container only (`ByService`), not one matched by name. It gets no monitor, since a check that stops with what it watches never fails:
  its card is `up` because it is answering the request, with no latency or uptime.
  `LinkProxyRoutes` keeps it to one card (its route, its container and a card
  added by hand with one of its addresses, archived or not). Outside Docker,
  the route of `general.publicUrl` is its card.
- An app has one card whichever is seen first, its route or its container. A
  route's card keeps its name, its check and what a person changed, and takes
  the container when it appears, or the one that replaces it under another
  name (`joinRouteCard`); an archived one takes nothing. The container is the
  one the proxy names or sends to, else the only one whose `farranest.url` is
  the route's address. The card of a host that only serves paths
  (`Route.PathOnly`) takes none. A container the fleet does not list yet waits
  for the next pass (`waitsForFleet`), at most 5 min.
- HTTP checks Farranest creates for a card expect `200-403,405-499`: an app
  that asks for a sign-in answers 401 and is up; a 5xx is a failure, and so is
  a 404, which is what Traefik says of a host it has no route for.
- `farranest.group` is the group of the card only. The app of a container
  (`place.app`) is its compose project, else its name.
- Other labels: `farranest.enable`, `farranest.name`,
  `farranest.icon`, `farranest.login` (see "Login mark"), `farranest.pilot=off` (the autopilot leaves it alone),
  `farranest.self` (Farranest's own containers: never recreated, and only the
  hub is a service), `farranest.update.*` (see [updates.md](updates.md)).
- After each pass Farranest corrects monitors that older versions created
  against unreachable addresses, unless a person edited them (an audit entry
  by someone other than Farranest).
