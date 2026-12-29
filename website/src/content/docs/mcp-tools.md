---
title: MCP tools
description: Every tool of Farranest's MCP server and the permission it needs.
---

These are the tools of the [MCP server](../mcp/). A key sees only the ones its permissions allow; where a tool names several permissions, one is enough. The assistant in Farranest uses the same tools with the permissions of the person who asks. Your MCP client shows the full description and the parameters of each.

## Read

| Tool | What it does | Permission |
|---|---|---|
| `check_monitor` | Check now | `read` |
| `diagnose` | Diagnose a failure | `read` |
| `get_agent_history` | An AI agent's history | `read` |
| `get_agent` | An AI agent | `read` |
| `get_approval` | An approval | `read` |
| `get_device_timeline` | A device's presence | `read` |
| `get_device` | A network device | `read` |
| `get_homelab_map` | Homelab facts | `read` |
| `get_homelab_node` | A map node | `read` |
| `get_house_review` | House review | `read` |
| `get_incident` | Incident context | `read` |
| `get_job` | A backup or update job | `read` |
| `get_machine` | A machine | `read` |
| `get_monitor` | A monitor | `read` |
| `get_pilot_digest` | Autopilot summary | `read` |
| `get_pilot` | Autopilot | `read` |
| `get_proxmox` | Proxmox | `read` |
| `get_repo` | A backup repository | `read` |
| `get_runbook_run` | A runbook run | `read` |
| `get_settings` | Farranest settings | `read` |
| `get_thresholds` | A machine's thresholds | `read` |
| `get_update_run` | An update run | `read` |
| `get_update` | An update | `read` |
| `homelab_changes` | Homelab changes | `read` |
| `list_agents` | Farranest AI agents | `read` |
| `list_ai_connections` | AI connections | `read` |
| `list_approvals` | Approvals | `read` |
| `list_audit` | Audit log | `read` |
| `list_backups` | Backups | `read` |
| `list_containers` | Containers | `read` |
| `list_devices` | Network devices | `read` |
| `list_discovered` | Discovered services | `read` |
| `list_ignored` | Ignored | `read` |
| `list_incidents` | Incidents | `read` |
| `list_jobs` | Everything scheduled | `read` |
| `list_machines` | Machines | `read` |
| `list_maintenance` | Maintenance windows | `read` |
| `list_monitors` | Monitors | `read` |
| `list_pilot_actions` | Autopilot actions | `read` |
| `list_repos` | Backup repositories | `read` |
| `list_review` | Review | `read` |
| `list_runbook_runs` | Runbook history | `read` |
| `list_runbooks` | Runbooks | `read` |
| `list_services` | Home services | `read` |
| `list_system_updates` | System packages | `read` |
| `list_tasks` | Farranest tasks | `read` |
| `list_units` | systemd units | `read` |
| `list_update_runs` | Update history | `read` |
| `list_updates` | Updates | `read` |
| `listening_ports` | Listening ports | `read` |
| `machine_disks` | Disk health | `read` |
| `machine_metrics` | Metrics history | `read` |
| `machine_packages` | A machine's packages | `read` |
| `machine_storage` | Mounts and free space | `read` |
| `monitor_history` | Monitor history | `read` |
| `read_knowledge` | Read a skill or the docs | `read` |
| `repo_snapshots` | A repository's snapshots | `read` |
| `search_knowledge` | Search the docs and skills | `read` |
| `search_units` | All systemd units | `read` |
| `uptime_summary` | Uptime summary | `read` |
| `container_logs` | Container logs | `logs` |
| `folder_sizes` | What takes the space | `logs` |
| `get_agent_call` | An AI agent call | `logs` |
| `get_unit` | A systemd unit | `logs` |
| `inspect_container` | Container detail | `logs` |
| `job_logs` | Job journal | `logs` |
| `list_app_files` | Configuration files of an app | `logs` |
| `machine_processes` | Processes | `logs` |
| `read_app_file` | Read a configuration file | `logs` |
| `search_container_logs` | Search a container's log | `logs` |
| `search_machine_logs` | Search a machine's journal | `logs` |
| `unit_logs` | Unit journal | `logs` |

