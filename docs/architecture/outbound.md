# Outbound connections

Code: `internal/outbound`, `internal/newversion`.

`internal/outbound` is the single gate for connections Farranest starts. Every
destination is registered with its purpose and module; optional ones are
refused while **airgap mode** is on, and each records its last contact. The
Outbound connections page in Settings lists this same registry, so it is not
documentation but what the code uses.

- **Optional** (cut by airgap): weather, image registries, GitHub release
  notes, the daily check for a new Farranest version (`internal/newversion`), external AI servers, MCP servers on the internet.
- **Not optional**: destinations the person configured that are theirs (their
  git forge, ntfy, webhook and shoutrrr servers, the OIDC issuer, a Proxmox VE at home; one
  on a public address is optional). Farranest's own heartbeat to
  an external push URL is optional. `outbound.IsLocal` (private, loopback and
  link-local addresses, single-label names, home suffixes such as
  `.home.arpa`, `.lan`, `.local`, `.internal`, and names resolving only to
  private addresses) marks an AI server as local; airgap does not cut local
  servers.
- **Outbound proxy**: the outbound client uses `HTTP_PROXY`, `HTTPS_PROXY`
  and `NO_PROXY` from the environment (`httpproxy.FromEnvironment`), so
  everything leaving home can go through a VPN or proxy. The page shows, per
  destination, whether it goes direct or through which proxy (host:port, no
  credentials). The Claude Code CLI gets the same proxy variables.
- **Monitors are not outbound connections**: Uptime checks go to the person's
  own services, directly, with the transport's proxy set to `nil`, and through
  the Docker API guard described in
  [monitors.md](monitors.md#monitor-types). The exception is the `domain`
  monitor: it asks IANA's RDAP bootstrap file (cached 24 h) and the
  registry's RDAP server (each domain at most every 12 h; an error or a 404
  is not cached and is retried within 1 h) through this registry, as optional
  destinations `rdap:*`. Redirects stay on HTTPS and never reach an
  `IsLocal` host. The name asked is the eTLD+1 under the ICANN part of the
  public suffix list.

Zero telemetry: Farranest never contacts anything that is not in this
registry.
