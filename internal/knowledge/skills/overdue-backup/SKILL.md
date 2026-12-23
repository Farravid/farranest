---
name: overdue-backup
description: A backup that failed, is late, hangs, ends too soon, or has a locked or unreachable repository.
---

1. Look: get_job for its last good run and its next one, job_logs for the last run's first error, get_machine for whether the machine was on at that time. Done when you know when the newest good copy is from.
2. Match the evidence:

| Evidence | Cause | Fix |
|---|---|---|
| No run at its time, and the machine was off | It shuts down now and then | Not broken: run_job now, or a schedule that catches up |
| No run, and the machine was on | The timer is off or was changed | list_units for its timer |
| "repository is already locked" | A run that died left its lock, or another one is running | First that no backup is running; then check_repo with `unlock` |
| "unable to open config file", "no such file" on the repository | The disk is not mounted, or the network folder is missing | Mount it, then run it. Never create the repository again there |
| "wrong password", 401, "token expired" | The repository's access | The password file or the remote's sign-in, on the machine |
| "no space left" | The repository's volume | Retention in set_backup_plan; read the skill full-disk |
| It ends much sooner than usual, with success | It copied less: a path is empty or unmounted | Compare sizes with repo_snapshots |
| It takes hours more than usual | A first copy, a slow network or a check | Wait if its log still moves |

3. Launch it with run_job (a job of the machine) or run_task (a Farranest task) after the cause is fixed.
4. Check: get_job shows a good run, and repo_snapshots a snapshot of today. Done when the newest good copy is recent, not when the task merely started.