## Act on containers, jobs and updates

Some of these wait for a person before they do anything. See [Destructive actions need a person](../mcp/#destructive-actions-need-a-person).

| Tool | What it does | Permission |
|---|---|---|
| `close_maintenance` | Close maintenance | `restart` or `admin` |
| `mute_incident` | Acknowledge or silence an incident | `restart` or `admin` |
| `open_maintenance` | Open maintenance | `restart` or `admin` |
| `restart_container` | Restart container | `restart` |
| `restart_unit` | Restart unit | `restart` |
| `run_job` | Run a job now | `restart` |
| `run_task` | Run a job now | `restart` |
| `start_container` | Start container | `restart` |
| `start_guest` | Start a Proxmox guest | `restart` |
| `stop_container` | Stop container | `restart` |
| `run_runbook` | Run runbook | `restart` or `update` or `admin` |
| `apply_update` | Apply update | `update` |
| `discard_update_fix` | Discard a proposed fix | `update` |
| `open_fix_pr` | Open the fix as a PR | `update` |
| `propose_update_fix` | Propose a fix for an update | `update` |
| `revert_update` | Revert update | `update` |
| `delete_monitor` | Delete monitor | `destructive` |
| `delete_service` | Delete service | `destructive` |
| `docker_prune` | Clean up Docker | `destructive` |

## Administer

| Tool | What it does | Permission |
|---|---|---|
| `adopt_job` | Propose moving a hand-made task to Farranest | `admin` |
| `browse_snapshot` | See what is in a snapshot | `admin` |
| `check_from_machine` | Check from a machine | `admin` |
| `check_repo` | Check a repository ("Doctor") | `admin` |
| `check_updates` | Check for updates | `admin` |
| `create_monitor` | Create monitor | `admin` |
| `create_service` | Add service | `admin` |
| `create_task` | Create a task | `admin` |
| `decide_discovered` | Accept or dismiss a discovered service | `admin` |
| `delete_task` | Delete a task | `admin` |
| `edit_app_config` | Change a configuration file | `admin` |
| `edit_machine` | Edit a machine | `admin` |
| `edit_monitor` | Edit monitor | `admin` |
| `edit_service` | Edit service | `admin` |
| `get_status_page` | Public status page | `admin` |
| `get_task_version` | A saved version of a task | `admin` |
| `get_task` | A Farranest task | `admin` |
| `mark_device_known` | Mark a device as known | `admin` |
| `mark_guest_power` | Mark whether a Proxmox guest must always run | `admin` |
| `propose_agent_change` | Propose a change to an agent | `admin` |
| `refresh_repo` | Re-read a repository | `admin` |
| `restore_agent_version` | Go back to a version of an AI agent | `admin` |
| `restore_from_repo` | Restore files from a backup | `admin` |
| `restore_task_version` | Go back to a version of a task | `admin` |
| `review_house` | Review the house now | `admin` |
| `scan_network` | Scan the network | `admin` |
| `scan_services` | Look for services | `admin` |
| `set_backup_plan` | Change a backup's plan | `admin` |
| `set_monitor_state` | Pause, archive or recover a monitor | `admin` |
| `set_service_state` | Archive or recover a service | `admin` |
| `set_task_script` | Change a task's script | `admin` |
| `set_thresholds` | Change a machine's thresholds | `admin` |
| `skip_update` | Skip a version | `admin` |
| `stop_ignoring` | Stop ignoring | `admin` |
| `undo_pilot_action` | Undo an autopilot action | `admin` |
| `update_task` | Change a task | `admin` |
| `get_self_backup` | Farranest's own copies | signed-in administrator |
| `run_command` | Run a command | signed-in administrator |
| `undo_change` | Undo a change | signed-in administrator |
