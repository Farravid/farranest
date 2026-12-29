# Hub ↔ agent channel

Code: `internal/agentproto`, `internal/agent`, `internal/fleet/conn.go`, `internal/fleet/limits.go`, `internal/fleet/clamp.go`, `deploy/agent`.

- Remote agents open a WebSocket to `/api/v1/agent/ws`; the local agent uses a
  Unix socket under `/run/farranest/` and the scanner one under
  `/run/farranest-scanner/` (trust by file system permissions).
- **Enrollment.** The UI makes a one-time token (24 h) and install commands that
  carry the hub's public key. The agent creates its ed25519 pair and, over the
  network, never connects without the pinned hub key. The token travels in the
  first encrypted frame, after the hub proves its key. Without a token the
  machine stays pending with its fingerprint until a person approves. A known
  agent that shows up with another key is a new pending machine, not a
  replacement; its approval warns when it uses the name or hostname of an
  approved machine. The decision carries the fingerprint the person saw and is
  refused with 409 if the machine has another one by then: this host's own
  agent keeps its id when it is reinstalled with a new key. At most 20 wait at once, and one that has not tried
  again for 10 minutes gives up its place, along with its approval
  (`internal/fleet/limits.go`). The Machines page says when the list is full.
- **What one report can bring is limited**, also from an approved agent.
  Inventory texts keep 64 visible characters, 128 addresses and 32 features. In
  the other reports (`internal/fleet/clamp.go`) names keep 300 bytes and longer
  texts 4096, without control or text direction characters; maps keep 256
  entries and lists 1000, except disks (256), GPUs (64), runs of a job (500),
  pending packages and egress flows (10,000 each), SMART counters (64) and
  errors (100). A machine gets at most 2000 monitors on its own (the audit log
  says when it gets there), and a disk one SMART history row per minute. These
  are limits per report: the rows that history tables gather over time are
  bounded by the message rate and by retention, not by a total.
- **A cut list proves nothing missing.** When containers, units, jobs or disks
  reach their limit, the machine page says so, a container or a failed unit
  that is not in the list is inconclusive instead of gone or healthy, and the
  pilot archives nothing for a missing container.
- **One connection per machine, 10 messages per second.** A new connection
  closes the previous one, so an agent whose old connection is half closed gets
  back in. Above the rate (after a burst of 100) the hub waits before reading
  the next message, so what waits stays with the agent and not in the hub's
  memory. Answers to the hub and log streams don't count.
- **Addresses.** A machine holds its IPs and MACs until it has been silent for
  10 minutes, also after it says goodbye. Another approved machine that reports
  one of them meanwhile has it stored as contested: the map does not merge a
  scanned device by it. `contestedPart` says when only the IP or only the MAC
  is the other machine's: a cloned VM with an IP of its own still answers for
  that IP, and a machine with a card of its own is still linked to its Proxmox
  guest by it. Every dispute goes to the audit log, once per address.
  While two machines that are on report the same address, contested or not,
  neither becomes the parent of what the proxy sends there, whichever reported
  it first. A parent set automatically is removed then, and corrected when the
  address changes hands; one a person or the configuration file set stays. With
  every machine that reports it off, the last one seen is the parent. A machine
  that is off also stays as the parent while none reports the address, and any
  parent stays when the route goes by name. After those 10 minutes a
  claim can't be told apart from DHCP giving the address away, and an address
  nobody else reports is taken at face value. Two limits, both extra alerts
  and never silence: a machine that loses its address while it is on (its
  network interface goes down first) stops being the parent if a discovery pass
  runs before it goes off, and is the parent again when it reports the address;
  and on a computer with two systems, each with its agent and both with the
  same IP, the address is disputed until the system left behind has been silent
  for 10 minutes. Switched off before that, and for 10 minutes more, its
  services count as down.
- **Each connection**: ephemeral X25519 signed by both ed25519 keys, HKDF-SHA256
  session keys, ChaCha20-Poly1305 frames with a strict counter (a replayed,
  reordered or altered frame ends the session). Encrypted even behind TLS so an
  intermediate proxy never sees logs.
- **Closed commands.** The hub can only ask for `containers.{start,stop,
  restart,logs,stats}`, `units.{status,logs,restart}`, `compose.{read,write,
  restore,forget,up,snapshot,snapshot.restore,snapshot.forget}`, `jobs.run`,
  `tasks.{apply,inspect}`, `checks.run`,
  `restic.{snapshots,stats,ls,check,restore,init}` and
  `look.{logs,processes,disk,usage,units,unit,ports,container,files,file}`,
  which only read (`internal/agent/look*.go`; `fleet.Look*` on the hub, one
  function per read; `allow.look` in `agent.yml`), and `edit.{preview,apply,
  up,restore,end}`, which change an app's file (`allow.edit`, off by default).
  The only one that takes a command line is `command.run`, with `command.stop`
  (`allow.commands`, off by default): see
  [commands.md](commands.md). A test
  checks that `shell.exec`, `containers.exec` and similar are refused.
- **On Windows the agent only measures.** `agent.newFor` leaves out everything
  else and `Agent.Handle` refuses every command, whatever `agent.yml` says. On
  the hub, `mstate.measuresOnly()` makes `checks`, `look` and `edit` of that
  machine `unsupported`, so the web says why instead of asking for an update,
  and tasks and repositories are refused before they are saved.
- Install: the hub serves `/api/v1/agent/install.sh`, `/api/v1/agent/install.ps1` and
  `/api/v1/agent/download/{linux-amd64,linux-arm64,windows-amd64}` without a session. They
  hold no secrets; the token is in the command. So are the SHA-256 of the
  agents the hub ships (`--sha256`, `-Sha256` on Windows), with `--version` on a release and
  `--from-hub` on any other build. In a container the agent reads
  `FARRANEST_HUB`, `FARRANEST_HUB_KEY`, `FARRANEST_TOKEN` and `FARRANEST_NAME` when
  there is no `agent.yml`.
- The hub's own host gets a machine record before any agent connects
  (`FARRANEST_HOSTNAME` sets its name); the local agent attaches to it. Until an
  agent reports, Docker answering counts as the host being alive.
- A change to `internal/agent` reaches machines only when their agent is
  reinstalled.
