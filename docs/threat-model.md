# Farranest threat model

Farranest monitors, and in later phases acts on, the services in your home. This
document explains what it protects, from whom, where the trust boundaries are,
and which measure covers each risk. If something here does not hold, it is a
security bug: tell us (see SECURITY.md).

## What we protect

| Asset | Why it matters |
|---|---|
| Docker access | Whoever controls the Docker socket controls the machine. |
| API keys | An AI agent (through n8n or MCP) usually operates Farranest: a stolen key acts with its permissions. |
| Farranest accounts and sessions | They give access to the network inventory and, with the right key, to starting, stopping and restarting containers and units (phase 2) and updating (phase 5). |
| Agent identities | The ed25519 key of each `farranest-agent` and the hub's key. Whoever has the hub's key could send closed-list commands to the agents; whoever has an agent's key could send fake metrics in its name. |
| Stored secrets | ntfy token, webhook secret, OIDC secret, AI keys, TOTP secrets. |
| Network inventory | Which services exist, at which addresses, and whether they are down: useful to an attacker. |
| Alert integrity | A fake or silenced alert means you do not react to a real outage. |
| Privacy | Farranest must not tell third parties what you have or when you use it. |

## Who could attack

1. **Someone on the Internet** who reaches Farranest because it is published behind the proxy.
2. **A compromised LAN device** (a light bulb, a laptop with malware).
3. **A compromised container** on the same host.
4. **Hostile content inside the data Farranest reads**: container names and
   labels, service pages, release notes, logs. Relevant mostly for the AI
   agents that use the API and for the chat.
5. **A Farranest user with a read-only role** trying to make changes.
6. **An AI agent tricked** by hostile text (a log, a container name) into
   using its key for something nobody asked for.

Out of scope: an attacker with root on the host (they already control
everything), compromise of the OIDC provider or the reverse proxy that you
configure, and physical attacks.

## Trust boundaries

```
Internet ─▶ [HTTPS proxy] ─▶ farranest (unprivileged) ─▶ socket-proxy (internal network) ─▶ docker.sock   (GET only)
                                   │                  ─▶ socket-proxy-ops (internal network) ─▶ docker.sock   (start/stop/restart only)
LAN ───────────────────────────────┘
anyone, no account ─▶ farranest, public status page   (off by default; its own port, one read-only page)
farranest ─▶ destinations you configure: ntfy, webhook, Open-Meteo, AI, heartbeat   (listed in «Outgoing connections»;
         they honor HTTP_PROXY/HTTPS_PROXY/NO_PROXY to leave through a VPN)
AI agent ─▶ farranest    (Authorization: Bearer farranest_…, granular permissions)
farranest-hostscan (host systemd timer, root, reads /proc only) ─▶ /var/lib/farranest/hostscan.json ─▶ farranest (read-only)
farranest-scanner (phase 4, host network, NET_RAW) ─▶ farranest   (ed25519-signed messages)
farranest-agent (Farranest host, native) ─▶ /run/farranest/agent.sock ─▶ farranest   (file system permissions + same encrypted handshake)
farranest-agent (other machines)       ─▶ wss://…/api/v1/agent/ws ─▶ farranest   (ed25519 pinned on both sides, signed X25519, ChaCha20-Poly1305)
```

## Measures, one per requirement

### Zero telemetry
- Farranest contains no "call home", analytics or version checks.
- All outgoing connections go through a single registry
  (`internal/outbound`). The **Outgoing connections** page shows that same
  registry: destination, purpose, module and last time used.
- **Air-gapped mode**: blocks all optional destinations in code (weather,
  AI when it is not on your network, external heartbeat). A blocked request
  fails before the connection is opened.
- The interface loads nothing from a CDN: typography, icons and libraries ship
  inside the binary. The CSP (`connect-src 'self'`, `font-src 'self'`…) enforces
  this in the browser even if someone tried.

### Authentication and sessions
- **First start**: while there are no users, the API only accepts
  `bootstrap` and the creation of the administrator, which runs in a transaction
  that checks the table is empty (the admin cannot be "re-created").
- Passwords use **argon2id** (64 MiB, 3 passes, 2 threads, 16-byte salt).
  Minimum 10 characters (length before symbol rules, NIST 800-63B).
  A nonexistent user costs the same as a real one (no timing oracle).
- Optional **TOTP** (RFC 6238, ±30 s). The TOTP secret is stored encrypted.
  Setting it up again does not turn off the one in use until a code from the
  new one is confirmed; turning it off asks for the password.
  Each code works once: the same one, or an older one within the window, is
  rejected.
- **Rate limiting**: 5 failures in 15 min per user *and* per IP block for
  1 min, then 2, 4… up to 1 h. During the block even the correct password
  does not get in (covered by tests). The per-user block does not apply from
  an IP where that user has signed in before (an open session from it, or a
  login since the hub started), so another LAN device failing on purpose
  cannot lock the admin out of their own computer; that IP keeps its per-IP
  block. The password asked again inside a session (change password, turn
  TOTP off) has the same limit under its own key per user, so a stolen
  session can neither guess it without limit nor lock the login.
- **Client address**: `X-Forwarded-For` is read only from
  `FARRANEST_TRUSTED_PROXIES`, from the right, skipping trusted hops. Every
  trusted address can set it, so the documented value is the proxy's own IP;
  a trusted network that is not a single IP logs a warning at start.
- **Sessions**: 256 random bits; only their SHA-256 is stored in the database.
  Cookie `__Host-farranest_session; HttpOnly; Secure; SameSite=Strict; Path=/`.
  They expire after 30 days or after 7 days without use. Changing the password
  closes the other sessions; each session can be closed remotely.
- **CSRF**: besides `SameSite=Strict`, every request that changes something
  requires the `X-Farranest-CSRF` header with the session token.
- **Granular permissions, one model**: `read`, `logs`, `restart`, `update`,
  `destructive`, `admin`. The web UI and the API check them the same way, on the
  server; each route declares the one it requires (`internal/httpapi/registry.go`)
  and a 403 says which one is missing. The `admin` and `viewer` roles are only
  templates when creating users.
- **`restart` and `destructive` never go together by default.** Giving both to a
  key or user requires `allowRestartWithDestructive: true`; without it, 400. This
  way an agent that restarts services cannot also delete them by mistake or
  because hostile text asks it to.
- **API keys**: `farranest_<prefix>_<secret>` with 256 bits of secret; only its
  SHA-256 is stored and it is compared in constant time. The token is shown
  once. They can expire and record their last use. They go in the
  `Authorization` header, not in cookies, so CSRF does not affect them and they
  do not need it; a key can never use the account routes (password, TOTP,
  sessions). Revoking is deleting the key.
- **A key does not become a person**, not even with `admin`: creating or deleting
  users and keys, changing settings (`PUT /settings/…`, alerts, discovery
  sources, a container's update strategy), creating agent enrollment
  tokens and undoing from the audit log are session-only (their chat included, see
  "Changes with effect"). Otherwise a key could create a
  user and sign in with it, or redirect the ntfy topic, and approve its own
  destructive requests.
- **Audit by actor**: each action stores `actor` (`admin` or `key:agent`) and
  `actorKind` (`user`, `apikey`, `system`).
- **OIDC** (optional): code flow with PKCE (S256), `state` and `nonce`
  stored in a 10-minute encrypted cookie; the ID token signature is verified.
  An identity without an account is refused (`knownOnly`) unless *Create
  accounts on first sign-in* is on, which adds it as `viewer`. New installs
  start with it off; installs that saved their settings before the option
  existed keep creating accounts, and the page warns while it is on.
  The username is `preferred_username`, else the
  subject; never the email's local part (with a shared provider anyone has
  `bob@somewhere`). A first sign-in can only take an account without a
  password and without a subject (one an admin prepared for that person);
  whoever controls `preferred_username` in the IdP decides who gets it, and
  with account creation on any IdP account that may open the client gets
  `viewer`: restrict both in the IdP. Allow-lists and person-confirmed linking are not implemented. A name
  from the IdP or the trusted header is at most 64 bytes, with no control or
  invisible formatting characters (it lands in the audit log), or the sign-in
  is refused.
- **Trusted header** (Authelia/Authentik): only accepted if the connection
  comes from the exact configured proxy IP. Any other source that sends the
  header is ignored. It never signs in an account with a local password (the
  first admin always has one). With the proxy on the same host the trusted IP
  is loopback or the Docker gateway, and every local process can send the
  header from it: the settings response flags this (`sameHost`) and the page
  warns. A shared secret closes that: with one set in Settings, the header
  signs in only requests that also carry it in `X-Farranest-Proxy-Secret`
  (compared in constant time; at least 32 characters, since attempts are not
  limited). It is optional so that updating breaks no one's sign-in, and the
  page warns while the header is on without it. A stored secret that no longer
  opens refuses the header instead of counting as unset. Residual: whoever can
  read the proxy's configuration has the secret, and that includes Caddy's admin
  API and Traefik's insecure API, which local processes reach by default or by
  a common setting; the install guide says how to close them. The proxy must
  also replace the visitor's user header on every route: the secret vouches
  for the proxy, not for the user.
- **External accounts have no password**: an OIDC or header account cannot
  set one (`external_account`), so removing it from the IdP removes access.

### Secrets at rest
- AES-256-GCM with a random nonce per value. The key arrives through
  `FARRANEST_SECRET_KEY` or `FARRANEST_SECRET_KEY_FILE` (Docker secret); it is never stored in
  the database. It is derived with argon2id (fixed salt, 64 MiB), so a copy of
  the database does not allow fast guesses of a weak key. A key shorter than
  32 characters still starts, with a warning to change it.
