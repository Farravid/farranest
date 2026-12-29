# Machines

Code: `internal/agent`, `internal/fleet`, `internal/containers`.

## Metrics

The agent samples every 10 s and sends aggregates every 30 s; the hub keeps
1 min / 15 min / 1 h.

| Metric | Linux | Windows |
|---|---|---|
| CPU, load, RAM, swap, uptime | `/proc` | `GetSystemTimes`, `GlobalMemoryStatusEx`, `GetTickCount64`; no load |
| Memory pressure | `/proc/pressure/memory`: growth of `some total` between samples | no |
| Disk usage and I/O per mount | `/proc/mounts`, `statfs`, `/proc/diskstats` | `GetDiskFreeSpaceEx` per fixed drive; no I/O |
| Network per interface | `/proc/net/dev` | `GetIfEntry2Ex`, physical interfaces that are up |
| Temperatures | hwmon | not measured: Windows has no API for them without a separate driver |
| NVIDIA GPU | NVML loaded at run time with `purego` | `nvml.dll`, only from System32 |
| AMD GPU | sysfs: busy %, VRAM and GTT, `gpu_metrics` v1–v3, hwmon power and temperature | no |
| Containers | local Docker API | no |
| systemd | D-Bus and `journalctl` | no |

AMD sysfs reads go through the SMU and **can hang**: each file is read in its
own goroutine with a 2 s timeout and at most one read in flight; after a
failure the file backs off exponentially (10 s to 10 min) and the metric is
sent as `null` with `stale: true`, never 0.

**Off is not down.** Each machine has `power: always | intermittent`, chosen at
enrollment from the SMBIOS chassis (desktop or laptop → intermittent). An
agent that says goodbye (its service stops, the machine shuts down, or Windows
suspends it) puts the machine `off` silently. The agent gives the goodbye and the
end of the connection 1.5 s, because Windows suspends about two seconds after its
warning; with a hub that does not answer it leaves anyway. One
that goes quiet: `intermittent` is `off` after 3 intervals; `always` is a
failure through normal confirmation (`machine_offline`). While an intermittent
machine has been silent more than 1.5 intervals, its children wait before
confirming, because its services stop before the silence makes it off.

## Containers and systemd units

- Container ids are `"<machineId>:<name>"`; a bare name is the hub's host.
- Live logs: `GET /api/v1/containers/{id}/logs/stream?q=` (SSE), filtered in
  the hub, lines cut to 2000 characters and marked untrusted.
- Start, stop and restart need the `restart` scope. `start` and `restart` open a
  3 min maintenance window for the container's monitors and their dependents,
  verify for up to 30 s and close it; `stop` opens a 7-day "stopped by hand"
  window that the next `start` closes.
- Farranest does not deploy or edit composes as part of container actions.
- New containers get a monitor whose parent is the machine's; a container not
  running when first seen starts with its monitor paused (probably a one-off).
- systemd: the agent watches units matching `units.match` in
  `/etc/farranest/agent.yml` (by default, those listening on a port and those
  `failed`). State over D-Bus, logs with `journalctl -u <unit> -o json` with
  fixed arguments. **Restart only units in `units.restartable`**, a list in the
  machine's own file that the hub cannot extend.

## Thresholds

Same state machine as Uptime, observing the average over a window:

| Metric | Default |
|---|---|
| CPU | > 90 % over 5 min |
| RAM | > 92 % over 10 min |
| Memory pressure | > 10 % over 10 min |
| Swap, only without memory pressure | > 50 % over 15 min |
| Disk per mount | > 90 % warning, > 97 % critical, 15 min |
| CPU / GPU temperature | > 90 °C over 3 min |
| GPU memory (VRAM + GTT) | > 95 % over 10 min |

The first report with memory pressure creates its threshold and removes the
swap one if it is still as Farranest made it (`replaceSwap`). The key
`fleet.memPressure:<machine>` in `kv` is written in the same transaction, so it
happens once. After an hour of reports without pressure (`pressureLost`; time
without reports does not count), an untouched pressure threshold is replaced by
the swap one and the key is deleted (`restoreSwap`), so pressure replaces swap
again if it returns. `Engine.Replace` moves dependents and maintenance windows
to the new threshold in that transaction.

## SMART

The agent runs `smartctl --scan-open -j` and per disk `smartctl -j -a -n
standby` every 5 min (fixed arguments, validated path, no shell); eMMC comes
from sysfs; virtual disks and sleeping disks are skipped. Health is decided on
the machine. SATA needs `CAP_SYS_RAWIO` and NVMe `CAP_SYS_ADMIN`, added by
`install.sh --smart` in a separate drop-in (the agent holds them too: an
accepted risk, see `docs/threat-model.md`); without them the agent reports the
missing permission instead of hiding the disk. The hub keeps the last reading
and a year of history (the last week whole, hourly before). One `smart`
monitor per disk: down if health failed or the NVMe spare is under its
minimum; degraded if a damage counter **rose** in the last 24 h, wear is over
90 %, or the last self-test failed. It alerts on what rises, not on what is
there, so an old CRC count from a bad cable does not keep the monitor red
forever. An NVMe temperature warning bit is only a warning, because some
firmware reports false readings.

## Egress observation

Every 15 s the agent reads socket tables of each network namespace and process
file descriptors and attributes each connection to a public address to its
container (cgroup), systemd unit or process. LAN, CGNAT (`100.64.0.0/10`),
Docker, loopback and link-local addresses are skipped. Reports go in `egress`
messages; the hub keeps 7 days and exposes them in the homelab facts. It is a
sample: a connection shorter than 15 s may be missed, so the UI says "not seen
leaving since…", never "cannot leave".
