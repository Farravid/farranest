# Runtime, images and Docker access

Code: `cmd`, `Dockerfile`, `docker-compose.yml`, `deploy/`, `internal/config`, `internal/store`, `internal/dockerapi`, `internal/proxycheck`.

## Subcommands

`cmd/farranest` has the subcommands `serve` (the default), `healthcheck` (used by the
image's `HEALTHCHECK`), `config validate`, `restore` (see [self-backup.md](self-backup.md)),
`hash-password`, `hostscan` (run as root by a systemd timer on the host, see
[discovery.md](discovery.md)) and `version`.

## Docker access and ping

**Docker access is split across proxies** so each capability can be granted on
its own. The hub reads its host's Docker through `FARRANEST_DOCKER_HOST` and acts
through `FARRANEST_DOCKER_OPS_HOST`, `FARRANEST_DOCKER_PRUNE_HOST` and
`FARRANEST_DOCKER_UPDATER_HOST`. Containers on other machines go through the
commands of their agent.

**Proxy self-check** (`internal/proxycheck`): a system monitor of type
`proxies` (every 30 min and at startup) probes each configured proxy without
changing anything (a read `GET`; a `POST` on a name that does not exist, which
must answer 404, not 403; an image prune with a malformed filter, which Docker
rejects before pruning) and alerts with the proxy and route if any answers 403. A proxy image update
that starts refusing a route would otherwise leave logs or restarts silently
broken. It also alerts (`proxy_open`) when the prune proxy lets an image be
tagged, which only the pre-1.0 compose allowed. A network error does not
count (the container monitor covers it). `/build/prune` is not probed.

**Unprivileged ping**: ICMP monitors use `SOCK_DGRAM` ICMP sockets, which
Docker allows by default through `net.ipv4.ping_group_range`, so the hub does
not need `NET_RAW`. If the kernel refuses, the monitor is "unknown" with a
message, never "down".

## Stack

- **Go 1.27.** The hub and scanner are static (`CGO_ENABLED=0`). The agent is
  also built without CGO, but loads NVML through `purego` and the system's
  dynamic loader, so it needs glibc (Debian, Ubuntu, Fedora) and does not run
  on musl/Alpine. The build stage is Debian bookworm for that reason. Images
  are `linux/amd64` and `linux/arm64`; the agent is also built for
  `windows/amd64`, where it needs nothing but Windows. In the images, the hub and agent on
  `distroless/base-debian12:nonroot`, the scanner on `distroless/static`.
  The hub image carries the agent binaries for download
  (`/usr/local/share/farranest/agents`): in a release, the very files attached
  to the GitHub release (`AGENT_RELEASE`), with its tag in the file `release`.
  The image build runs `go test ./...`
  without network, so a failing test stops a deploy.
- **SQLite** through `modernc.org/sqlite` (pure Go): WAL,
  `synchronous=NORMAL`, `busy_timeout=5000`, `foreign_keys=ON`,
  `cache_size=-8000`, immediate transactions. Numbered migrations embedded
  from `internal/store/migrations`.

Rejected alternatives:

- *PocketBase*: brings its own user model and an admin UI we do not want to
  expose. `net/http` + SQLite is smaller and every security header is ours.

**Memory budget**: under 150 MB idle with 50 services. One Go process with
`GOMEMLIMIT=120MiB` in the image, SQLite's 8 MB page cache, shared HTTP
clients, jittered checks, and the UI served from the binary. The compose file
gives the hub `mem_limit: 1g` and a 64 MB `/tmp` because the optional Claude
Code engine starts a CLI process per step.