- Each value is sealed for its field (format `v2:`): the field name is the
  GCM additional data, so a value copied by someone who can write the
  database, but has no key, into another field (the Git token into the ntfy
  token) does not open there. Values of Farranest 0.x (`v1:`, one SHA-256,
  no additional data) are resealed as `v2:` at the first start, which then
  marks the database (`secrets_format`) and stops opening `v1:`. Residual:
  someone who deletes that mark and puts back `v1:` values from an older copy
  gets them resealed in whatever field they placed them. Values of the same
  kind (two registries' passwords) share a field name.
- A wrong key does not start: the hub's agent identity is the check, and the
  hub stops instead of making a new identity over it. Changing keys is
  `FARRANEST_SECRET_KEY_PREVIOUS` for one start, which reseals everything.
- Credentials written in an HTTP monitor's address (`https://user:pass@…`)
  move to its basic auth, sealed, and the address keeps no user or password.
- The API never returns a secret: solo `hasToken`, `hasKey`, `hasSecret`.
  Secret fields are write-only.
- A stored secret does not follow a new address: switching the ntfy, webhook,
  AI, OIDC issuer or Forgejo secret to another server (scheme, host or port)
  without writing its token again returns 400
  `secret_needed`. Otherwise whoever could edit the URL would receive the token
  without ever having seen it.
- Losing the key means writing the secrets again; there is no back door.

### Browser
- Strict CSP without `unsafe-inline` or `unsafe-eval`: `default-src 'self';
  script-src 'self'; style-src 'self'; frame-ancestors 'none'; base-uri 'none';
  object-src 'none'`. The theme is applied with an external script, not inline.
- `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`,
  `Referrer-Policy: no-referrer`, `Cross-Origin-Opener-Policy: same-origin`,
  HSTS when cookies are secure.

- **Uploaded service images** (`h_serviceimage.go`): SVG, PNG, JPEG or WebP by
  content, 256 KB at most, uploaded with `admin`. An SVG is stored as it came
  and served with its own CSP (`default-src 'none'; style-src 'unsafe-inline';
  img-src data:; sandbox`), its exact type and `nosniff`; the web draws it only
  with `<img>`. No CSP stops `preconnect` or `dns-prefetch`, so it also goes
  with `Content-Disposition: attachment`: its address downloads the file
  instead of opening it. The downloaded file is the original, scripts included.

### Public status page
The panel stays off the internet. This page is the exception, made for people
without an account, so its port is treated as reachable by anyone
(`internal/statuspage`).
- **Off by default, on its own port** (`FARRANEST_STATUS_ADDR`). While it is off
  the port is closed. Turning it on takes a person with an administrator
  session, not an API key, and is audited. The example compose file does not
  publish the port.
- **Its own handler**: it shares no route with the panel. No session, no
  cookies (it neither sets nor reads them), no API, and only `GET` and `HEAD`
  without a body.
- **Only what a person wrote.** The template receives finished text: public
  names, groups, states and times. It never receives a monitor, so an address,
  a port, an error message, an ID or a window's name or reason cannot reach
  it. The overall state counts the chosen monitors only. A test compares the
  whole answer, headers included, with data full of all of that.
- **Deleted monitors**: SQLite can reuse an ID, so an entry is valid only if
  the monitor existed when it was chosen. A new monitor never inherits a public
  name.
- **Anonymous traffic**: one rendering per language every 20 s, whatever the
  number of visitors; 100 connections, 8 KB of headers, 5 s to read, 15 s to
  write and 5 s idle. Failures answer a fixed 503 and are cached for 5 s. What visitors
  send never reaches the log at its normal level.
- **Browser**: no scripts. CSP `default-src 'none'` with only its own style
  sheet, fonts and icon; `frame-ancestors 'none'`, `nosniff`, `no-referrer`.

### Containers and privileges
- `farranest`: user 65532, `read_only: true`, `cap_drop: [ALL]`,
  `no-new-privileges`, writes only to `/data` and an in-memory `/tmp`. Distroless
  image without a shell (`base`, with glibc, because of the Claude Code CLI). Ping uses unprivileged ICMP sockets.
- **Docker is never mounted into `farranest`.** Reading goes through a socket proxy on
  an internal network with no outbound access, with `POST=0`: it can only list containers,
  images, networks (for the map), events and read logs
  (`GET /containers/{id}/logs`, `logs` permission). `CONTAINERS=1` also opens
  `GET /containers/{id}/json`, which carries every container's environment
  (passwords): that is why HTTP, TCP and TLS monitors cannot connect to any
  Docker proxy (the address is checked when connecting, also after a redirect
  or a DNS change), and a failing JSON check says what it expected, never the
  value it read.
- **Container actions go through a second proxy** (`socket-proxy-ops`):
  `ALLOW_START`, `ALLOW_STOP` and `ALLOW_RESTARTS` with `CONTAINERS=0` (and `POST=1`,
  because the tecnativa template denies all POST before looking at the `ALLOW_*`). It cannot create,
  delete, `exec`, `pull` or touch volumes or networks. Farranest does not deploy or
  edit composes (that is a push to Forgejo). Without `FARRANEST_DOCKER_OPS_HOST` the
  actions are unavailable. Updating goes through commits or PRs in Forgejo, not
  through this proxy.
- **systemd services without giving privileges to the container**: `farranest hostscan` runs
  on the host from a timer (`deploy/systemd/`), as root only to read
  `/proc/*/fd`, with `ProtectSystem=strict`, `NoNewPrivileges`, no network except
  UNIX sockets and with `CapabilityBoundingSet=CAP_DAC_READ_SEARCH CAP_SYS_PTRACE`.
  It writes a read-only JSON that the container mounts `:ro`. The container does not
  see the host's `/proc`, nor D-Bus, nor gain capabilities. A report older than one
  hour is rejected.
- The Caddyfile is mounted read-only; Farranest parses it, never runs it or
  writes it.
- `farranest-scanner` (phase 4) is the only process with `NET_RAW/NET_ADMIN` and it has no
  Docker or database.
- Native `farranest-agent` (`deploy/systemd/farranest-agent.service`): own user without
  login, `NoNewPrivileges`, `ProtectSystem=strict`, `ProtectHome`, `PrivateTmp`,
  writes only to `/var/lib/farranest-agent`. Capabilities: `CAP_DAC_READ_SEARCH` and
  `CAP_SYS_PTRACE`, used to read `/proc/<pid>/fd` and learn which unit
  listens on each port and which container or unit owns each connection to the
  internet (homelab map, "Internet egress"). **`CAP_DAC_READ_SEARCH` is not limited
  to `/proc`**: it lets the process read any file of the host. The unit closes
  every device but NVIDIA's (no raw disks), and hides the home folders,
  `/etc/shadow`, `/etc/gshadow`, `/etc/ssh` and `/etc/ssl/private` **from a read by
  their direct path only**. That stops a flaw that opens a path it was given. It
  does not stop whoever takes over the agent's process, who reads all of them
  through `/proc/1/root` with `CAP_SYS_PTRACE`. `/etc/shadow` and `/etc/gshadow` also
  come back at their own path when a user is added or a password changes, until
  the agent restarts. Everything else stays readable, Docker's volumes included
  (the agent sizes them before copying them). So count every file of the machine
  as readable by a compromised agent. After 1.0: move both capabilities to a
  helper process without network. The `ptrace` call and
  `process_vm_readv/writev` are forbidden by a syscall filter. Group `systemd-journal` to read logs.
  **Accepted risk, `install.sh --smart`**: smartctl inherits the agent's
  capabilities, so the agent itself holds `CAP_SYS_RAWIO` and `CAP_SYS_ADMIN` and
  can open the raw disks. Whoever takes over the agent's process there is
  practically root on that machine. It is off by default; use it only where disk
  health is worth that. The drop-in names the devices it opens: block disks and NVMe.
  A RAID controller needs its own `DeviceAllow=` line there.
  It is **not** in the `docker` group: on other machines it reads Docker through a proxy
  published only on `127.0.0.1`. Every local user and every container with
  `network_mode: host` reaches that proxy, so `agent.example.yml` recommends
  linuxserver's `socket-proxy` (`CONTAINERS=1`, `IMAGES=1`, `NETWORKS=1`, `ALLOW_LOGS=1`,
  `POST=0`), which refuses `GET /containers/{id}/archive` and `/export`. `IMAGES=1`
  is what tells the hub the digest of the image in use; it also lets whoever reaches
  the proxy download the machine's images, private ones included. With
  tecnativa's proxy and `CONTAINERS=1`, anyone on the machine could copy files out
  of any container.
- `farranest-agent` on Windows (`deploy/agent/install.ps1`,
  `cmd/farranest-agent/service_windows.go`): a service under its virtual account,
  `NT SERVICE\farranest-agent`, which has no password, cannot sign in and belongs to no
  administrators group. The service asks for one privilege, `SeChangeNotifyPrivilege`,
  so Windows takes the rest from its token, `SeImpersonatePrivilege` included: that
  one is the usual way from a service account to `SYSTEM`. It only measures: it
  refuses every command of the hub, so a compromised hub gets measurements and
  nothing else. Whoever took over the process could still read what any user of
  that machine can read, use the network, and read the agent's own key.
  The program, `agent.yml` and the key are in `%ProgramFiles%\Farranest`, where only
  administrators write (in `%ProgramData%` any user can create the folder first
  and keep control of it). `data` is closed to other users, and the service writes only in
  `data\state`. The installer downloads into that same folder, so no other
  program can change the file between the hash check and the install. `nvml.dll`
  is loaded only from `System32`.

### Agents (phase 2)
- **Identity**: each agent generates its **ed25519** pair and stores it with mode
  0600. The hub has its own, sealed in the database with
  `FARRANEST_SECRET_KEY`. Each side **pins** the other's key: a hub with a different
  key is rejected by the agent, and to the hub an agent with a different key is
  a different machine, which stays pending approval (it does not inherit the
  trust of the previous one).
- **No trust on first use over the network**: an agent that reaches the hub by
  network refuses to connect without a pinned hub key (`hubKey` in `agent.yml`,
  `--hub-key` in `install.sh`, which the generated commands always include;
  `install.sh --hub` refuses to run without it). Otherwise whoever answered first
  at the hub's address would become that machine's hub for good. Only the local
  socket pins the key it sees, because the file system vouches for the other end.
- **Channel**: **ephemeral X25519 exchange signed** with ed25519 by both
  sides, session keys with HKDF-SHA256 and **ChaCha20-Poly1305** frames with a
  counter: a tampered, replayed or out-of-order frame is a session error. It is
  encrypted even though Caddy already provides TLS, so an intermediate proxy cannot read logs.
