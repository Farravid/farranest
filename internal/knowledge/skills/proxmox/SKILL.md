---
name: proxmox
description: A Proxmox VE node, VM or container (LXC) that is stopped, offline or unknown, or its connection failing.
---

Farranest starts a stopped guest with start_guest when get_proxmox says canStart. Everything else on Proxmox (stopping, resizing, unlocking) is done there, by a person.

1. Look from top to bottom: get_proxmox for the connection, the nodes, the guests and the storage; get_homelab_node for what runs inside a guest. The highest one that fails is the cause, the rest only follow. Done when you know which level it is.
2. Match the evidence:

| Evidence | Cause | Fix |
|---|---|---|
| API: token refused, or it can change things | The token | A PVEAuditor token, in Settings → Proxmox VE |
| API: certificate not trusted | It was renewed | Its new fingerprint, in Settings → Proxmox VE, after comparing it with the node's |
| Node offline, its guests unknown | The host is off or off the network | Power, cable or network of the host; nothing to restart in the guests. Once it is back, search_machine_logs with boot `previous` shows its last lines, if it has an agent |
| Guest stopped, node online, and it should run | It was shut down, or killed for lack of memory | start_guest. Without canStart, on the node: `qm start <id>` for a VM, `pct start <id>` for a container. machine_metrics of the host for its memory; if the host has an agent, search_machine_logs of its kernel names what was killed |
| Guest stopped, and it is used now and then | Not a failure | Mark it "Stopped now and then" in Infrastructure → Machines |
| Guest with a lock | A backup, snapshot or migration is running | Wait. If it ended long ago, `qm unlock <id>` |
| Guest running, its machine not reporting | The system inside hangs, or its agent or network | Its console in Proxmox |
| A storage almost full | Old backups, snapshots or disks | Free it in Proxmox: a full thin pool stops every guest on it |

3. An app inside a guest that runs is a normal failure: read the skill app-down.
4. Check with check_monitor on the guest and on one app inside. Done when both answer.
