---
name: full-disk
description: A disk or volume that is full or filling up, or "no space left on device" and read-only errors.
---

Find what grew before freeing anything. Deleting data is always a person's decision.

1. Look: get_machine for every volume and its use, machine_metrics for whether it jumped or crept up, the log of the app that fails for the path it could not write. Done when you know the volume, the machine and since when it grows.
2. Match the evidence:

| Evidence | Cause | Fix |
|---|---|---|
| The root volume of a Docker machine, growing with each update | Old images and build cache | docker_prune, "images" or "builder"; a person approves it |
| One app's log written without limit | Log rotation is missing | `max-size` in the compose file's `logging`, on the machine |
| It jumped during a backup, import or download | A task left files behind | The task's own temporary folder; list_jobs shows what ran then |
| The backup repository's volume | Retention keeps too much | Read the skill overdue-backup |
| Free space, and still "no space left" | No inodes left, or a quota | Count files, not bytes, on the machine |
| "Read-only file system" | The disk failed, not full | machine_disks; back up before anything else |

3. If a remedy of that machine frees exactly this (list_tasks, names that start with "remedy-"), use run_task. Otherwise say what to clean, on which machine and path, and what is lost with it.
4. An app that stopped for lack of space needs a restart after there is room, not before: databases may need it to recover.
5. Check: get_machine shows the space back, and check_monitor passes on the app. Done when you also said what keeps it from filling again.
