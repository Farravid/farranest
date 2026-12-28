---
title: Prometheus metrics
description: Scrape monitors, machines, containers, updates, LAN devices, disk health and backups from Farranest into Prometheus.
---

Farranest can publish what it watches at `GET /api/v1/metrics`, in the Prometheus text exposition format, so you can keep long-term graphs in Prometheus, VictoriaMetrics or Grafana alongside Farranest's own pages.

The endpoint is off by default. While it is off, it answers 404.

## Turn it on

1. In *Settings → API & MCP*, turn on **Prometheus endpoint**. Only an admin can.
2. In *Settings → API keys*, create a key with only the `read` permission. A key with just `read` can't change anything in Farranest or in your homelab.
3. Save the token in a file Prometheus can read, for example `/etc/prometheus/farranest.key`, with nothing else in it.
4. Add a scrape job to `prometheus.yml` and reload Prometheus.

```yaml
scrape_configs:
  - job_name: farranest
    scheme: https
    metrics_path: /api/v1/metrics
    scrape_interval: 60s
    authorization:
      credentials_file: /etc/prometheus/farranest.key
    static_configs:
      - targets: ['farranest.home.arpa']
```

Prometheus sends the key as `Authorization: Bearer <token>`. A request without a key gets 401, and a key without `read` gets 403. Settings shows the same job, already filled in with your Farranest address.

Each scrape reads the database once for every monitor, so a 30 to 60 second interval is a good default.

## What it publishes

Every series is a gauge. Times are Unix seconds, durations are seconds, sizes are bytes and shares are ratios from 0 to 1.

| Metric | Labels | Meaning |
|---|---|---|
| `farranest_build_info` | `version` | Always 1 |
| `farranest_monitor_up` | `monitor_id`, `monitor`, `type` | 1 when the monitor is up or degraded, 0 otherwise. Not published while the monitor is `retired` or `off`, which are not outages |
| `farranest_monitor_status` | `monitor_id`, `monitor`, `type`, `status` | 1 for the current state (`up`, `degraded`, `down`, `unknown`, `maintenance`, `paused`, `off`, `retired`), 0 for the rest |
| `farranest_monitor_latency_seconds` | `monitor_id`, `monitor`, `type` | Latency of the last check |
| `farranest_monitor_uptime_ratio` | `monitor_id`, `monitor`, `type`, `window` | Uptime over `24h` or `30d` |
| `farranest_monitor_tls_expiry_timestamp_seconds` | `monitor_id`, `monitor`, `type` | When the TLS certificate expires |
| `farranest_machine_up` | `machine_id`, `machine` | 1 when the agent is reporting now, 0 when it is off or has gone quiet |
| `farranest_machine_status` | `machine_id`, `machine`, `status` | 1 for the current state (`up`, `degraded`, `down`, `off`) |
| `farranest_machine_cpu_usage_ratio` | `machine_id`, `machine` | CPU in use |
| `farranest_machine_load1` | `machine_id`, `machine` | One-minute load average |
| `farranest_machine_cpu_temperature_celsius` | `machine_id`, `machine` | CPU temperature |
| `farranest_machine_memory_used_bytes`, `farranest_machine_memory_total_bytes` | `machine_id`, `machine` | Memory |
| `farranest_machine_memory_pressure_ratio` | `machine_id`, `machine` | Share of the time some task waited for memory. Only from Linux machines whose kernel measures it |
| `farranest_machine_filesystem_used_bytes`, `farranest_machine_filesystem_size_bytes` | `machine_id`, `machine`, `mount` | Each filesystem the agent watches |
| `farranest_machine_containers` | `machine_id`, `machine`, `state` | Containers by Docker state (`running`, `exited`, `restarting`…, and `other`) |
| `farranest_machine_packages_pending` | `machine_id`, `machine` | System packages with an update |
| `farranest_machine_packages_security_pending` | `machine_id`, `machine` | Of those, security updates |
| `farranest_machine_reboot_required` | `machine_id`, `machine` | 1 when the system asks for a reboot |
| `farranest_container_updates_pending` | | Containers with a newer image not applied yet |
| `farranest_network_devices` | `known` | LAN devices, by whether you marked them as known |
| `farranest_network_devices_online` | | Devices that answered the last scan |
| `farranest_disk_smart_healthy` | `machine_id`, `machine`, `disk`, `disk_id`, `model` | 0 when the disk's own SMART verdict is failed |
| `farranest_disk_smart_status` | `machine_id`, `machine`, `disk`, `disk_id`, `model`, `status` | Farranest's judgement, which also watches counters such as reallocated sectors over time |
| `farranest_disk_temperature_celsius` | `machine_id`, `machine`, `disk`, `disk_id`, `model` | Disk temperature |
| `farranest_backup_last_run_timestamp_seconds` | `machine_id`, `machine`, `plan_id`, `plan` | When the backup job's newest finished run ended |
| `farranest_backup_last_run_success` | `machine_id`, `machine`, `plan_id`, `plan` | 1 when that run ended well |
| `farranest_backup_last_success_timestamp_seconds` | `machine_id`, `machine`, `plan_id`, `plan` | When the newest good run ended |

A machine whose agent is not reporting right now (switched off, or silent for three report intervals) publishes its state but no CPU, memory, filesystem, container or SMART readings, and neither does a machine whose monitor you paused: Farranest doesn't repeat a reading from before it went quiet as if it were current. A disk with no SMART reading in the last 6 hours is left out too. `disk` is the device (`/dev/sda`) and `disk_id` the model and serial, so a disk swapped in on the same device starts its own series. Archived monitors are left out.

### Labels stay bounded

Labels only take values from a fixed list (states, `window`, `known`) or name things Farranest watches: monitors, machines, their disks and filesystems, and backup jobs. LAN devices are only counted. Containers are counted by state on each machine, and a container with a monitor also appears through that monitor (`type="docker"`, `monitor` is the container's name), about a dozen series each. So the number of series grows with the number of monitors, not with anything else: when a container is removed, its monitor turns `retired`, and its series disappear once the monitor is archived (by you, or by the autopilot when it doesn't come back). Renaming a monitor or a machine starts a new series; the `monitor_id` and `machine_id` labels stay the same, so join on them in queries that span a rename.

## Example alerts

```yaml
groups:
  - name: farranest
    rules:
      - alert: BackupTooOld
        # Also fires for a job with no good run in the 90 days Farranest keeps.
        expr: >
          time() - farranest_backup_last_success_timestamp_seconds > 2 * 86400
          or (farranest_backup_last_run_success == 0 unless farranest_backup_last_success_timestamp_seconds)
        for: 1h
      - alert: FilesystemAlmostFull
        expr: farranest_machine_filesystem_used_bytes / farranest_machine_filesystem_size_bytes > 0.9
        for: 30m
```

Farranest already alerts on these itself (see [Notifications](../notifications/)); rules in Prometheus are for when you want them in Alertmanager too.