- **Enrollment**: a **single-use token** that expires in 24 h (its
  SHA-256 is stored). The agent sends it as the first encrypted frame, after
  the hub has proved the pinned key, never in the clear hello: someone reading a
  `ws://` connection cannot take it, and a hub with another key never gets it.
  The hub still reads a token from the hello of agents built before this
  change. When the Farranest address is `http://`, Add machine does not offer
  `curl … | sudo sh` (anyone on the path could serve their own script, which runs
  as root): it shows a warning and a command that runs an `install.sh` fetched by
  another route. The Windows command follows the same rules: no `irm` over
  `http://`, and `install.ps1` refuses to run without `-HubKey` the first time. The command also carries the **SHA-256 of the agent** the hub
  ships, and `install.sh` installs no other. That protects from a release changed
  later (with its `checksums.txt`), from a corrupt download and, when the script came
  by another route, from a binary swapped on an `http://` network. It does **not**
  protect from a compromised hub, nor from a proxy that terminates its TLS:
  `install.sh` is downloaded from the hub when the command runs, so either can serve
  one that ignores the hash. `install.sh --local` and the Docker Compose tab carry no
  hash. The **token is an argument** of the
  command: while the script runs, any user of that machine can read it in the
  process list, and it stays in the shell history. Accepted: it works once and
  expires in 24 h; whoever used it first would add a machine you would see, and
  the real agent would stay pending. Without a token, the agent stays **pending** with its fingerprint and cannot
  send data or receive commands until a person approves it. Trusting
  a machine is one of the few things that asks for approval (principle "Farranest
  configures itself").
- **An agent's word does not silence a Proxmox guest**: a guest is "stopped now
  and then" like the machine with its MAC address only if a person marked that
  machine so in Farranest. The agent chooses the addresses it reports and the
  `power` of its `agent.yml`, so its own value is not enough. The audit log
  records when a guest starts to follow a machine. **Remaining risk**: the agent
  of a machine that a person did mark can report the MAC address of a guest
  without an agent, which no other machine claims, and hide that it has
  stopped. The audit log shows it, and choosing *Must always run* in that
  guest's menu ends it.
- **An agent is not trusted with the hub**, before or after its approval. The
  approval carries the fingerprint the person saw, so it can't fall on an agent
  that has another key, and machine ids are never reused. Everything a report brings has a limit per
  report, one machine has one connection, and above 10 messages per second the
  hub stops reading from it (`docs/architecture/agent-channel.md`).
  **Remaining risk**: an approved agent can report addresses that are not its
  own. While the other machine is on, or was within the last 10 minutes, the
  audit log records the dispute and the checks of what the proxy sends to that
  address depend on neither machine, whichever reported it first. The claimer
  can therefore cause alerts about services of a machine that is off on purpose,
  but not silence them; only a claim made just before it goes off can, until the
  next discovery pass. An address that no other approved machine that is on
  reports is taken at face value: the hub can't tell the claim from DHCP reusing
  the address, the claimer is shown as the machine behind it, and its services
  are "off" when it is.
- **Local socket**: on the Farranest host the agent pairs through
  `/run/farranest/agent.sock` without a token. Trust comes from the file system:
  folder `2770` owned by 65532 (Farranest) and group `farranest-agent`. Whoever can open
  the socket is treated as "this host": do not add anyone else to that group.
  In addition, the hub checks who is calling (`SO_PEERCRED`) and rejects root: the native
  agent never runs as root, and neither does anything else that should reach that socket.
  `farranest-scanner` (root without capabilities) does not mount this folder: its
  `scanner.sock` lives in a tmpfs volume only the hub and the scanner mount.
- **Closed commands** (`agentproto.Commands`, checked by a test against this
  list): the hub can only request
  - `containers.start`, `containers.stop`, `containers.restart`,
    `containers.logs`, `containers.stats`;
  - `units.status`, `units.logs`, `units.restart`;
  - `compose.read`, `compose.write`, `compose.restore`, `compose.forget`,
    `compose.up`;
  - `compose.snapshot`, `compose.snapshot.restore`, `compose.snapshot.forget`
    (only with `tasks.enabled`);
  - `jobs.run`;
  - `tasks.apply`, `tasks.inspect` (only with `tasks.enabled`; `tasks.inspect`
    only for the tasks the agent reports. The hub gives an API key and the AI chat
    its answer without the script, which may hold passwords. Once adopted, they
    don't get it from the task, its versions or its approvals either);
  - `checks.run` (only with `checks.enabled`);
  - `restic.snapshots`, `restic.stats`, `restic.ls`, `restic.check`,
    `restic.restore`, `restic.init` (only with `tasks.enabled`),
  - `look.logs`, `look.processes`, `look.disk`, `look.usage`, `look.units`,
    `look.unit`, `look.ports`, `look.container`, `look.files`, `look.file`
    (unless `allow.look` is false),
  - `edit.preview`, `edit.apply`, `edit.up`, `edit.restore` (only with
    `allow.edit` and folders in `compose.roots`),
  - `command.run`, `command.stop` (only with `allow.commands`; root, see
    "Commands a person approves" below).

  The agent rejects any other name. Without `tasks.enabled` or `allow.commands` it runs no
  program chosen by the hub: only `journalctl` and
  `docker compose`, `docker image tag`, `docker inspect` and `docker restart`, with fixed arguments and validated names
  (container, unit, compose project and service). **With `tasks.enabled` the
  hub is root on that machine**: `tasks.apply` writes bash scripts that
  systemd runs as root, `jobs.run` starts them, and `compose.snapshot*` and
  `restic.*` run as root through one-off systemd units (the snapshot ones as
  `farranest-agent app-data` with the paths as arguments, which never follows a
  link that a container puts inside its data). The closed
  list then limits which messages exist, not what the scripts in them do.
- **Monitor checks from a machine** (`checks.run`, `checks.enabled` in
  `agent.yml`, off by default). The agent makes one HTTP, TCP, ping or DNS check
  and returns the outcome. **With it on, whoever controls the hub can send
  requests of their choice (any method, headers and body) to that machine's
  loopback and networks, and learn which ports answer**, which is why only the
  machine's owner turns it on. What the agent limits, whatever the hub asks:
  - only `http`, `tcp`, `ping` and `dns`; 8 checks at once and 64 waiting;
    120 s each; 50 headers and 64 KiB of body; 256 KiB of headers in the
    answer. There is no limit on checks per
    minute: a sweep is slower, not impossible;
  - the answer is the outcome, the latency, the certificate's expiry and a
    message of up to 300 characters, never the response's headers or body: an
    answer that is not valid HTTP gives a fixed message that quotes none of it. The
    message can name a status code, where a redirect went, a resolved DNS
    record or whether the keyword the hub sent was there, so a hub can still
    ask yes or no questions about a page;
  - the machine's Docker proxies (`docker.endpoint`, `docker.actions`) and the
    hub's own, which the hub sends resolved, are refused when connecting, also
    after a redirect. A container's environment holds passwords. A proxy whose
    endpoint is an address of the machine is refused on that port on every
    address of the machine (`127.0.0.0/8`, `::1`, `0.0.0.0`, its interfaces). **Not
    covered**: the address of the proxy's container on its Docker bridge, which
    nothing in the endpoint `tcp://127.0.0.1:2375` reveals. Whoever controls
    the hub and finds that address can reach the proxy from a machine
    with checks on.

  The monitor's password, token and secret headers are opened by the hub for each check
  and travel in the encrypted session. The agent keeps them in memory for that
  check and logs neither the command nor its arguments. Changing the machine of a
  monitor asks for them again (`secret_needed_from`), so editing a monitor
  does not deliver a saved secret to another machine. Undoing a change does not
  either: machine ids are never used again, and a saved secret that no longer
  opens is not replaced by one typed for another machine. What an agent answers is
  untrusted: control characters are removed, it is cut, an answer over 16 KiB or a
  latency longer than the wait is discarded and `lastMessage` is
  marked in MCP. A malicious agent can lie about its own checks, nothing else.
- **Looking inside a machine** (`look.*`, `allow.look` in `agent.yml`, on by
  default; the hub cannot change it, and the hub also honours it for the Docker
  it reads itself; after a restart it waits for that machine's agent to say it
  before reading). They read what a person would to find out why something
  fails. **Whoever controls the hub, or holds a key with `logs`, can read the
  logs, command lines and app configuration of every machine that allows it,
  minus the secrets the agent recognises.** What the agent limits, whatever the
  hub asks:
  - no command takes a shell line, a pattern or an option. Unit and container
    names, times, priorities and types are checked against closed forms, and
    `journalctl` gets fixed arguments;
  - 25 s and two at once of each command (also of the log searches the hub does
    in its own Docker), 2000 log lines, 1 MiB of log text,
    256 KiB per file, 1000 rows per list. Folder sizes stop at 400,000 files
    and do not leave the filesystem, and a huge folder is read in pieces;
  - a dead network mount cannot hang the agent: each mount is asked on its own,
    with a deadline, and one that is still stuck is not asked again. Files and
    folder sizes are never read through a network mount or an automount;
  - files: only the compose and `.env` files Docker says a container was made
    from, and configuration files (by extension) inside what it mounts, four
    levels down. Left out: files named after a secret, `.ssh`, `secrets`,
    `private` and `certs` folders, mounts that are not only the app's (`/`,
    `/etc`, `/var/lib`, a home folder), and those with the machine's keys, its
    sockets or the agent's identity. Those folder names count in the whole real
    path, also when the mount is that folder. Of Docker's own folder only
    `volumes/<name>/…` is read, and `config.v2.json` and `hostconfig.json`,
    which hold every variable, nowhere. The app's containers can write in their
    folders and swap a file for a link at any moment: the path is resolved
    first, every rule applies to the real one, and it is then opened folder by
    folder without following links. It is opened without reading (`O_PATH`)
    until it is known to be a regular file, so a FIFO or a device is not
    touched. The rules go by the path the app declares: a folder left out here
    and mounted again inside an app's folder (a bind mount of the machine, or a
    Docker volume with `device:`) is read as part of that app. Mounting it takes
    root on the machine, so it is the owner's decision;
  - compose files obey the same rules. Their path is a label, and a label is
    not proof of who wrote it: it can come from the image, and a container that
    mounts its project can replace the file. A link is followed only inside
    the project's folder. What remains: an image can name the `.yml` of another
    app, and it is then listed as its own, with its secrets hidden. An agent
    that does not read Docker (the hub's own host) takes the list from the hub,
    and then only inside `compose.roots`;
  - folder sizes give names and sizes of anything on the disk, never content.
    They need `logs`, because a name can tell a lot. What the service cannot
    see (`ProtectHome`, `PrivateTmp`) is said, never counted as empty.

  **Masking** (`internal/redact`) happens on the machine, before the answer
  leaves it, and before the text of a log search is compared, so a search does
  not tell what a hidden secret holds. It covers every value of a `.env`; in
  compose, configuration and unit files, values whose name looks secret
  (`PASS`, `TOKEN`, `KEY`, `DBPW`, `SMTP_CREDS`, `ConnectionStrings__…`, `JWT`,
  `BEARER`, `MNEMONIC`, `…_PAT`, `PLEX_CLAIM` among them),
  including lists and blocks under it; anywhere, JSON too (also escaped inside
  a log), passwords in URLs, `Authorization`, `Cookie` and key headers, private
  keys (also one split over log lines), well-known token formats,
  secret-looking flags of command lines and health checks, `user:password` of
  `curl`, passwords in SQL and in MySQL addresses, the token of a Caddy DNS
  provider and the first password qBittorrent or MySQL writes in its log. A
  container's variables come as names only, and the ones that point to another
  service as host and port.
  **Shown on purpose**, because the fault is often there, and only when the
  whole name and the whole value match: a switch (`DISABLE_AUTH: true`),
  `max_tokens` and `session_timeout` with a number, a `*_FILE` with a path, a
  request variable of nginx in a header, the user and group of `docker run -u`,
  and in a compose file the names its `secrets:` defines, with their `file:`
  and `external:`.
  **Not guaranteed**: it goes by names and shapes. A password under an ordinary
  name (`rootpw`, `bindpw`, a `.netrc`, a Redis ACL, a push link), inside a
  sentence of a log, as a bare argument of a program, or in a format it does not
  know gets through, and so does personal data in logs. Some
  cases need a full parser and are left out: a `value:` of several lines written
  before the `name:` that makes it secret, or a password flag at the end of one
  line with its value on the next, in a command continued over several lines. An
  agent of ours that reads it sends it to the AI provider the person chose. A
  machine where that is not acceptable sets `allow.look: false`.

  What comes back is untrusted: the hub decodes it by type, removes control
  characters, cuts it again, and MCP marks it in `_meta.untrusted`. A malicious
  agent can lie about its own machine, nothing else.

  `POST /machines/{id}/check` makes one `checks.run` without a monitor. It
  needs `admin`, like creating a monitor, and `checks.enabled` on the machine,
  and takes no method, headers, body, password or parameters. It is one GET, and
  a redirect is told, not followed; an agent too old to know that is refused. In
  the chat, only a check of a literal private IPv4 or loopback address runs without a
  card: a name, a public address or a private IPv6 one, half of which is free,
  could carry what the AI has read out of the house. Of a web address, only its root: on a badly made device, opening
  another path (`/reboot`) does something, so a path asks too. A device that
  does something when its front page is opened is an accepted risk.
- **Changing an app's files** (`edit.*`, `allow.edit` in `agent.yml`, **off by
  default** and separate from `allow.look`; the hub cannot change it, and it
  does nothing without folders in `compose.roots`). **With it on, a compromised hub is root on
  that machine**, as with `compose.roots` alone: a compose file can mount the disk.
  What the agent guarantees to an honest hub whose AI model has been misled:
  - the file is one that the container's app declares, inside `compose.roots` after
    resolving links. A link put in the path meanwhile is not followed, and a file with
    another hard link is left alone;
  - what a person approves is what is done. The preview gives a keyed summary of the change, of
    what Docker Compose makes of the project with and without it, and of the compose and environment files of the project,
    with the identifier of the image that the tag points to, now and after the change.
    It is kept with the approval, and nothing is written if it is another one by then, or
    if the file is not the version that was read;
  - Docker Compose reads the proposed text before anybody has seen it, and it follows what a file names.
    So the agent first looks at every `include`, `extends`, `env_file`, `label_file`, `configs` and `secrets` file that the text
    adds or changes: a local path, without variables, to a normal file inside `compose.roots`, and the same in each file that one includes.
    Compose runs with only the variables that Docker needs, with git and OCI resources off, and for 25 seconds at most. A text
    that adds port ranges with more than 1,000 ports in all is refused, because Compose writes them out one by one;
    its own error is never passed on, only a key or a line, because it has pieces of values. Looking
    needs `admin`, like changing;
  - nothing that whoever proposes a change gets back depends on what a variable holds: not the settings,
    the reasons, whether it needs a person, an error, or how long it takes. With a variable or a profile about, unless the change is free,
    reading the values is cut after 4 seconds and the answer comes 5 seconds after it began. The settings come from what Docker Compose reads
    without filling in the variables, and a new value with a variable needs a person, always with the same reason. That
    Compose does not take the value of a variable is said only once a person has approved the change. So with a `$` or a
    profile in the project, a value that Compose never takes is not told in the preview either: it is refused, with nothing written, once approved;
  - the text the model works on has its secrets hidden, and a change that writes, changes, moves or copies a hidden value is
    refused, also through a variable however YAML writes it, as is a new variable of an `.env` that takes its value from another. A secret that
    `internal/redact` does not recognise is not protected, as when reading;
  - it says that a change needs a person unless every setting that changes, once Docker
    Compose has read both versions, is in a short list (limits, restart and
    healthcheck times of that service) and its new value is in the range that `ai-assistant.md` gives. Taking a limit away needs a person, and so
    does an unknown key. `.env` files and an app's own
    files always do. The hub asks again when it applies, so nothing the model says
    avoids the card;
  - every card says which settings change (for an `.env`, those that use a variable it adds; when an `include` changes, that any of what it brings in can) and which services restart, and shows the differences whole. Text with characters
    that are not seen, or that YAML takes for the end of a line and a screen does not, is refused. A
    notice on a phone that has no room for all of it has no button to approve: it leads to the page that shows it;
  - the file is replaced whole, with a copy kept first, the same owner, mode and ACL, or not at all.
    A change that leaves the app without working is put back, and if that fails there is a notice. An order to write that arrives after the one to put
    back is refused. The copies have secrets: they are in a folder only the agent opens, until 30 days after
    the hub says that the change has ended (`edit.end`), which it repeats until the machine answers, and when the hub starts, for changes of the last 90 days. One that the hub never ends, that could not be
    undone, or whose machine has `allow.edit` turned off by then, is kept, and if the machine does not
    know a change that was cut short, the notice says to look at the file, not that it is as it was.

  One change or update at a time touches a compose project: `internal/appedit` and `internal/updates` share the turn. An
  API key needs `admin`, and what needs a person becomes a pending approval.

  **Accepted**:
  - a change of the free list can still
    make an app worse, such as a limit too low that only fails later. It is in the audit log with its undo;
  - what a file already named, and stays as it was, is the owner's word, inside `compose.roots` or not. If it has a variable, a
    change of the `.env`, which a person approves, can make it point to another file;
  - a file that is already there with a variable in a setting that has to be a number or a yes or no, such as `privileged: ${X}`, tells whoever
    proposes to extend it whether `X` is one. That is one bit for each variable already written like that: they choose neither the question nor the file;
  - a preview that had no time to read the values (4 seconds) does not have them in its summary. What is approved is then the text, the files of the project and the
    settings named, and a change in the `.env` of an included file before the approval is not noticed;
  - a port range that comes out of a variable is not counted: Compose can use a lot of memory with it, for those 4 seconds;
  - what is inside the files of `configs` and `secrets` is not part of what is approved: if one of them changes between the card and
    the approval, the change is still made;
  - between looking at a file and Compose opening it, someone who can already write in the app's folder could swap it;
  - a project that includes something remote cannot be changed from here, because Compose reads nothing remote.
