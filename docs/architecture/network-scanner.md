# Network scanner

Code: `cmd/farranest-scanner`, `internal/scanner`, `internal/network`, `internal/oui`.

`farranest-scanner` runs with `network_mode: host`, `read_only`,
`cap_drop: ALL` plus `NET_RAW` only (ARP uses an `AF_PACKET` socket; ping is raw
ICMP). It runs as root inside its container because file capabilities do not
survive image layers reliably; with only `NET_RAW` and `no-new-privileges`,
root has no other power. No Docker socket, no database, no volumes except
`farranest-scanner`, a tmpfs volume it shares only with the hub (owner
65532, group root, mode `2770`, set by the compose file from the first
start). It does not mount the host's `/run/farranest`.

- It connects to `/run/farranest-scanner/scanner.sock` with the same `agentproto`
  channel (`Inventory.Role = "scanner"`); its own key lives only in memory.
  `scanner.sock` only accepts that role; agent endpoints refuse it.
- **Sweep** per subnet: ARP to every address, the kernel neighbor table, ICMP
  to what did not answer ARP. **Names**: reverse mDNS (unicast query to port
  5353 of each device), NetBIOS node status, reverse DNS with the configured
  server. Bounded parallelism, timeouts everywhere, at most 1022 hosts per
  subnet.
- **Vendor** from the bundled IEEE OUI database (`internal/oui`, regenerate
  with `go generate ./internal/oui`); it never queries outside. Locally
  administered MACs are `random: true`.
- Default subnets: the host's private IPv4 networks (larger than /22 are cut
  to the address's /24, with a warning), without Docker interfaces. Default
  interval 300 s.

In the hub (`internal/network`): devices keyed by MAC with IP history, best
name (mDNS > NetBIOS > DNS) and the person's own name, which wins. Online means
seen in the last two sweeps. The first full sweep is the **baseline**: those
devices are known. Every later new device is unknown: one notice (once per MAC;
low priority for random MACs) and an "Is it yours?" approval item; approving
marks it known. `muted` silences a device.

A **subnet added later** gets the same treatment (`subnets.go`): its first sweep
without an error that finds a device there marks the devices it had not seen as
known and sends one `subnet_added` notice with their number, plus an entry in
the review summary. Those devices and the list of subnets are saved in one
transaction. A device that was already unknown stays unknown, and one
inside a subnet that was already swept alerts as usual. The subnets swept so
far are in `kv` (`network_known_subnets`). One that leaves the settings leaves
the list, unless another one there overlaps it (the same network with another
mask), so putting it back makes it new again; when the scanner sweeps its own
networks (no subnets in the settings), one that disappears for a while stays. An
installation from before the list existed starts with what it had configured
and swept.

**Presence** (`presence.go`), after each sweep that found at least one device:
a device that missed the last two sweeps gets `away_since` (its last
sighting) and an `away` row in `device_events`; one seen again gets a `back`
row. A changed IP adds an `ip` row. A device with `watch` alerts
(`device.away`) once `away_since` is older than `Network.AwayMinutes` (30 by
default), and alerts `device.back` on return only if the absence alerted.
Both wait while a maintenance window over every monitor is open
(`Engine.MaintenanceAll`): a held return is kept in `back_pending` and goes
out when the window closes, or is dropped if the device leaves again first.
A sweep that reports `ARP on <cidr>` or `Ping on <cidr>` errors holds the
devices of those subnets that it missed (their count of missed sweeps does
not grow); an empty sweep, or one whose failed subnet cannot be read, holds
every device. Sweeps are ingested one at a time. Turning `watch` on for a device already away marks
that absence as alerted. Rows older than 90 days are deleted on each sweep;
`GET /devices/{mac}/timeline` folds the rest into present/away periods.
