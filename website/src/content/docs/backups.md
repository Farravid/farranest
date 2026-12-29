---
title: Backups with restic
description: See your backup jobs, plan restic backups and restore from a repository.
---

Farranest does not run a backup service of its own. It shows what your machines already do, and with the agent's `--tasks` option it can also schedule restic backups for you. Backup tasks need that option because they run as root.

## Backups it finds on its own

*Automation → Backups* lists each machine's backups and whether they succeed: a strip of the last 35 days (a day without a backup is a gap), how long each takes, how much each restic run adds to its repositories, and for Proxmox Backup Server the usage, deduplication and groups.

Farranest finds them without touching your scripts:

- systemd timers whose service mentions restic, borg, backup, snapshot, vzdump, kopia or rclone in its name or description;
- Proxmox VE `vzdump` jobs and PBS cleanup, prune and verify jobs.

Every job gets a monitor that alerts when it fails, when it does not run on time, when a backup ends much earlier than usual, or when it hangs. Farranest keeps the runs it has seen for a year, so a machine whose journal only goes back a few days loses no history. To add or remove jobs, or to enable the **Run now** button (off by default), edit `/etc/farranest/agent.yml` on the machine:

```yaml
jobs:
  backup: [nightly.service]            # in addition to the detected ones
  ignore: [restic-test*.service]
  runnable: [restic-photos.service]    # allow Run now
```

After changing `runnable`, regenerate the polkit rule and restart the agent. `farranest-agent jobs` prints what the agent would report.

```sh
sudo farranest-agent polkit -config /etc/farranest/agent.yml \
  | sudo tee /etc/polkit-1/rules.d/50-farranest-agent.rules
sudo systemctl restart farranest-agent
```

Backups that are not systemd timers can report with a [push check](../configuration/#watch-a-cron-job-or-a-backup).

## Restic plans

A plan runs restic on a machine's schedule. Create one with **New backup** on *Automation → Backups*; the machine's agent needs `--tasks`. It covers:

- paths and exclusions;
- consistent copies of live SQLite databases;
- retention (daily, weekly, monthly and yearly) with `forget` and `prune`;
- `check`, optionally reading part of the data;
- a hook that runs before the backup;
- a repository in a local folder, over SFTP, or on any remote rclone supports (S3, B2, Azure, Google Cloud Storage and others).

Plans run the restic installed on the machine. On Debian 12, whose restic is 0.14, they need Farranest newer than 0.1.0.

If a plan cannot open its repository, the run fails and nothing is backed up. Check that the disk is mounted, that the password file is right and that the machine reaches the repository.

Up to 0.1.0, plans created the repository when they could not read it. With an unmounted disk they backed up to an empty repository, and a brief network error could make a good repository unreadable. Farranest rewrites every plan that does this when it starts, and each machine gets the new script when its agent connects.

Farranest does not change scripts of your own, nor the commands that a plan runs before the backup. If one of them has `restic … || restic init`, *Automation → Tasks* shows a warning: take the `restic init` out. It does not detect a `restic init` inside an `if`.

### Save to several repositories

Under **Also copy to**, choose other repositories of the same machine. After each backup, Farranest copies the plan's snapshots there with `restic copy`. With one repository on another disk and one in the cloud, you keep three copies of your data, on two kinds of storage, one of them away from home. Copies need restic 0.14 or newer on the machine.

- Each copy is a job of its own on *Automation → Backups*, with its own alert. If a copy fails, the backup in the main repository is still good and its job stays green.
- The job's page shows, for each repository, when its newest good backup was made. If the machine's agent is too old to say what it copied, the job shows a warning until you update the agent.
- The plan's retention applies in every repository, to the snapshots with the plan's tag. Farranest checks a copy's repository first, and deletes nothing there if the check fails.
- A copy never creates a repository. If an external disk is not mounted, the copy fails and says so.
- You can restore from any of them, even if the main one is lost. Open the repository and choose the snapshot.

Copies start when the backup has ended well, and each one can take up to 20 hours. If the network fails in the middle of a copy, or the machine shuts down, the next one continues with what is missing.

Another plan can back up to a repository while a copy is being written there. Its backup is made as usual. Its retention and check need the repository to themselves, so they wait up to 30 minutes for the copy. After that they are left for the next backup, the log says so, and the run ends well. If the plan cleans up or reads all the data on a chosen day, that waits for the same day of the next week.

At the end of a copy, its check and cleanup also need the repository to themselves. They hold the repository's lock, if it has one, only during that time. A backup that arrives then waits up to 3 hours, and fails if they have not finished. A script of your own that writes to the same repository should use the repository's lock.

A copy does not lock the main repository. If another plan or a script of yours cleans that repository during a copy, the copy can fail; the next one continues.

The first copy takes every snapshot of the plan, so it can take long. Adding a repository changes nothing in the main one. If you remove a repository from the plan, the snapshots already there stay.

Before a copy or a plan that shares its repository with one, restic removes the locks of processes that no longer run on that machine. It recognizes them by the machine's name and the process number. If you also run restic in a container against the same repository, give the container a host name different from the machine's, so that its lock is respected.

Two SFTP repositories cannot be copied to each other when one of them has its own `sftp.command` option, because restic would use it for both. Put the key and the host in root's SSH configuration instead.

## Create a repository

*Automation → Backups* → **Add repository** → **Create a new one** runs `restic init` on the machine. It needs the agent's `--tasks` option and restic 0.17 or newer in `/usr/bin/restic`. Debian 12, Ubuntu 22.04 and Ubuntu 24.04 package an older one, and Farranest does not use a newer restic in `/usr/local/bin`: replace `/usr/bin/restic` with the [official binary](https://restic.readthedocs.io/en/stable/020_installation.html#official-binaries).

First create the file with the repository's password on that machine. The form shows the command: it generates a random password, prints it, and does not overwrite a file that already exists. Farranest only receives the path of the file.

:::caution
Keep a copy of the password outside the machine, for example in your password manager. Without it nobody can read the backups, and if the machine's disk fails the file is lost with it.
:::

Farranest creates the repository only when restic says there is none in that place. If there is one, it changes nothing and tells you to add it as an existing repository. If restic cannot tell, because the network fails or the password file is missing, it creates nothing and shows the error.

For a repository on an external disk or a network share, check that it is mounted first. Otherwise restic creates the repository in the empty folder where the disk should be. Farranest refuses to create one where it already has a repository on that machine, or at the same SFTP address from any machine.

Do not create the same SFTP repository from two machines at the same time. Farranest runs one creation at a time on each machine, but does not coordinate them between machines.

If a creation is cut short, the next attempt says that the folder has the keys of a repository but no readable config. Look in its `snapshots` and `data` folders before deleting anything: files there mean that it holds backups.

## Existing restic repositories

On *Automation → Backups*, **Add repository** → **It already exists** takes the repository URL and the path to its password file on that machine. The password never leaves the machine. Restic runs as root there, so this also needs the agent's `--tasks` option. From there you can:

- list the snapshots and see how much space the repository uses;
- check it (**Check repository**, which also removes locks a dead backup left behind). If it cannot look, because a backup holds the repository or the password is wrong, it says that instead of reporting errors in the repository;
- explore a snapshot. It shows the first 2,000 entries of each folder and says when a folder may have more;
- restore files into a new folder on that machine (`/var/restores`). Restores never overwrite what is already there.

## Backing up Farranest itself

Farranest does not back up its own database. Back up the `farranest-data` volume and `secrets/farranest_secret_key.txt`. Stop the container before copying, so the SQLite files are consistent.