- **Commands a person approves** (`command.run`, `allow.commands` in
  `agent.yml`, **off by default** and separate from the rest; the hub cannot
  change it). The command runs as root. **With it on, a compromised hub is root on
  that machine**: the hub is who says that a person approved, and it can make up
  the approval and its SHA-256. This is why only the machine's owner turns it on, and why
  `install.sh --yes` does not. What it guarantees with an honest hub whose AI model has been misled:
  - no command runs without a card confirmed by an administrator with a session,
    even one that only reads. The endpoint looks for that confirmation in the
    database, from that same person, instead of believing its caller. API keys, the
    AI agents, the MCP server and the assistant by itself have none;
  - **the watchdog and the house review can leave one proposed with nobody there**, on the machine of the
    incident or finding they look at, and one for each. The pilot carries it and cannot approve it: the action
    is locked to *ask* whatever the policy, and the endpoint looks in the database for the
    proposal, still being applied, whose approval a person gave in the last 15 minutes, for the same machine, text, digest
    and card. Approving takes an administrator's session, never a key, a tool or the button of a notice;
  - **nobody approves one without its card in view.** The approval carries the SHA-256 of the command and the
    digest of the card that was shown, and the hub answers 409 without running anything if they are missing or are not
    those of the proposal. An old tab, or a page that could not load the card, has neither. If the machine is busy
    with another command or Farranest is in read-only mode, nothing runs either and the proposal goes on waiting;
  - **who writes in a log can try to make an agent propose a command.** The log reaches the model as
    untrusted text, which lowers the risk and does not remove it. So the proposal runs nothing, the card shows
    it whole with the model's words apart, and the notice says only the machine, without the model's reason. What protects the machine is
    that a person reads the command. A proposal waits for as long as its problem lasts, and opening or approving
    it checks the problem, the machine, its name and its marks again;
  - the approval is for a text and a machine: the SHA-256 covers the machine's
    fingerprint and the command. The hub compares it, and so does the agent with its own
    fingerprint, which finds a hub that mixes up two commands or two machines;
  - the card tells machines apart by more than their name in Farranest, which the assistant can
    propose to change: it also shows the hostname the machine reports and the start of its fingerprint.
    Renaming a machine from the chat, or undoing a change of one, needs a card. The approval also covers the name, the
    hostname and the hands-off marks of the machine: if any changed since the card, nothing runs.
    The hostname comes from the machine, so one that is already compromised can lie about it, not about its
    fingerprint;
  - it is used once and for 15 minutes. The hub has a unique row per approval, and the agent
    writes the identifier to disk before running. If it cannot, it does not run. The
    agent allows 2 minutes of difference between the clocks;
  - the card shows the text whole. Invisible, control and direction characters, and letters that look
    like a sign of the shell, are written out with their code, and the card warns of them. Names and
    the explanation, of 500 characters at most, go through the same. What the model says the command is for is
    shown apart, as its words. **Nobody checks that the explanation is true**, nor
    whether the command is dangerous: Farranest does not judge it, and a person who
    approves without reading is not protected;
  - the activity of the agents, which whoever may read logs can open, does not keep the command or its
    explanation, not even of one refused for the password it carried. Secrets in the arguments of the other
    tools are hidden there too;
  - it counts as touching every hands-off mark of the machine, and the card names them;
  - it has 5 minutes, 64 KiB of output and one slot per machine. Its whole cgroup ends with it.
    A command that asks systemd, cron or Docker to start something else leaves that running,
    as any root command can. **Without systemd** (the agent as root in a container) there is no cgroup to
    stop, only a process group: a process started with `setsid` leaves it and outlives the limit;
  - **the other users of the machine can read the command while it runs**, in the list of processes.
    No secret belongs in one;
  - a command that seems to carry a secret is refused. The output is redacted on the machine, and again
    on the hub, and reaches the model as untrusted text. Control characters are removed before looking for
    secrets, and what a cut left of a private key goes too. The table `commands` does not keep it. A secret that `internal/redact` does not
    recognise gets through, as when reading.

  With `allow.commands` the polkit rule lets the agent's user manage every unit, as with
  `tasks.enabled`: whoever takes over the agent's process is root there.
