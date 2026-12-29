---
title: Back up and restore Farranest
description: Download a copy of Farranest's own database, schedule copies to a folder, and restore one with Farranest stopped.
---

Everything Farranest knows lives in one SQLite database in its data directory (`/data` in the container): monitors and their history, machines, incidents, settings, users, API keys and the audit log. *Settings → Backup and restore* makes copies of it. Only an admin signed in to the web can make or download one; an API key can't, whatever its permissions.

This page is about backing up Farranest itself. To watch the backups of your homelab, see [Backups](../backups/).

## What a copy holds

A copy is a single SQLite file made with `VACUUM INTO`. SQLite writes it from one consistent snapshot while Farranest keeps running, so it is never half-written. Copying `farranest.db` with `cp` while Farranest runs can give you a file that doesn't open.

The copy includes the settings and the images you gave to your services. Secrets in it (notification tokens, Git and registry tokens, AI keys, the OIDC client secret, the proxy secret) stay encrypted with `FARRANEST_SECRET_KEY`, and that key is **not** in the file. Keep the key with the copy, but not in the same place: a restore needs the same key, and refuses to run without it.

The [skills](../ai-skills/) you wrote are files, in the `skills` folder of the data directory. They are not in the copy: copy that folder too.

## Download a copy

In *Settings → Backup and restore*, choose **Download a copy**. The file is named `farranest-<date>-<time>.db`, with the time in UTC. Each download is recorded in the audit log.

## Automatic copies

Turn on **Automatic copies** and choose:

- **Folder**: an absolute path inside the container. If you leave it empty, Farranest uses `/data/backups`, which sits on the same volume as the database. That is fine for going back after a mistake, but not if the disk fails. Mount a volume from another disk and use that path:

  ```yaml
  services:
    farranest:
      volumes:
        - farranest-data:/data
        - /mnt/backup-disk/farranest:/backups
  ```

  The folder must be writable by the container's user (UID 65532).
- **Make a copy every**: from 1 to 720 hours. The default is 24.
- **Copies to keep**: from 1 to 365. The default is 7. Farranest only deletes its own automatic copies (`farranest-auto-*.db`). Other files in the folder are never touched.

The section shows when the last copy was made and how big it was, or why it failed. A failure is also written to the log.

## Restore a copy

Restoring replaces the whole database, so it runs with Farranest stopped, as a command:

```sh
docker compose stop farranest
docker compose run --rm --no-deps -v /path/to/farranest-copy.db:/restore.db:ro \
  farranest restore /restore.db
docker compose start farranest
```

`docker compose run` starts the same image with the same environment, so `farranest restore` uses the same data directory and `FARRANEST_SECRET_KEY` as the hub. Use the key of the Farranest that made the copy. On a new machine, that means setting it in `.env` before you restore.

Before it changes anything, the restore checks that:

1. Farranest is not running with that data directory. The hub holds a lock on it, and the restore stops if the lock is taken.
2. The file passes SQLite's `PRAGMA integrity_check`.
3. The file is a Farranest copy in a format this version reads.
4. The copy's schema is not newer than this Farranest's. A copy from a newer version is refused: update Farranest first. A copy from an older version is accepted, and Farranest updates the database the next time it starts.
5. The copy was made with the same `FARRANEST_SECRET_KEY`.

The checks run on a copy of the file inside the data directory, the same file that then takes the database's place. If any check fails, nothing is changed. If they all pass, the database being replaced is first saved as `farranest-before-restore-<date>-<time>.db` in the data directory. That file is a copy like any other, so you can restore it the same way to undo the restore. If the current database is too damaged for SQLite to copy (often the reason you are restoring), it is moved aside under that name as it is, together with its `-wal` and `-shm` files.

### After a restore

- Every session is closed: everyone signs in again.
- Users, passwords, two-step verification and API keys are the ones in the copy. A password changed after the copy was made goes back to the old one, and an API key revoked after the copy works again. Check *Settings → API keys* and revoke those keys again.
- The restored database no longer carries the mark of an export, so copying `farranest.db` by hand later doesn't give a file the restore accepts. Download a copy instead.

### Why not restore from the web

The web could take an upload and swap the database while Farranest runs. That would mean replacing a database the hub is still writing to, with the checks running inside the process whose data is being replaced. With the hub stopped, nothing writes during the swap, and the checks run before anything is touched. If the restore fails, the old database is still in place.
