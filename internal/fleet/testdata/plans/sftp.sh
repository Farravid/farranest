#!/usr/bin/env bash
# Lo escribe Farranest desde el plan de copia «example»: se cambia el plan, no este script.
set -euo pipefail
export HOME=/root # la caché de restic, rclone.conf y las claves ssh de root
export RESTIC_REPOSITORY='sftp:backup@192.0.2.10:/srv/restic'
export RESTIC_PASSWORD_FILE='/root/.restic/pass'
R=(restic -o 'sftp.command=ssh -i /root/.ssh/restic -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile=/root/.ssh/known_hosts -o StrictHostKeyChecking=yes backup@192.0.2.10 -s sftp')
TAG='example'
log() { echo "[$(date +%H:%M:%S)] $*"; }
renice -n 10 $$ >/dev/null; ionice -c 3 -p $$ # que no estorbe a lo que corre en la máquina

[ -s "$RESTIC_PASSWORD_FILE" ] || { log "falta la contraseña del repositorio: $RESTIC_PASSWORD_FILE"; exit 1; }
exec 8>'/run/lock/maintenance'
flock -w 3000 8 || { log '/run/lock/maintenance lleva 50 min ocupado'; exit 1; }

log "antes de copiar"
systemctl stop example

# SQLite en uso: en crudo puede salir una base corrupta. Se copia con su API
# de backup, se comprueba la copia y se guarda la copia.
COPIAS='/var/backups/farranest-sqlite/example'
rm -rf "$COPIAS"
copiar_sqlite() {
  [ -f "$1" ] || { log "falta $1"; exit 1; }
  mkdir -p "$COPIAS$(dirname "$1")"
  python3 - "$1" "$COPIAS$1" <<'EOF'
import sqlite3, sys
src = sqlite3.connect(sys.argv[1], timeout=60)
dst = sqlite3.connect(sys.argv[2])
src.backup(dst)
ok = dst.execute("PRAGMA integrity_check").fetchone()[0]
if ok != "ok":
    sys.exit("integrity_check de %s: %s" % (sys.argv[2], ok))
EOF
}
log "copias de SQLite"
copiar_sqlite '/srv/data/app.db'
chmod -R go-rwx "$COPIAS"

# Solo la primera vez: si el repositorio existe y no se lee, init falla y para.
"${R[@]}" cat config >/dev/null 2>&1 || { log "repositorio nuevo"; "${R[@]}" init; }
copia() {
  log "copia"
  "${R[@]}" backup --tag "$TAG" --no-scan \
    '/etc' \
    '/srv/data' \
    '/var/backups/farranest-sqlite/example' \
    --exclude '/srv/data/cache' \
    --exclude '/srv/data/app.db' \
    --exclude '/srv/data/app.db-wal' \
    --exclude '/srv/data/app.db-shm' \
    --exclude '/srv/data/app.db-journal'
  # Lo que tiene que estar en cada versión, o la copia no vale.
  for f in \
    '/etc/hostname' \
    '/var/backups/farranest-sqlite/example/srv/data/app.db'; do
    "${R[@]}" ls latest --tag "$TAG" "$f" | grep -xF "$f" >/dev/null || { log "$f NO está en la versión nueva"; exit 1; }
  done
}
copia

log "retención"
"${R[@]}" forget --tag "$TAG" --group-by host,tags --keep-daily 7 --keep-weekly 4 --keep-monthly 6
if [ "$(date +%u)" = 7 ]; then
  log "limpieza"
  "${R[@]}" prune
fi

log "comprobación"
if [ "$(date +%u)" = 7 ]; then
  "${R[@]}" check --read-data
else
  "${R[@]}" check
fi
log "hecho"
