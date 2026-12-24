---
name: overdue-backup
description: A backup that failed, is late, hangs, ends too soon, or has a locked or unreachable repository.
---

1. Look: diagnose with the monitor or the incident of the backup gives its last run, that run's log and whether its machine is on; get_job, its last good run and its next one. If the first error is missing, job_logs. Done when you know when the newest good copy is from.
2. Match the evidence:

| Evidence | Cause | Fix |
|---|---|---|
| No run at its time, and the machine was off | It shuts down now and then | Not broken: run_job now, or a schedule that catches up |
| No run, and the machine was on | The timer is off or was changed | search_units with type `timer`: whether it is on, its last run and its next. Turning it on is done on the machine |
| "repository is already locked" | A run that died left its lock, or another one is running | First that no backup is running; then check_repo with `unlock` |
| "unable to open config file", "no such file" on the repository | The disk is not mounted, or the network folder is missing | machine_storage says which: unmounted, or timeout when its server does not answer. Mount it, then run it. Never create the repository again there |
| "wrong password", 401, "token expired" | The repository's access | The password file or the remote's sign-in, on the machine |
| "no space left" | The repository's volume | folder_sizes for what fills it; if it is the copies, retention in set_backup_plan |
| It ends much sooner than usual, with success | It copied less: a path is empty or unmounted | Compare sizes with repo_snapshots |
| It takes hours more than usual | A first copy, a slow network or a check | Wait if its log still moves |

3. Launch it with run_job (a job of the machine) or run_task (a Farranest task) after the cause is fixed.
4. Check: get_job shows a good run, and repo_snapshots a snapshot of today. Done when the newest good copy is recent, not when the task merely started.