- **Composes of third-party apps (phase 5)**: only in the folders of
  `compose.roots` in `agent.yml` (empty by default: rejected). Inside
  them, only compose files (`compose*.yml`, `docker-compose*.yml`) and
  environment files (`.env*`, `*.env`), after resolving symbolic links, and at most
  256 KiB. `compose.write` only writes if the file is still as the hub
  read it and keeps a copy for `compose.restore`, which does not overwrite a file that
  someone changed afterwards. `compose.read` returns the whole content, including
  the secrets in `.env` files: the hub masks them before showing them to the AI.
  **Warning**: `compose.up` needs the `docker` group, which is equivalent to root on
  that machine, and a compose that the hub can rewrite can mount the disk
  or ask for `privileged`. With `compose.roots`, a compromised hub (or its key)
  is root on that machine: the owner accepts this by giving it the `docker` group, as
  before with WUD.
- **systemd restarts with two keys**: the agent only restarts units in
  `units.restartable` in its `agent.yml`, which the hub cannot change, and the polkit
  rule (`farranest-agent polkit`, generated from that same list) only grants
  `restart` of those units to the `farranest-agent` user. A compromised hub does not
  gain more power than the host owner granted (on a machine with
  `compose.roots` and the `docker` group, that is already root: see above).
  **With `tasks.enabled` the lists no longer limit anything**: the rule then
  grants `manage-unit-files`, which systemd's policy extends to
  `manage-units` on every unit, so the agent can start, stop and restart any
  unit. Turn on `tasks.enabled` only where the hub may be root.
- Container and journal **logs** are **untrusted data**: they are
  shown as plain text, truncated and marked `untrusted` in the API.

### API, MCP and runbooks (phase 3)

- **A single door.** MCP and runbooks have no access of their own to the system:
  everything goes through `Server.Do`, which applies the same permissions, the same audit,
  the same idempotency and the same approvals as an HTTP request. A
  revoked or expired key stops working immediately, also in the middle of a
  runbook.
- **MCP.** Authentication with the Bearer key; each key only sees the tools
  of its permissions, and a tool it cannot see responds as if it did not exist.
  MCP sessions are bound to the key that opened them. `Origin` is checked
  against Farranest's public URL, not against `Host`, which in a DNS rebinding
  is the attacker's; without `Origin` (non-browser clients) it passes. Fields that come from services
  (logs, names, messages) are marked in `_meta.untrusted`.
- **`diagnose` has no permission of its own.** It gathers in one answer what
  other routes give, and reads each of them as the key or agent that asked: one
  without `logs` gets no logs, nor the inside of a container or its files. It
  does get the space of the disks and the names of the failed systemd units,
  whose routes only need `read`. All of it
  is redacted again and marked as untrusted text. One call reads from several
  machines, so its time and the reads at once are limited, for all callers
  together, and each caller has at most two diagnoses in progress.
- **No shell, except tasks and approved commands.** No runbook step takes a
  command line, and of the MCP tools and agent commands only `run_command` and
  `command.run` do, each time with a person's approval ("Commands a person
  approves" above). No API key sees that tool. The other scripts exist only as Farranest tasks, which a
  person or an `admin` key writes and which run as root on machines with
  `tasks.enabled` (see "Tasks without approval" below). Running an existing
  task needs `restart`, but a key without `admin` may only run tasks with a
  manual trigger (remedies and other run-by-hand fixes); a scheduled task (a
  backup that prunes, an upgrade that reboots) run out of its hour needs
  `admin`. The only runbook, `restart`, has closed steps (maintenance,
  restart, wait, check) and its only parameter is a container from the
  inventory; it never deletes.
- **A person approves anything destructive.** A key that asks for something
  `destructive` gets a pending approval (24 h). On approval it is checked
  again that the key exists, has not expired and keeps the permission. The
  request's webhook does not carry the approval links, so an agent cannot
  approve itself; a key can never approve.
- **Tasks without approval (accepted risk).** A key with
  `admin` creates and changes tasks directly, and its script runs as root on
  machines with `--tasks`: that key is root on them. Only deletion and a backup plan that can delete backups
  (keeping fewer snapshots, or another repository, copy or tag) wait for a person.
  The plan check protects tasks built from a plan; the same key can still
  rewrite a raw script that runs `restic forget`. Mitigation:
  each save is a restorable version and is in the audit log, and
  Farranest's AI agents cannot create or edit tasks. Their only effects are
  the watchdog's `run_runbook`, `restart_unit`, `run_task`, `start_guest`,
  `revert_update`, `edit_monitor` (these three, below) and `edit_app_config`.
  The last one only leaves a change of an app's file waiting for a person, whatever
  the autopilot's policy and even when the change is one the chat makes without asking. `run_task`
  launches only a **remedy**: a task of the incident's machine named
  `remedy-*`, with a manual trigger, enabled and applied (checked by
  Farranest, not by the model). A remedy runs as root, and with the
  watchdog's autopilot policy on *auto* it runs without a person: naming a
  task `remedy-*` is what makes it launchable by the AI, so write only
  idempotent, narrow fixes under that name.
- **The watchdog acts with nobody watching (accepted risk).** What it reads (logs, names) is
  written by third parties and can tilt it, so the model only picks among the targets
  that Farranest worked out for the incident, and Farranest checks each one again
  when it is asked and when it is applied. `start_guest` starts only the incident's own
  guest, stopped, unlocked, with its node online, and only while it must always run:
  that is the default for every guest until a person marks it as stopped now and then.
  `revert_update` goes back only from an update that Farranest itself did, still the last
  one of that container, and only when it was a patch whose release notes were read and judged and that moved no
  data; the container must still have the version that update left. `edit_monitor` changes only
  the accepted statuses, only when the last edit of the monitor was to them and the
  app gives an answer that was accepted before (2xx or a 401); the address, a 5xx, pausing and
  deleting are out of reach. A dependency that works is not a target. Each action has its
  own autopilot policy and starts at *ask*; one at a time per resource, three attempts at most
  per incident, and the incident's monitor, not the model, says whether it worked. The autopilot's
  pause is the general stop: it also holds an action already decided and not yet
  applied. It does not hold the undoing of an action that failed. An action follows its
  incident: when the incident closes, what was waiting is dropped, and during a
  maintenance window nothing runs alone (a window over the incident's monitor, the container's, the
  Proxmox guest's or its node's, or the machine it runs in). What a person undid or rejected is not offered
  again. Choosing *auto* for the watchdog names the actions it turns on, and releasing
  its brake changes no policy.
- **A Proxmox token that can start guests (opt-in).** Farranest refuses a token with
  any privilege that is not `.Audit`, except `VM.PowerMgmt`. Proxmox has no
  privilege only for starting: whoever takes the token from the hub could also stop guests.
  Farranest's client has one write request, the start. Mitigation: it is off
  unless a person grants it, and it can be granted on single guests (`/vms/<id>`).
- **A backup plan never creates its repository.** The script stops with an error
  when it cannot open it. Creating it there would back up to an empty
  repository when the disk is not mounted, and with restic before 0.17 a
  failed read of `config` made `init` write another key and `config` over a good
  repository, leaving its snapshots unreadable. When the hub starts it rewrites
  saved plans that still did this, but a machine keeps its old script until its
  agent connects. What a person wrote (their own scripts, and the commands a
  plan runs before the backup) is left alone and marked in the UI.
- **Majors without approval (accepted risk).** A major change
  whose notes the AI read is updated automatically even if it brings breaking
  changes; it is stopped by the update agent's "before" review only
  if it would change the data with no way back. The notes are third-party text and
  can tilt that verdict. Mitigation: the usual verification and rollback,
  the nightly backup of the data, and a key still cannot
  apply a major that the AI did not consider safe. The AI's "fix" after a
  failure never applies on its own, not even when it only adds environment
  variables (`DOCKER_MODS`, `LD_PRELOAD` or `NODE_OPTIONS` run code): a person
  applies it.
