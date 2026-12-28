#!/usr/bin/env bash
# Written by Farranest from the backup plan "example": change the plan, not this script.
set -euo pipefail
export HOME=/root # restic cache, rclone.conf and root's ssh keys
export RESTIC_REPOSITORY='rclone:remote:backups/example'
export RESTIC_PASSWORD_FILE='/root/.restic/pass'
R=(restic -o 'rclone.connections=2')
TAG='example'
log() { echo "[$(date +%H:%M:%S)] $*"; }
renice -n 10 $$ >/dev/null; ionice -c 3 -p $$ # stay out of the way of what runs on the machine

[ -s "$RESTIC_PASSWORD_FILE" ] || { log "repository password file missing: $RESTIC_PASSWORD_FILE"; exit 1; }
exec 8>'/run/lock/maintenance'
flock -w 3000 8 || { log '/run/lock/maintenance has been busy for 50 min'; exit 1; }
exec 9>'/run/lock/restic-remote.lock'
flock -w 3000 9 || { log '/run/lock/restic-remote.lock has been busy for 50 min'; exit 1; }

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

REMOTE='remote:backups/example'
# restic over rclone sometimes hangs after a remote error: no connections
# and no error, forever. Hung = the process tree moves less than 1 MiB
# in 10 min (even hung it renews the lock); it is killed and retried, and restic
# reuses what was uploaded. A real failure is not retried.
io_tree() {
  local p s=0 all=("$1") i=0
  while [ $i -lt ${#all[@]} ]; do all+=($(pgrep -P "${all[$i]}" || true)); i=$((i+1)); done
  for p in "${all[@]}"; do
    s=$(( s + $(awk '/^(rchar|wchar)/{t+=$2} END{print t+0}' "/proc/$p/io" 2>/dev/null || echo 0) ))
  done
  echo "$s"
}
watched() {
  local attempt pid last now idle rc
  for attempt in 1 2 3 4 5 6; do
    "$@" & pid=$!
    last=$(io_tree "$pid"); idle=0
    while kill -0 "$pid" 2>/dev/null; do
      for s in $(seq 60); do sleep 1; kill -0 "$pid" 2>/dev/null || break; done
      kill -0 "$pid" 2>/dev/null || break
      now=$(io_tree "$pid")
      if [ $(( now - last )) -lt 1048576 ]; then idle=$((idle+1)); else idle=0; fi
      last=$now
      if [ "$idle" -ge 10 ]; then
        log "hung for 10 min (attempt $attempt): stopping and retrying"
        pkill -INT -P "$pid" 2>/dev/null || true; kill -INT "$pid" 2>/dev/null || true; sleep 30
        for p in $(pgrep -P "$pid"); do pkill -KILL -P "$p" 2>/dev/null || true; done
        pkill -KILL -P "$pid" 2>/dev/null || true; kill -KILL "$pid" 2>/dev/null || true
        break
      fi
    done
    wait "$pid" && return 0
    rc=$?
    [ "$idle" -ge 10 ] || return "$rc"
    "${R[@]}" unlock || true
  done
  log "still hanging after 6 attempts"; return 1
}
# rclone sometimes leaves 0-byte files and counts them as uploaded, and
# restoring fails. check sees them: 0 healthy, 2 if it removed the damaged ones (the
# backup must be repeated) and 1 if anything else fails. They are deleted and the index rebuilt:
# "repair packs" with empty files retries every read for hours.
check_repo() {
  local out rc ids id
  out=$(watched "${R[@]}" check 2>&1) && rc=0 || rc=$?
  [ "$rc" -eq 0 ] && { log "check found no errors"; return 0; }
  ids=$(grep -oE '^restic repair packs .*' <<<"$out" | sed 's/^restic repair packs //' || true)
  if [ -z "$ids" ]; then log "the check fails:"; grep -vE "NOTICE|rclone: " <<<"$out" | tail -5; return 1; fi
  log "check: $(wc -w <<<"$ids") damaged files; deleting them and repeating the backup"
  for id in $ids; do rclone deletefile "$REMOTE/data/${id:0:2}/$id"; done
  "${R[@]}" repair index
  return 2
}
# The backup repeated after repairing uploads what was missing again and restic
# counts it as an error (3). Only then is it accepted: the check after it decides.
tolerate_3() {
  local rc=$?
  if [ "${AFTER_REPAIR:-0}" = 1 ] && [ "$rc" -eq 3 ]; then log "3 after repairing: it uploaded what was missing again"; return 0; fi
  return "$rc"
}

# A plan never creates its repository: what cannot be read may still exist.
"${R[@]}" cat config >/dev/null || { log "cannot open the repository, so nothing was backed up. Check that its disk is mounted, its password and the network. If it does not exist yet, create it in Farranest, under Automation > Backups"; exit 1; }
NO_SCAN=()
if restic backup --help | grep -e --no-scan >/dev/null; then NO_SCAN=(--no-scan); fi # restic 0.15 or newer
backup_run() {
  log "backup"
  watched "${R[@]}" backup --tag "$TAG" "${NO_SCAN[@]}" \
    '/etc' \
    '/srv/data' \
    '/var/backups/farranest-sqlite/example' \
    --exclude '/srv/data/cache' \
    --exclude '/srv/data/app.db' \
    --exclude '/srv/data/app.db-wal' \
    --exclude '/srv/data/app.db-shm' \
    --exclude '/srv/data/app.db-journal' \
    || tolerate_3
  # What must be in every snapshot, or the backup is worthless.
  for f in \
    '/etc/hostname' \
    '/var/backups/farranest-sqlite/example/srv/data/app.db'; do
    "${R[@]}" ls latest --tag "$TAG" "$f" | grep -xF "$f" >/dev/null || { log "$f is NOT in the new snapshot"; exit 1; }
  done
}
backup_run
rc=0; check_repo || rc=$?
if [ "$rc" -eq 2 ]; then
  AFTER_REPAIR=1 backup_run
  check_repo || { log "still damaged after repairing"; exit 1; }
elif [ "$rc" -ne 0 ]; then exit 1; fi

log "retention"
"${R[@]}" forget --tag "$TAG" --group-by host,tags --keep-daily 7 --keep-weekly 4 --keep-monthly 6
if [ "$(date +%u)" = 7 ]; then
  log "cleanup"
  watched "${R[@]}" prune
fi

if [ "$(date +%u)" = 7 ]; then
  log 'full check'
  watched "${R[@]}" check --read-data
fi
# Brake: if the cloud fills up, every backup fails at once. Warn before that.
FREE=$(rclone about "${REMOTE%%:*}:" --json | python3 -c 'import json,sys; f=json.load(sys.stdin).get("free"); print(-1 if f is None else f//2**30)' 2>/dev/null) || { FREE=-1; log "${REMOTE%%:*} did not say how much is free"; }
if [ "$FREE" -ge 0 ]; then
  log "${REMOTE%%:*}: $FREE GiB free"
  [ "$FREE" -ge 40 ] || { log "less than 40 GiB free on ${REMOTE%%:*}"; exit 1; }
fi
log "done"
