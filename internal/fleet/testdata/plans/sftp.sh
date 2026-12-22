#!/usr/bin/env bash
# Written by Farranest from the backup plan "example": change the plan, not this script.
set -euo pipefail
export HOME=/root # restic cache, rclone.conf and root's ssh keys
export RESTIC_REPOSITORY='sftp:backup@192.0.2.10:/srv/restic'
export RESTIC_PASSWORD_FILE='/root/.restic/pass'
R=(restic -o 'sftp.command=ssh -i /root/.ssh/restic -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile=/root/.ssh/known_hosts -o StrictHostKeyChecking=yes backup@192.0.2.10 -s sftp')
TAG='example'
log() { echo "[$(date +%H:%M:%S)] $*"; }
renice -n 10 $$ >/dev/null; ionice -c 3 -p $$ # stay out of the way of what runs on the machine

[ -s "$RESTIC_PASSWORD_FILE" ] || { log "repository password file missing: $RESTIC_PASSWORD_FILE"; exit 1; }
exec 8>'/run/lock/maintenance'
flock -w 3000 8 || { log '/run/lock/maintenance has been busy for 50 min'; exit 1; }

log "before backup"
systemctl stop example

# SQLite in use: a raw copy can be a corrupt database. It is copied with its API
# backup, the copy is checked and the copy is what gets saved.
COPIES='/var/backups/farranest-sqlite/example'
rm -rf "$COPIES"
copy_sqlite() {
  [ -f "$1" ] || { log "missing $1"; exit 1; }
  mkdir -p "$COPIES$(dirname "$1")"
  python3 - "$1" "$COPIES$1" <<'EOF'
import sqlite3, sys
src = sqlite3.connect(sys.argv[1], timeout=60)
dst = sqlite3.connect(sys.argv[2])
src.backup(dst)
ok = dst.execute("PRAGMA integrity_check").fetchone()[0]
if ok != "ok":
    sys.exit("integrity_check of %s: %s" % (sys.argv[2], ok))
EOF
}
log "SQLite copies"
copy_sqlite '/srv/data/app.db'
chmod -R go-rwx "$COPIES"

# A plan never creates its repository: what cannot be read may still exist.
"${R[@]}" cat config >/dev/null || { log "cannot open the repository, so nothing was backed up. Check that its disk is mounted, its password and the network. If it does not exist yet, create it in Farranest, under Automation > Backups"; exit 1; }
NO_SCAN=()
if restic backup --help | grep -e --no-scan >/dev/null; then NO_SCAN=(--no-scan); fi # restic 0.15 or newer
backup_run() {
  log "backup"
  "${R[@]}" backup --tag "$TAG" "${NO_SCAN[@]}" \
    '/etc' \
    '/srv/data' \
    '/var/backups/farranest-sqlite/example' \
    --exclude '/srv/data/cache' \
    --exclude '/srv/data/app.db' \
    --exclude '/srv/data/app.db-wal' \
    --exclude '/srv/data/app.db-shm' \
    --exclude '/srv/data/app.db-journal'
  # What must be in every snapshot, or the backup is worthless.
  for f in \
    '/etc/hostname' \
    '/var/backups/farranest-sqlite/example/srv/data/app.db'; do
    "${R[@]}" ls latest --tag "$TAG" "$f" | grep -xF "$f" >/dev/null || { log "$f is NOT in the new snapshot"; exit 1; }
  done
}
backup_run

log "retention"
"${R[@]}" forget --tag "$TAG" --group-by host,tags --keep-daily 7 --keep-weekly 4 --keep-monthly 6
if [ "$(date +%u)" = 7 ]; then
  log "cleanup"
  "${R[@]}" prune
fi

log "check"
if [ "$(date +%u)" = 7 ]; then
  "${R[@]}" check --read-data
else
  "${R[@]}" check
fi
log "done"
