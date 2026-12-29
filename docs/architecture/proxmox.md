# Proxmox VE

Code: `internal/proxmox`.

`internal/proxmox` reads one cluster through the API with a token (Settings ›
Proxmox VE, `settings.Proxmox`, secret sealed). No agent in the guests.

- **One request.** Every 30 s, `GET /cluster/resources` returns nodes, guests
  and storage together; the service keeps the answer and the `pve` monitors
  read that cache (`Service.Observe`), so there is no request per guest.
  Templates are left out. PBS backup contents would need one request per
  storage and node, so they are not read (the agent covers `vzdump`/PBS jobs).
  The exception is each guest's configuration, for its MAC addresses (see **Machines with an agent**): Proxmox has no request that returns them all.
  `readMACs` reads it once per new guest and again every `macsEvery`, at most
  `macsPerRead` requests per read, `macTimeout` each and `macsTimeout` in all,
  and only if some agent reports a MAC address. A guest that timed out makes
  the pass skip the rest of its node; one cut by the common limit is not
  postponed. Only a 403 is an answer ("the token may not see it"); any other
  error is asked again after `macsRetry` and leaves the addresses unknown.
  Another connection empties the cache. `GET /nodes/<node>/<kind>/<vmid>/config` needs `VM.Audit`.
- **Read-only token.** `GET /access/permissions` every 10 min and whenever
  URL, token ID or secret change (cached by those): any privilege that does not end in `.Audit` (PVEAuditor
  has only those) except `VM.PowerMgmt` makes the connection `refused`; nothing else is read. With `VM.PowerMgmt` (opt-in), `canStart` is true and
  `POST /proxmox/guests/{kind}/{vmid}/start` works: the client's only write.
- **TLS.** A pinned SHA-256 of the leaf certificate (chain and name not
  checked, because Proxmox's own certificate is self-signed for the node
  name), or a PEM CA, or the system roots. `https://` only.
- **Outbound.** Requests go through `outbound.Registry.DoWith` with a client
  from `NewClient` (the registry's proxy rules plus the TLS settings).
  Destination `proxmox`; optional (cut by airgap) only when the host is not
  `IsLocal`.
- **Monitors** (type `pve`, target `api`, `node/<name>`, `qemu/<vmid>`,
  `lxc/<vmid>`): node under the API, guest under its node, kept in step on
  every read (renames, migrations). `proxmox_objects` remembers each one's
  monitor, `power` (a guest stopped at first sight starts `intermittent`),
  `power_set` (a person chose it), `power_from` (the machine it follows:
  while nobody chose, a guest with the MAC address of a machine that a person
  marked `intermittent` is too, copies included, see `followed`; an agent's
  own `power` does not count, nor does it follow one when another machine that
  reports the address, even contested, is always on; each start goes to the
  audit log),
  `watch` (0 once a person deleted the monitor: not recreated), `rtime` (the
  guest's registration time, PVE 9.3+), `name` (for `api`, the URL),
  `parents` (the ones Farranest set; others are a person's and stay, see
  `mergeParents`) and the reads it has been missing. Stopped and
  `intermittent` → `host_off` (off); stopped with a `lock` → inconclusive;
  guest on an offline node, or missing from the read → inconclusive.
- **Forgetting** (`reconcile`, only after a read in state `ok`): a missing
  object's monitor is deleted after `forgetReads` reads and `forgetAfter`;
  its row stays, so power and `watch` survive if it comes back (a monitor
  deleted while missing sets `watch=0` too). A read without nodes where
  there were some changes nothing; one with nodes and no guests forgets the
  guests as usual (state `ok` means the token has `VM.Audit` on `/vms`).
  NoAccess on one guest or its pool does not show in the token's list of
  privileges (Proxmox leaves out paths without any), so before forgetting a
  guest `hidden` asks `GET /access/permissions?path=/vms/<vmid>`; one the
  token may not see starts its count again, and one it gets no answer about
  stays as it is and is asked about again after `forgetAfter` (10 s of asking
  per pass at most). A node that a guest of the read names counts as seen.
  Forgotten (`object.forgotten`) is the same count and time for every row,
  watched or not. The pass runs under its own 30 s (`ensureMonitors`), stops
  at the first database error, and deletes a monitor it created but could not
  record. A monitor, its open incidents and the change in its row are written
  in one transaction (`Engine.DeleteWith`): halfway, the next pass would take
  the deletion for a
  person's, or leave a monitor without a row. An object under a known ref is
  another one (row and monitor dropped, starts clean) when its `rtime`
  differs, or, without `rtime`, its name differs and either it had been
  forgotten or the API's URL changed.
- **Insufficient token.** Without `VM.Audit` on `/vms`,
  `/cluster/resources` leaves guests out; without `Sys.Audit` on `/nodes` it
  lists the nodes without CPU, memory and uptime. `Missing` looks at those two
  paths, propagated, never at `/`: an ACL on `/vms` replaces the inherited
  one, and Proxmox always reports both with what they inherit. Lacking either:
  state `insufficient`, the API monitor degraded, what is seen is checked,
  and `reconcile` does not run.
- **Machines with an agent** are linked by MAC address (`links.go`): one of
  the machine's interfaces has the address of one of the guest's `netN`. When
  several guests share it: the only one running, or with all stopped the one
  linked last (`proxmox_links.guest`), or the only one with the name. By name
  alone (machine name, host name or its first label) only if the addresses
  cannot tell: the guest's are unknown, or the machine reports none or only
  locally administered ones (a bridge's; Proxmox before 8.1 made its guests'
  the same way, and nothing tells them apart). What cannot be settled is not
  linked and is listed in `ambiguous`, with `by`: `mac` or `name` (several
  guests), `machines` (several machines with the guest's address), `contested`
  (linked to the machine that had the address first; others report it), `cards`
  (same name, other cards). While some guest's addresses are unread, a machine
  without a link keeps the parents it had, and a link by name does not replace
  them. The guest's, node's and API's monitors
  become parents of the machine's monitor (`envLocked` looks at direct
  parents only); `proxmox_links` records which parents Proxmox added, so
  parents set by hand survive each read, even one the link also wants. A
  `pve` parent that is `off` gives its children `Env.HostOff`, so a machine
  inside a VM stopped on purpose is off too. The UI shows the guest as a
  badge on the machine instead of a second row.
