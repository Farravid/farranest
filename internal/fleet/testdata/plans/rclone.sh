#!/usr/bin/env bash
# Lo escribe Farranest desde el plan de copia «example»: se cambia el plan, no este script.
set -euo pipefail
export HOME=/root # la caché de restic, rclone.conf y las claves ssh de root
export RESTIC_REPOSITORY='rclone:remote:backups/example'
export RESTIC_PASSWORD_FILE='/root/.restic/pass'
R=(restic -o 'rclone.connections=2')
TAG='example'
log() { echo "[$(date +%H:%M:%S)] $*"; }
renice -n 10 $$ >/dev/null; ionice -c 3 -p $$ # que no estorbe a lo que corre en la máquina

[ -s "$RESTIC_PASSWORD_FILE" ] || { log "falta la contraseña del repositorio: $RESTIC_PASSWORD_FILE"; exit 1; }
exec 8>'/run/lock/maintenance'
flock -w 3000 8 || { log '/run/lock/maintenance lleva 50 min ocupado'; exit 1; }
exec 9>'/run/lock/restic-remote.lock'
flock -w 3000 9 || { log '/run/lock/restic-remote.lock lleva 50 min ocupado'; exit 1; }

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

REMOTO='remote:backups/example'
# restic sobre rclone se cuelga a veces tras un error del remoto: sin conexiones
# ni error, para siempre. Colgado = el árbol de procesos mueve menos de 1 MiB
# en 10 min (aun colgado, renueva el bloqueo); se mata y se reintenta, y restic
# reaprovecha lo subido. Un fallo de verdad no se reintenta.
io_arbol() {
  local p s=0 todos=("$1") i=0
  while [ $i -lt ${#todos[@]} ]; do todos+=($(pgrep -P "${todos[$i]}" || true)); i=$((i+1)); done
  for p in "${todos[@]}"; do
    s=$(( s + $(awk '/^(rchar|wchar)/{t+=$2} END{print t+0}' "/proc/$p/io" 2>/dev/null || echo 0) ))
  done
  echo "$s"
}
vigilado() {
  local intento pid ult act quietos rc
  for intento in 1 2 3 4 5 6; do
    "$@" & pid=$!
    ult=$(io_arbol "$pid"); quietos=0
    while kill -0 "$pid" 2>/dev/null; do
      for s in $(seq 60); do sleep 1; kill -0 "$pid" 2>/dev/null || break; done
      kill -0 "$pid" 2>/dev/null || break
      act=$(io_arbol "$pid")
      if [ $(( act - ult )) -lt 1048576 ]; then quietos=$((quietos+1)); else quietos=0; fi
      ult=$act
      if [ "$quietos" -ge 10 ]; then
        log "colgado 10 min (intento $intento): lo paro y reintento"
        pkill -INT -P "$pid" 2>/dev/null || true; kill -INT "$pid" 2>/dev/null || true; sleep 30
        for p in $(pgrep -P "$pid"); do pkill -KILL -P "$p" 2>/dev/null || true; done
        pkill -KILL -P "$pid" 2>/dev/null || true; kill -KILL "$pid" 2>/dev/null || true
        break
      fi
    done
    wait "$pid" && return 0
    rc=$?
    [ "$quietos" -ge 10 ] || return "$rc"
    "${R[@]}" unlock || true
  done
  log "sigue colgándose tras 6 intentos"; return 1
}
# rclone deja a veces ficheros de 0 bytes dándolos por subidos, y
# restaurar falla. check los ve: 0 sano, 2 si ha quitado los dañados (hay que
# repetir la copia) y 1 si falla otra cosa. Se borran y se rehace el índice:
# «repair packs» con ficheros vacíos reintenta cada lectura durante horas.
comprobar() {
  local out rc ids id
  out=$(vigilado "${R[@]}" check 2>&1) && rc=0 || rc=$?
  [ "$rc" -eq 0 ] && { log "comprobación sin errores"; return 0; }
  ids=$(grep -oE '^restic repair packs .*' <<<"$out" | sed 's/^restic repair packs //' || true)
  if [ -z "$ids" ]; then log "la comprobación falla:"; grep -vE "NOTICE|rclone: " <<<"$out" | tail -5; return 1; fi
  log "comprobación: $(wc -w <<<"$ids") ficheros dañados; los borro y repito la copia"
  for id in $ids; do rclone deletefile "$REMOTO/data/${id:0:2}/$id"; done
  "${R[@]}" repair index
  return 2
}
# La copia que repite tras reparar vuelve a subir lo que faltaba y restic lo
# cuenta como error (3). Solo entonces vale: la comprobación de detrás decide.
tolerar_3() {
  local rc=$?
  if [ "${TRAS_REPARAR:-0}" = 1 ] && [ "$rc" -eq 3 ]; then log "3 tras reparar: ha vuelto a subir lo que faltaba"; return 0; fi
  return "$rc"
}

# Solo la primera vez: si el repositorio existe y no se lee, init falla y para.
"${R[@]}" cat config >/dev/null 2>&1 || { log "repositorio nuevo"; "${R[@]}" init; }
copia() {
  log "copia"
  vigilado "${R[@]}" backup --tag "$TAG" --no-scan \
    '/etc' \
    '/srv/data' \
    '/var/backups/farranest-sqlite/example' \
    --exclude '/srv/data/cache' \
    --exclude '/srv/data/app.db' \
    --exclude '/srv/data/app.db-wal' \
    --exclude '/srv/data/app.db-shm' \
    --exclude '/srv/data/app.db-journal' \
    || tolerar_3
  # Lo que tiene que estar en cada versión, o la copia no vale.
  for f in \
    '/etc/hostname' \
    '/var/backups/farranest-sqlite/example/srv/data/app.db'; do
    "${R[@]}" ls latest --tag "$TAG" "$f" | grep -xF "$f" >/dev/null || { log "$f NO está en la versión nueva"; exit 1; }
  done
}
copia
rc=0; comprobar || rc=$?
if [ "$rc" -eq 2 ]; then
  TRAS_REPARAR=1 copia
  comprobar || { log "sigue dañado después de reparar"; exit 1; }
elif [ "$rc" -ne 0 ]; then exit 1; fi

log "retención"
"${R[@]}" forget --tag "$TAG" --group-by host,tags --keep-daily 7 --keep-weekly 4 --keep-monthly 6
if [ "$(date +%u)" = 7 ]; then
  log "limpieza"
  vigilado "${R[@]}" prune
fi

if [ "$(date +%u)" = 7 ]; then
  log 'comprobación completa'
  vigilado "${R[@]}" check --read-data
fi
# Freno: si se llena la nube, fallan todas las copias a la vez. Se avisa antes.
LIBRE=$(rclone about "${REMOTO%%:*}:" --json | python3 -c 'import json,sys; f=json.load(sys.stdin).get("free"); print(-1 if f is None else f//2**30)')
if [ "$LIBRE" -ge 0 ]; then
  log "${REMOTO%%:*}: $LIBRE GiB libres"
  [ "$LIBRE" -ge 40 ] || { log "quedan menos de 40 GiB libres en ${REMOTO%%:*}"; exit 1; }
fi
log "hecho"
