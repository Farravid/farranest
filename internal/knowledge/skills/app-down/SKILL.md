---
name: app-down
description: An app, container or systemd unit that is down, killed (exit 137), hung, or restarting over and over.
---

Find the lowest thing that is broken and act on that one. Restarting what depends on it fixes nothing.

1. Read the failure: diagnose with the incident, the monitor or the container gives its error, the state of the app and of what it depends on, the log of the moment it failed, what changed before and earlier attempts. Only for what it says it could not read, or does not show: get_incident, list_containers, container_logs, unit_logs. Done when you can quote the line that explains the failure. If a neighbour is stopped, it is the cause: start that one and leave the app alone.
   If you have the tools that read inside a machine, use them for what is still missing: inspect_container (exit code, out of memory, Docker's own error when it could not start, output of the last health checks, network_mode), get_unit for a unit, search_container_logs or search_machine_logs for the moment it failed.
2. Match the evidence:

| Evidence | Cause | Fix |
|---|---|---|
| Its log names another container: "no such host", "connection refused" to a database or cache | That dependency is stopped | Start the dependency, then check the app |
| Stopped, exit 0 or 137 or 143, no error of its own in the log | Something stopped or killed it once | Start it, even if you don't know what stopped it: nothing says that it will fail again. Exit 137 means killed, not out of memory |
| The log, the monitor or inspect_container says out of memory | It needs more memory than its limit | A restart repeats it. Raise the limit in the compose file with edit_app_config, or name it and a higher value |
| Running, but every request times out; workers, pool or queue exhausted in the log | Hung | Restart it |
| It lost the network of the container it shares (network_mode) | The network container restarted | Restart the network container: its dependants go with it |
| Restarting in a loop, log says a variable, file, permission or port is wrong | Configuration | A restart repeats the error. Name the setting, the file and the value it needs: read_app_file shows the file (list_app_files gives its path), listening_ports who holds a taken port |
| "no space left on device" | Full disk | Make room first, then restart it: get_machine says which volume, folder_sizes what fills it |
| It broke right after a new version | Update | Read the skill failed-update |
| Its log is healthy and the monitor gets an answer the app gives on purpose, such as a login (401) | The monitor expects another answer | edit_monitor with the expectedStatus that includes it. A 404, a new 403 or a 5xx is a failure of the app |
| Several apps of one machine at once | The machine or its network | get_machine; read the skill network-dns or proxmox |

3. Act once, passing incidentId when there is an incident. Container: run_runbook with runbook "restart" and the container as target: it also starts a stopped one. Unit: restart_unit. When the evidence says hung or stopped, call the tool: a restart that you only recommend, or say you asked for, leaves the app down.
4. Check: check_monitor on the app, not only on what you restarted. Done when it answers again. If it fails with the same error, go back to step 2 with the new log instead of restarting again.

edit_app_config changes one text of an app's compose file, `.env` or configuration, on a machine whose agent has `allow.edit`: read the file with read_app_file, give the smallest change, and Farranest checks the container and puts the old file back if it does not come up. A value shown as `‹hidden›` is a secret: it can't be changed from here. Without that tool or that permission, a person changes the file on the app's machine, in the compose project's folder, and applies it with `docker compose up -d`.