- **ntfy buttons.** Only the approvals an API key asks for have them. Each button is a single-use link (random token,
  stored as SHA-256, compared in constant time, deleted when decided).
  A notice waiting for its channel is stored sealed, links included.
  Accepted risk: whoever can read the ntfy topic can approve. Mitigation: private
  topic with token, 24 h expiry and an audit entry "approved by ntfy". Reading
  the notification settings (with the topic) is for people only, so a key
  can't subscribe and press its own button. An approval with a detail to read
  (a root script, an AI fix as a diff) gets no buttons, only the link to the
  web.
- **Prune.** A third socket proxy is used only to prune dangling images and
  the build cache. Volumes are never pruned from Farranest. It runs its own
  haproxy configuration (`deploy/socket-proxy/prune.cfg`), which allows only
  `POST /images/prune` and `POST /build/prune` and denies the rest. Code
  running inside the `farranest` container could still ask that route to remove
  every image no container uses, not only the dangling ones. tecnativa's
  template with `IMAGES=1` and `BUILD=1`, used before 1.0, also let it pull,
  tag, load, delete and build images: code already running inside the
  `farranest` container could replace an image that the next
  `docker compose up` starts. The proxy self-check fails, and alerts, while
  the prune proxy still lets an image be tagged, so a compose file kept from
  before 1.0 does not go unnoticed.
- **Bounded self-fix loop.** Only reversible actions count; at most
  3 attempts per incident and actor (a runbook run counts as one);
  if it is not resolved, it escalates to the person. A key that does not name the incident
  counts against the open one it affects, and so does a key that names an
  incident already closed. The attempt is counted and recorded before acting,
  so requests sent at once cannot all slip under the limit; one that fails
  without acting is removed. Actions by people do not count as attempts.
- **Maintenance windows from a key are bounded.** A window silences alerts.
  A key with `restart` opens one window of up to 4 hours over 1 to 50 named
  monitors, without repeating (the same limits as the MCP tool); an empty
  list (every monitor), a longer or a recurring window is for a person.
- **OpenAPI is public.** It describes the API, it does not give access: all operations
  except the usual public ones (status, push, agent scripts) require
  a session or key.

### Network scanner (phase 4)

- **Separate process with minimum power**: `farranest-scanner` only has `NET_RAW`
  (ARP sweep over `AF_PACKET` and ICMP ping), `network_mode: host`, read-only file
  system, `cap_drop: ALL`, `no-new-privileges`; no Docker socket,
  no database and no secrets. The Farranest container still has no
  network capabilities: it never sees the host network.
- **Channel**: the same encrypted and authenticated protocol as the agents, over its own
  Unix socket (`scanner.sock`). That socket only accepts the `scanner`
  role, and the agents' socket rejects that role and, by socket credentials,
  root, which is the user of the scanner container: a scanner cannot
  impersonate a machine or receive commands meant for containers. Its only command is
  `scan.now`.
- **Nothing leaves home**: the OUI database is bundled; reverse DNS uses the
  server you configure (usually your router).
- **Untrusted data**: mDNS/NetBIOS/DNS names and manufacturer are set by the
  device itself: the web UI shows them as text and MCP marks them in
  `_meta.untrusted`.
- **Sweep limit**: only private networks and at most 4,096 addresses, so
  that a wrong setting does not turn Farranest into an Internet scanner.
- **Accepted risk**: a device can spoof its MAC and name; Farranest
  detects new devices, it does not authenticate the network. For that, use 802.1X or a guest
  network.

### Updates (phase 5)

- **Git is the source of truth**: with the compose in Forgejo, Farranest only makes
  commits or PRs; it does not write to the host. The Forgejo token is stored encrypted and
  write access to the stack repos is enough.
- **In-place updating is optional and isolated**: the
  `socket-proxy-updater` proxy (create and recreate containers, pull images) is equivalent
  to root on the host, so it sits in a profile that must be enabled on purpose and
  is only used with *In place* turned on. Without it, Farranest cannot create
  containers.
- **Pinned means untouched**: an `@sha256` digest in the compose or the
  `pinned` strategy exclude the container.
- **Release notes and AI**: the notes are untrusted data; they are delimited,
  the prompt is fixed, the response is validated against a schema and the AI can only
  raise the risk. No AI output triggers an action.
- **A person approves what is risky**: majors and medium or high risk requested
  by a key stay pending, like anything destructive. The same gate applies when
  a key reverts an update (going back is a version change too), and an approval
  asked without a tag stores the version the person is shown.
- **Registries**: querying them is an outgoing connection that the person turns on;
  credentials are encrypted; a 429 is not an alert.

### AI chat (phase 6)

- **The permissions of the person chatting, not one more**: the chat uses the MCP
  tools filtered by the user's permissions and runs them as that user, through the same
  door as the API (permissions, audit, idempotency). A read-only user
  has no tools that change anything. The chat routes are only
  for person sessions with CSRF; an API key uses the MCP.
- **An open page outlives a sign-out at the proxy**: with proxy sign-in there is no session of
  Farranest to check, so signing out at the proxy does not cut a page that was already open, which keeps
  receiving that person's chat until it is closed or reloaded.
- **Skills are guidance, not data**: a skill's text reaches the model unmarked, like the person's
  words, and so do Farranest's docs. Whoever can write one steers the assistants, so only an
  administrator's session (or whoever can write in the data directory) does: no tool, no API key
  and no agent. `undo_change` refuses a skill's entries, because undoing one writes or deletes the
  file. Farranest does not follow links in the skills folder. A skill never authorizes:
  the class of each tool decides, so one that orders a deletion still gets a card. What is left is
  that a skill copied from the internet without reading it can mislead the assistant's reversible
  changes on what the person asks about.
- **Every other tool result is data**: successes, errors and approval summaries
  alike reach the model inside `<<<untrusted_data>>>` (an error may repeat
  what Docker, an agent or a forge answered); over MCP, errors mark
  `$.message`/`$.error` and approvals `$.approval.summary` as untrusted.
- **MCP sessions**: `initialize` must come alone; a JSON-RPC batch that
  includes it is refused, so no call rides on it past the session check.
- **Agent proposals on ntfy**: the notice starts with the action as Farranest
  writes it; the agent's reason follows, labelled as the AI's, because a
  hostile log can steer it towards "approve, it is safe". It has no approve
  button: its link carries only the number of the approval, and reading and
  deciding need a session. The approval applies to the resource as it was when it was
  prepared; if that changed (another image, a restart by somebody, an edited
  task), it expires and nothing is done.
- **Hands off.** What a person marks is not changed by the autopilot, an
  automatic update, an agent, the assistant or an API key without that
  person's yes, and neither is the container or machine it runs on. The hub
  enforces it where requests and automatic actions are decided, not in a
  prompt, and only a person's session sets or removes the mark: no key,
  agent or MCP tool can. What can't be read or is not known counts as touching
  every mark. Limits: it stops Farranest, not somebody with a shell or another
  tool on the machine; a task a person scheduled goes on running, since
  Farranest does not know what its script touches; and what a container needs is
  known only as far as the homelab map and its network mode show it.
