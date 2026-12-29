# Backing up Farranest

Code: `internal/backup`.

`internal/backup`. A copy is `VACUUM INTO` a new file (consistent while the
hub writes), stamped with a `backup.meta` kv entry: format, version, newest
migration and a value sealed with `FARRANEST_SECRET_KEY`. The key is never in
the copy.

- `GET /api/v1/system/backup` (person-only, admin) builds the copy in the data
  directory and streams it. `backup.Auto` writes `farranest-auto-*.db` to
  `settings.selfBackup.dir` on a schedule and prunes only those files. A copy
  is `.farranest-auto.tmp` until it is whole, so a half one never counts.
- Restore is `farranest restore FILE`, with the hub stopped, never a route.
  The hub holds `flock` on `<data>/farranest.lock` (`store.Lock`) for its
  lifetime, and the restore refuses while the lock is held. It checks
  `PRAGMA integrity_check`, the stamp and format, that every migration in the
  copy is one this build knows (a newer schema is refused, an older one is
  migrated at the next start), and that the sealed value opens with the
  current key. The checks run on `.restore.db`, the copy inside the data
  directory that is then renamed into place, after removing the stamp and
  every session from it. The live database is kept as
  `farranest-before-restore-<ts>.db`: a stamped copy, or, when SQLite can't
  read it, the file moved aside with its `-wal`/`-shm`. The old `-wal`/`-shm`
  go before the rename, and the directory is fsynced after it. The hub
  removes leftover `.export-*.db` and `.restore.db` at start, under the lock.
