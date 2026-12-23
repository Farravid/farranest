---
name: memory-limits
description: Out of memory (OOM) in the log or the monitor, a memory limit too low, or a machine without free memory.
---

First tell whose memory ran out: the container's limit or the machine's.

1. Look: get_monitor for an exit code 137 or the word OOM, list_containers for the restart count, container_logs for the last lines, machine_metrics with `mem,swap` around the time it died. Done when you can name the limit or the machine figure that was reached.
2. Match the evidence:

| Evidence | Cause | Fix |
|---|---|---|
| Killed by OOM while the machine had free memory | The container's own limit is too low | Raise the limit |
| Killed right after starting or on one heavy task, always the same | Its normal use does not fit | Raise the limit above that peak |
| Its memory climbs for hours or days until it dies | A leak | A restart buys time; look for an update with list_updates |
| The machine at its maximum, processes of several apps killed | The machine is full | Find the app that grew; raising a limit makes it worse |
| "heap out of memory", "OutOfMemoryError", container alive | The program's own setting | Its heap option, below the container's limit |
| Exit 137 and nothing says memory | Something stopped it once, from outside | Start it now, with step 3 of the skill app-down |

3. With a low limit, a restart ends the same way. The limit is changed on the machine, in the app's compose file (`mem_limit`, or `deploy.resources.limits.memory`), and applied with `docker compose up -d`. Give the service, the current limit, the new one and why: about half again over the peak you saw, and within what the machine has free.
4. Check: list_containers shows it running with no new restarts after the task that killed it, and check_monitor passes.