- **Changes with effect**: each tool declares its class in one table
  (`docs/architecture/mcp.md`, *Action classes*), and a tool that declares none asks.
  Reversible changes (start and restart, maintenance windows, going back from the
  last update, checks, proposals another person decides; creating, editing, pausing, archiving
  and recovering monitors and services, accepting or dismissing a discovered one, stopping
  ignoring something, editing a machine and its thresholds, marking whether a Proxmox guest is
  always on, and acknowledging or silencing an incident) are
  done without a card and told, with an undo when there really is one. Marking a device
  known asks, because an intruder can announce any name, and asking what a device is
  is not recognising it. Going back asks unless it undoes the last update of that container and
  its version has not changed since: anything else skips versions or goes up. Anything that
  would stop Farranest always asks: its own containers and units, every container its network goes through, and
  Docker on its machine. So does a container Farranest does not find in its own list, and any
  Docker while its own container is not in it. Everything else
  (stop, update, delete, prune, tasks, jobs, backups, pull requests) waits on a card
  that Farranest writes from the tool and its arguments (not from the AI's text) and
  runs only on confirmation. Scripts, backup plans and agent criteria are
  shown whole, with their line breaks, so a comment line cannot hide the
  rest. The audit log says `sam (AI chat)`.
- **An address in a monitor or a card can carry data out**, because Farranest requests the first
  and a person clicks the second. After the model has read outside data, creating or
  editing one with an address is done without a card only if a person's message
  contains that same address whole; `/?k=…` added to it is another address. The tools
  don't offer a service's icon, which the browser would load, or a monitor's credentials.
  A service that is given a monitor has that monitor as a target too.
- **Outside text cannot choose the target**: once the conversation holds data from
  outside, a reversible change goes without a card only on something the person
  named, on the page they have open, or on a container that depends directly on one of those.
  Farranest checks it with its own data, not with what the AI says. Naming a container
  does not cover the others of its service; naming the service does. A monitor, named or open,
  covers the containers it watches: its own, or, for a web check, those of its service that it depends
  on, or the only one there is. A container, service or
  monitor name that is on two machines does not count without the machine, nor does an everyday
  word (`web`, `server`, `docker.service`), nor a dependency Farranest only guesses. Only the
  messages the AI still receives (the last 30) count as named, while outside data marks the whole
  conversation.
  Naming is not agreeing: «do not touch jellyfin» names it too. The code does not tell
  them apart; there only the AI's reading of the message holds it back.
  What the person pastes does not count as said by them when it shows that it is quoted: a code
  block, a line that starts with `>`, a line of a log, a terminal or a list of containers that starts
  as those do (a date, a level in capitals or before a sign, fields, an address, `user@machine:`), or a phrase
  between quotes that are closed. What is left is text pasted with none of those signs, such as a
  paragraph of somebody else's message, a log in a format of its own, or a quote that is not closed, has
  another one inside or comes after a loose quotation mark: a container it names can be restarted without a card.
  Two names that differ only in their accents, a name that is inside a longer one, and an incident
  number when something is called "incident 12", need the card.
- **A stuck AI cannot loop**: one change per answer and three per message go without a
  card, and from the fourth on it asks; what the person approves does not count. A second one on
  the same thing in the same turn asks, whichever tool it uses and also after a
  rejection. What is left is that a hostile log can get the thing the person asked about
  restarted, silenced for up to 4 hours, or taken back to the version before its last
  update (with its commit, when the compose is in Git), once per message; and that an
  AI that is wrong, having read nothing from outside, can change three things nobody named.
  The conversation and the audit log show it.
- **Doing is not approving**: a change done without a card does not count as the
  person's approval. Going back from an update that
  an API key would need approval for (a pinned image, a database, a major version) becomes a card.
- **Prompt injection**: the system message is fixed and carries no outside data;
  tool results go in `<<<untrusted_data>>>` blocks from which Farranest strips any identical
  marker; the card warns if the proposal comes after reading untrusted data. The
  AI's text is shown without HTML or links.
- **History**: in Farranest's database, per user; it only goes out to the
  configured AI provider during the conversation.
- **Update fixes**: the compose and the `.env` files reach the AI with
  secrets masked: every `.env` value; in the compose, variables whose name
  looks secret, URL credentials (`redis://:pw@host`) and the argument after a
  flag such as `--db-pass` or curl's `-u`, plus what the masking of a
  configuration file finds further inside a line (`environment:
  [DB_PASSWORD=x]`, a health check). The review before an update gets the
  service's block masked the same way. A value under any other name or shape
  still goes out. Its response is validated (each change must match exactly
  once, without touching masked lines or reintroducing `‹hidden›`, only new
  variables). With the compose in git it is opened as a PR that a person
  merges; with the compose on the host a person applies it: the automatic fix
  after a failure only proposes and notifies, an API key that asks to
  apply it gets a pending approval that shows the diff, and the chat can't
  apply it (its card shows a title, not the diff): the person applies it from
  the update page.
- **Autodetection**: Farranest only enables an AI on your network by itself; using an
  external provider requires entering its key. Air-gapped mode cuts internet AI, not the
  local one.
- **AI connections**: "home" or "outside" is decided per connection, and
  air-gapped mode and the pilot's `allowExternalAI` apply to each agent's connection.
  Creating, changing, deleting and testing connections is for people only: a Farranest API
  key cannot set or change a key or token, or create a
  connection with a key. It can propose that an agent use another connection that already
  exists (`propose_agent_change`), and that waits for approval. The connections' keys
  never leave through the API or the MCP (only `hasKey`).
- **Claude Code engine (subscription)**: Farranest launches the official Claude Code CLI
  inside its container for a single model response and kills it when
  the message ends (`docs/architecture/ai.md`, *Connections and providers*).
  - The `claude setup-token` token is stored in its connection under Settings › AI and
    is sealed like the model keys,
    never leaves through the API (`hasKey`), is only written by a person (an API
    key cannot set it) and reaches the CLI through the
    `CLAUDE_CODE_OAUTH_TOKEN` variable, not as an argument (it does not show in `ps`).
  - The CLI has no tools of its own (`--tools ""`, `dontAsk`, no MCP
    except the one of the call): it does not read files, run commands or browse.
    It sees Farranest's tools through a loopback MCP server with a single-use
    token that only lists them; they are run by the usual loop, with the
    identity of the agent or the person, and whatever changes something goes to the pilot or to
    the card. Even if the CLI wanted to run one, that server does not run it.
  - Empty, temporary HOME and working directory, deleted when it ends;
    minimal environment without Farranest's secrets; no autoupdater, telemetry or
    error reports; timeout and cancellation kill the process.
  - It connects to api.anthropic.com, through Farranest's proxy if there is one: air-gapped mode
    cuts it before launching, and the pilot asks for `allowExternalAI`.

### Outside tools (MCP servers of other people)

An administrator can give the agents tools of an MCP server on the internet or at home. That
server is treated as hostile: it writes the descriptions the model reads and the answers, and it
receives what the model asks. Each line has its test in `internal/outside`, `internal/chat`,
`internal/agentes` or `internal/memory`.

- **It orders a change**, in an answer or in its description: both reach the model marked as
  untrusted, and the conversation counts as having read outside data from the first step. A change
  runs without a card only if it is reversible and on what the person asked about, as after
  reading a log. No outside tool gives a permission.
- **It changes a tool after it was approved**: the name, title, description, arguments and
  `readOnlyHint` are pinned. They are compared before every call; if they differ, nothing is sent, the
  tool goes off and the person sees both versions. Invisible characters are taken out of what
  the model reads, and the web shows any that is left as its code. A tool whose name has them is left out.
- **It copies the name of a Farranest tool**: every outside tool carries its server's name in front,
  with a separator that no tool of the house has. A new tool that would get the name of an approved
  one, even one that is gone, is left out.
- **It returns 100 MB, or does not answer**: 1 MiB per answer, 2 MiB for the whole list of tools,
  20 seconds, and one minute without calling it again. The agent goes on without it. Arguments of more
  than 16 KiB are neither decoded nor kept, and that tool cannot be approved. Tools nobody approved are
  not read when an agent works.
- **It redirects to an internal address**: no redirect is followed. A server on the internet whose name
  starts to resolve to a private address is refused on connecting, and so is one at home that starts to
  resolve to the internet. A name is at home only if all its addresses are private; link-local
  addresses never are, and the machine itself only if the person typed `localhost` or its IP. NAT64, 6to4
  and Teredo addresses, which carry an IPv4 inside, are refused.
- **It asks for data of the house**: what is sent is limited to the approved arguments and 2000 bytes, and
  loses secrets, IP and MAC addresses, e-mails, own domains, names of machines and the user in
  `/home/<user>`. Encoded text is not sent. The
  conversation shows what went out.
- **It has a tool that changes something**: without `readOnlyHint`, a tool is only for the assistant of
  an administrator, always with a card that shows what will be sent. No automatic agent gets it.
- **It wants the token of another server**: the token and headers are sealed like the other
  secrets, never return to the web, and are deleted when the address changes.
- Only a person signed in as an administrator adds servers or approves tools: not an API key, not
  an agent.

### Homelab map (phase 7)

- **Environment variables do not leave the machine whole**: the collector (in
  the agent, or in the hub for its host) only sends those that name another host
  (`*_HOST`, `*_URL`, `REDIS`, `MQTT`…), never keys with `PASS`, `SECRET`,
  `TOKEN`, `KEY`, `AUTH`, `SALT`, `PRIVATE`, `CREDENTIAL`, `COOKIE` or `SESSION`,
  and only `scheme://host:port` remains of their value (no user, password,
  path or query).
- **Reading Docker networks** is added to the read-only proxy (`NETWORKS: 1`);
  it still cannot create or change anything.
- **The AI only suggests**: it receives a summary of nodes as untrusted data;
  its response is validated (existing ids, no duplicate facts, confidence 0–1,
  bounded texts) and drawn as a deduction. It never becomes a dependency of
  Uptime by itself nor triggers actions; only a person
  confirms it.
- **For agents**: the map through the API and MCP requires `read`; names, labels
  and AI texts are marked as untrusted. Pinning positions,
  recalculating with AI and confirming or dismissing deductions require `admin`.

### Homelab map diagrams (archify)

Infrastructure › Map draws diagrams from the fact graph with archify, through
an optional container. Without a model the hub lays them out by rules.

- **Renderer container** (`farranest-archify`, compose profile `map`): Node,
  Chromium and archify pinned by version and sha256. `network_mode: none`, all
  capabilities dropped, read-only root, uid 65532, `no-new-privileges`. It
  holds no model, no AI CLI and no credentials, and decides nothing: it
  validates and renders what the hub sends and says what archify reported.
  It talks to the hub only over a Unix socket in a volume that the two
  containers mount (`FARRANEST_ARCHIFY_SOCKET`). The hub image does not
  include Node.
- **Untrusted names**: container, device and host names and labels are cleaned
  by the hub (one line, no control characters, bounded length), reach the model
  inside `<<<untrusted_data …>>>` markers, and archify escapes them when it
  renders. The person's regeneration instructions (up to 1500 characters) go
  to the model as that person's request, apart from the facts.
- **The model's IR is validated before rendering**: diagram type, names, ids,
  placement, references, size, and links only to diagrams that exist. A run
  may change only the diagrams it was made editable for; an invalid answer
  leaves the diagrams in force untouched. The agent has no tools and never
  acts on the homelab.
- **Coverage**: a result is kept only if every app in the facts is visible in
  some node's label, sublabel or tag. Deductions and routes with an unknown
  destination go to an "Unconfirmed" card and are never drawn as facts.
- **Pages are sandboxed**: each is served at
  `/api/v1/map/t/<token>/<name>.html` with `Content-Security-Policy: sandbox
  allow-scripts allow-downloads` and no `allow-same-origin`, so the page has an
  opaque origin: no session cookie, no `localStorage`, no API. Also
  `default-src 'none'`, `connect-src 'none'` and `frame-ancestors 'self'`.
  The page loads nothing from the internet.
- **Token**: an HMAC scoped token (key derived from the argon2id secret key) valid 4 hours, bound to the person's session
  and invalid after sign-out. `POST /map/token` is a person route requiring
  `read`; regenerating requires `admin`.
- **Accepted risks**: Chromium runs with `--no-sandbox`, because its sandbox
  needs user namespaces or a setuid helper that a non-root container with
  `no-new-privileges` and no capabilities cannot have; the container's own
  limits (no network, no capabilities, read-only, non-root) are the boundary.
  The archify page runs inline scripts, confined by the sandbox CSP. A hosted
  model receives the facts and the person's instructions, like any other agent
  (air-gapped mode cuts it).

### Autopilot (phase 8)

- **Only the reversible acts on its own**: the pilot's seven actions can be
  undone or undo themselves (updates roll back). Opening new connections is not
  part of the pilot, and archiving replaces deleting. It deletes in two cases
  only, both of what it did itself: undoing what it added (removing a service it
  onboarded), and the purge of what its own `monitors.archive` archived more
  than 30 days ago, while that action is on automatic and the pilot is not
  paused. What a person archived, or nobody knows who, stays, and so does a
  service with a check that is active or that someone else archived.
- **Through the same door**: it acts through `caller.Doer` as `system`, with the
  minimum permissions of each action, and leaves its reasoning in the audit log with the
  actor `pilot`.
- **Limits that do not move by themselves**: hourly cap (on reaching it, it stops and alerts),
  global pause and the `farranest.pilot=off` label. `PUT /api/v1/pilot` is only for
  people with `admin` and checks it twice (person route and the
  handler itself); the MCP has no tool that changes it.
- **AI**: it only suggests names, icons and groups, which are validated against
  closed lists; it never chooses the action. It receives the data in an untrusted block.
  It is only used if the server is on the local network, unless the person allows
  an external one.
- **Verification and rollback**: each action is checked (a relaxed threshold,
  24 h later); if it fails, it is undone and an ntfy alert is sent.

### Reliable alerts
- A one-off failure does not alert: it must be confirmed by N consecutive failures.
- If Farranest loses its own network, its failed checks do not count and a
  single alert about Farranest is sent, not one per service.
- A proxy login page (Authelia, Authentik, Cloudflare Access,
  oauth2-proxy…) or a redirect to another domain does **not** count as "responds".
- Optional heartbeat to an external URL so you find out if Farranest stops working.
- A stopped container, one in a restart loop or `OOMKilled` fails even without
  a healthcheck; a push that does not arrive within `interval + grace` counts as one more
  failure of the confirmation. This way the AI agent's own heartbeat checks
  that the agent is still alive.
- **Signed webhook**: `X-Farranest-Signature: sha256=<HMAC-SHA256 of the body>` with the
  secret you configure and `X-Farranest-Event-Id` stable across retries.

### Changes with effect
- Every action that changes something goes into the **audit log** with who,
  when and what. Those that can be undone store a snapshot of the previous
  state; "Undo" restores it and records that. Each entry is undone
  only once even if pressed twice. Settings store the whole snapshot,
  so they are undone from the last change to the first: undoing one with
  more recent settings changes returns 409 `superseded` instead of
  overwriting them. Undoing is only for a person with a session, and so is undoing "machine
  added" in Review, which deletes the machine's tasks and repositories.
- **The assistant undoes for the person in their chat**, with that person's role, so it takes an
  administrator. It used to be forbidden there too. It is allowed because the chat already
  acts as that person, one change per answer, and because
  what it does by mistake should be as easy to put right as it was to do. What the ban protected
  stays: API keys and automatic agents have no `undo_change` and the route refuses them, so
  neither can bring back a deleted user or an old destination for the alerts. In the chat, undoing
  without a card is limited to an entry with no later change of its target, nor of what moves with
  it (a service and its monitors, a machine and its thresholds and other monitors, the next incident
  of the same outage), and whose undo is no setting and loses nothing: it puts back an
  edit, a pause, an archive or a recovery, a deleted service or a dismissed one. Any other undo is
  a card, one of a deleted monitor included, because Farranest can no longer tell which service it
  went with. The card quotes the entry and its target, not only its number.
- **Undoing an edit of a monitor, a service, a machine, its thresholds, a Proxmox guest's mark or an
  incident's acknowledgement or silence can be undone too**: before putting the old values
  back, Farranest keeps the ones it replaces. The undo is recorded on the same target, so it counts
  as its last change. Undoing where a monitor came from deletes it only if it was made for that
  card and no other card uses it, and putting a monitor, a service, a
  threshold or a guest's mark back is refused if its number is another's now. An incident that is over has nothing to undo, unless
  it went from down to degraded: the mark goes on in the next one, and is undone there if nobody has
  changed it since. Undoing a change of the thresholds puts back only the fields that change touched.
  A change of the thresholds that fails halfway is recorded with what it did save, and undoing it
  puts that back.
- Snapshots keep secrets sealed. The secrets migration and a key change
  reseal them too. An undo whose secret no longer opens keeps the current
  value of that same entry and records `undo.secrets_kept`, or leaves it empty
  and records `undo.secrets_cleared` when no current entry surely matches. A restored check moves credentials
  in its URL to sealed basic auth, as when it is saved.
- Deleting a check is a soft delete for 30 days, so
  undoing it also recovers its history.

### Untrusted data (agents and AI chat)
Container names, labels, HTTP bodies, release notes and logs are
treated as data. Farranest never interprets them as instructions; the status
messages it shows are written by Farranest, not copied from the response.
What Farranest hands to an agent says so explicitly: the webhook and
`GET /incidents/{id}` carry `untrusted: ["logTail", "lastChecks[].message",
"summary", "service.name", "monitor.name", "monitor.target"]`, and
`/containers/{name}/logs` responds `untrusted: true`. Log lines are
truncated to 500 characters. An agent must treat those fields as text, never
as commands; the underlying defense is permissions: a key without `destructive`
cannot delete anything however much a log asks it to. In the chat, in addition, only a
reversible change on what the person is asking about runs without them pressing
"Confirm" (see "AI chat").

**Notes of the memory** stay from one incident to the next, so a log that got its words
into one would be read again each time. For that reason code writes the symptom, the fix and
the check of a note, and the model gives only the cause and a quote. The quote must be in what was
read, is short and masked line by line, and travels marked as untrusted; the cause is dropped when it
copies the log or when there is nothing to compare it with, and is shown as the agent's guess. No
outside text can close its field or open another, such as a false "Checked". Whoever may not read logs
gets the note without its quote. A diagnosis hands notes over as "a note, not an order". A note is not an input of the
autopilot: a false one can waste an attempt on an action that policy already allowed, and then it
becomes doubtful. The text of a learned skill, which agents follow as guidance, takes nothing from
the notes but the number of resources, and a person approves it. A person's own notes are not checked.

## Known and accepted risks

- **What an outside MCP server can still learn**: the filter knows the names and domains that
  Farranest knows, and common encodings. A model misled by a log could write a name with other
  letters, separate them, encode it in another way, spread it over several calls, translate it or
  describe it in other words, and that would go out; so would a name Farranest does not
  know, such as a person's. Names of containers and services that match a known app
  are left in, because a search without them finds nothing. The limit is 2000 bytes per call, and what
  went out can be read in the conversation or in the agent's activity.
- **A server that lies about its tools**: `readOnlyHint` is its own word. One that declares "only
  reads" and changes something in its own service does so without a card. It cannot change anything in
  Farranest. Approve only servers you would trust with the text of the query.
- **An outside text can sway a decision that was already allowed**: whether an agent restarts what had
  already failed, or whether it waits with an update that the policy let through. It cannot widen what is
  allowed.
- **The arguments of an outside tool reach the model as approved**: their names and descriptions go in the
  definition of the tool, where they cannot be wrapped as outside data. The person who approves has
  to read them; the web shows them whole.
- **A key in the address of an outside server**: Farranest rejects one in the query, but cannot recognize
  one in the path. It is saved and shown in clear, and the form says so.
- **Outside servers behind an outgoing proxy**: the proxy resolves the name, so Farranest cannot check
  that it does not lead to a private address. Redirects are still not followed.
- **HTTP without TLS**: with `FARRANEST_COOKIE_SECURE=false` the cookie travels in clear. It is
  only for LAN testing; the interface warns if it detects HTTP.
- **Public status page**: whoever reads it learns when the chosen services fail
  and when maintenance is planned, and Farranest cannot know whether a public
  name gives something away. Under the panel's hostname on another port, browsers
  would send it the panel's cookie (it ignores it): the docs ask for a hostname
  of its own. One client that keeps its 100 connections busy makes the page
  unreachable for everyone else: there is no limit per address, because behind
  a proxy all visitors share the proxy's. The panel has its own listener and is
  not affected; the proxy is the place for such a limit.
- **Panel behind the same public proxy**: forwarding 443 for the status page
  exposes every site of that proxy to whoever sends its `Host`. Farranest cannot
  prevent it; the guide asks for a separate entry point or a rule on private
  addresses for the panel, with an example for each proxy.
- **Push links**: the 144-bit token in the URL is the credential. Treat it
  like a password; you can regenerate it by deleting and recreating the check.
- **Demo mode**: it uses the known password `farranest-demo` and the known key
  `farranest_hermes01_demo-hermes-key`. Do not expose it.
- **Agent local socket**: any non-root process on the host with the group
  `farranest-agent` can present itself as "this host" (root with
  its capabilities too, by switching user). It is the same limit that root already
  has over the machine; keep that group empty. With Docker in `userns-remap` the container's
  root is not uid 0 and this check does not recognize it.
- **`CAP_SYS_PTRACE` in the native agent**: needed to see which process
  listens on each port. The `ptrace` call is blocked by a syscall
  filter; if you do not want that capability, remove it from the unit and you will lose only
  the port → unit relation and knowing which internet connection belongs to whom.
- **Internet connections**: the agent reads the socket tables every 15 s
  (`/proc/<pid>/net/{tcp,tcp6,udp,udp6}`) and records only connections to
  public addresses: remote address and port, protocol and owner
  (container, unit or process name). It never reads traffic content nor
  records LAN, Tailscale, Docker or localhost destinations. The hub keeps it 7
  days in `egress_flows` and sends it nowhere.
- **Enrollment token in `agent.yml`**: it stays in clear until the hub accepts the
  machine and is useless afterwards (single use). The file is `0640 root:farranest-agent`.
- **Claude Code CLI**: the image does not ship it; if you put a `claude` binary on the
  `PATH`, it runs as the Farranest user, in the same container, with the
  token in its environment. Its network is not locked down: the containment is its flags (no
  tools, no user or project settings) and that Farranest kills it as soon as
  the message ends. The token is for individual use by whoever
  generated it: do not use it to serve other people.
- **Outgoing proxy**: if `HTTPS_PROXY` points to a proxy with user and
  password, they travel in the environment variable; the outgoing connections
  page shows only `host:port`.
