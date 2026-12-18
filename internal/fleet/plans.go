package fleet

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/farravid/farranest/internal/agentproto"
)

// Backup plans (plan-copias-farranest.md, step 2): a backup task defined by what
// it saves. Farranest writes the task's script from the plan, so the script is the
// same engine for every plan and a plan change is reviewed as a script diff.

var planTag = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// sqliteCopies is where a plan's SQLite copies go before the backup.
const sqliteCopies = "/var/backups/farranest-sqlite/"

func cleanAbsPath(p string) bool {
	return strings.HasPrefix(p, "/") && !strings.Contains(p, "..") && !strings.ContainsAny(p, "\x00\r\n") && !strings.Contains(p, "//") && (p == "/" || !strings.HasSuffix(p, "/"))
}

func validatePlan(p *agentproto.BackupPlan) error {
	bad := func(m string) error { return ErrTaskInvalid{m} }
	paths := func(what string, l []string, max int) error {
		if len(l) > max {
			return bad(fmt.Sprintf("%s: máximo %d", what, max))
		}
		for _, x := range l {
			if !cleanAbsPath(x) {
				return bad(fmt.Sprintf("%s: «%s» no es una ruta absoluta", what, x))
			}
		}
		return nil
	}
	switch {
	case p.Repo <= 0:
		return bad("Elige el repositorio adonde va la copia")
	case !planTag.MatchString(p.Tag):
		return bad("La etiqueta admite minúsculas, cifras y guiones (máximo 40)")
	case len(p.Paths) == 0:
		return bad("Indica al menos una carpeta que copiar")
	case p.ReadDataOn < 0 || p.ReadDataOn > 7:
		return bad("El día de la comprobación completa va de 1 (lunes) a 7 (domingo), o 0 para ninguno")
	case p.ReadDataPct < 0 || p.ReadDataPct > 99:
		return bad("La parte que se lee va de 1 a 99 %, o 0 para todo")
	case p.PruneOn < 0 || p.PruneOn > 7:
		return bad("El día de la limpieza va de 1 (lunes) a 7 (domingo), o 0 para cada vez")
	case len(p.Before) > 4000 || strings.ContainsRune(p.Before, 0):
		return bad("Antes de copiar: máximo 4000 caracteres")
	case p.WaitLock != "" && (!strings.HasPrefix(p.WaitLock, "/run/lock/") || !cleanAbsPath(p.WaitLock)):
		return bad("El cerrojo que esperar es un fichero bajo /run/lock")
	}
	for _, n := range []int{p.Keep.Daily, p.Keep.Weekly, p.Keep.Monthly, p.Keep.Yearly} {
		if n < 0 || n > 1000 {
			return bad("Cuántas guardar va de 0 a 1000")
		}
	}
	if err := paths("Qué copiar", p.Paths, 50); err != nil {
		return err
	}
	if err := paths("Bases SQLite", p.SQLite, 20); err != nil {
		return err
	}
	if err := paths("Imprescindibles", p.Required, 50); err != nil {
		return err
	}
	if len(p.Exclude) > 100 {
		return bad("Excluir: máximo 100")
	}
	for _, x := range p.Exclude {
		if strings.TrimSpace(x) == "" || strings.ContainsAny(x, "\x00\r\n") {
			return bad("Excluir: un patrón por línea")
		}
	}
	return nil
}

// q quotes s for bash.
func q(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// PlanScript is the script a backup plan runs on machine.
func (f *Fleet) PlanScript(ctx context.Context, machine int64, p *agentproto.BackupPlan) (string, error) {
	if err := validatePlan(p); err != nil {
		return "", err
	}
	mid, repo, err := f.repoArgs(ctx, p.Repo)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && mid != machine) {
		return "", ErrTaskInvalid{"Ese repositorio no es de esta máquina"}
	}
	if err != nil {
		return "", err
	}
	return planScript(p, repo), nil
}

func planScript(p *agentproto.BackupPlan, repo agentproto.ResticRepo) string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("#!/usr/bin/env bash")
	w("# Lo escribe Farranest desde el plan de copia «%s»: se cambia el plan, no este script.", p.Tag)
	w("set -euo pipefail")
	w("export HOME=/root # la caché de restic, rclone.conf y las claves ssh de root")
	w("export RESTIC_REPOSITORY=%s", q(repo.URL))
	w("export RESTIC_PASSWORD_FILE=%s", q(repo.PasswordFile))
	b.WriteString("R=(restic")
	for _, o := range repo.Options {
		b.WriteString(" -o " + q(o))
	}
	w(")")
	w("TAG=%s", q(p.Tag))
	w(`log() { echo "[$(date +%%H:%%M:%%S)] $*"; }`)
	w("renice -n 10 $$ >/dev/null; ionice -c 3 -p $$ # que no estorbe a lo que corre en la máquina")
	w("")
	w(`[ -s "$RESTIC_PASSWORD_FILE" ] || { log "falta la contraseña del repositorio: $RESTIC_PASSWORD_FILE"; exit 1; }`)
	fd := 8
	for _, l := range []string{p.WaitLock, repo.Lock} {
		if l == "" {
			continue
		}
		w("exec %d>%s", fd, q(l))
		w(`flock -w 3000 %d || { log %s; exit 1; }`, fd, q(l+" lleva 50 min ocupado"))
		fd++
	}

	if p.Before != "" {
		w("")
		w(`log "antes de copiar"`)
		w("%s", strings.TrimRight(p.Before, "\n"))
	}

	required := append([]string{}, p.Required...)
	paths := append([]string{}, p.Paths...)
	exclude := append([]string{}, p.Exclude...)
	if len(p.SQLite) > 0 {
		copies := sqliteCopies + p.Tag
		w("")
		w("# SQLite en uso: en crudo puede salir una base corrupta. Se copia con su API")
		w("# de backup, se comprueba la copia y se guarda la copia.")
		w("COPIAS=%s", q(copies))
		w(`rm -rf "$COPIAS"`)
		w(`copiar_sqlite() {`)
		w(`  [ -f "$1" ] || { log "falta $1"; exit 1; }`)
		w(`  mkdir -p "$COPIAS$(dirname "$1")"`)
		w(`  python3 - "$1" "$COPIAS$1" <<'EOF'`)
		w(`import sqlite3, sys`)
		w(`src = sqlite3.connect(sys.argv[1], timeout=60)`)
		w(`dst = sqlite3.connect(sys.argv[2])`)
		w(`src.backup(dst)`)
		w(`ok = dst.execute("PRAGMA integrity_check").fetchone()[0]`)
		w(`if ok != "ok":`)
		w(`    sys.exit("integrity_check de %%s: %%s" %% (sys.argv[2], ok))`)
		w(`EOF`)
		w(`}`)
		w(`log "copias de SQLite"`)
		for _, db := range p.SQLite {
			w("copiar_sqlite %s", q(db))
			required = append(required, copies+db)
			for _, s := range []string{"", "-wal", "-shm", "-journal"} {
				exclude = append(exclude, db+s)
			}
		}
		w(`chmod -R go-rwx "$COPIAS"`)
		paths = append(paths, copies)
	}

	// A cloud repository through rclone (Proton, Drive) hangs and loses
	// packs.
	cloud := strings.HasPrefix(repo.URL, "rclone:")
	V := "" // runs a long restic command under the hang watchdog
	if cloud {
		V = "vigilado "
		w("")
		w("# rclone: cada variable solo la lee su tipo de remoto.")
		w("export RCLONE_PROTONDRIVE_REPLACE_EXISTING_DRAFT=true # Proton deja borradores a medio subir y el reintento choca con ellos")
		w("export RCLONE_DRIVE_USE_TRASH=false # lo que borra el prune, fuera de verdad")
		w("export RCLONE_DRIVE_CHUNK_SIZE=64M # Google para ~20 s cada trozo: con trozos grandes, menos pausas")
		w("REMOTO=%s", q(strings.TrimPrefix(repo.URL, "rclone:")))
		w(`# restic sobre rclone se cuelga a veces tras un 502 de Proton: sin conexiones`)
		w(`# ni error, para siempre. Colgado = el árbol de procesos mueve menos de 1 MiB`)
		w(`# en 10 min (aun colgado, renueva el bloqueo); se mata y se reintenta, y restic`)
		w(`# reaprovecha lo subido. Un fallo de verdad no se reintenta.`)
		w(`io_arbol() {`)
		w(`  local p s=0 todos=("$1") i=0`)
		w(`  while [ $i -lt ${#todos[@]} ]; do todos+=($(pgrep -P "${todos[$i]}" || true)); i=$((i+1)); done`)
		w(`  for p in "${todos[@]}"; do`)
		w(`    s=$(( s + $(awk '/^(rchar|wchar)/{t+=$2} END{print t+0}' "/proc/$p/io" 2>/dev/null || echo 0) ))`)
		w(`  done`)
		w(`  echo "$s"`)
		w(`}`)
		w(`vigilado() {`)
		w(`  local intento pid ult act quietos rc`)
		w(`  for intento in 1 2 3 4 5 6; do`)
		w(`    "$@" & pid=$!`)
		w(`    ult=$(io_arbol "$pid"); quietos=0`)
		w(`    while kill -0 "$pid" 2>/dev/null; do`)
		w(`      for s in $(seq 60); do sleep 1; kill -0 "$pid" 2>/dev/null || break; done`)
		w(`      kill -0 "$pid" 2>/dev/null || break`)
		w(`      act=$(io_arbol "$pid")`)
		w(`      if [ $(( act - ult )) -lt 1048576 ]; then quietos=$((quietos+1)); else quietos=0; fi`)
		w(`      ult=$act`)
		w(`      if [ "$quietos" -ge 10 ]; then`)
		w(`        log "colgado 10 min (intento $intento): lo paro y reintento"`)
		w(`        pkill -INT -P "$pid" 2>/dev/null || true; kill -INT "$pid" 2>/dev/null || true; sleep 30`)
		w(`        for p in $(pgrep -P "$pid"); do pkill -KILL -P "$p" 2>/dev/null || true; done`)
		w(`        pkill -KILL -P "$pid" 2>/dev/null || true; kill -KILL "$pid" 2>/dev/null || true`)
		w(`        break`)
		w(`      fi`)
		w(`    done`)
		w(`    wait "$pid" && return 0`)
		w(`    rc=$?`)
		w(`    [ "$quietos" -ge 10 ] || return "$rc"`)
		w(`    "${R[@]}" unlock || true`)
		w(`  done`)
		w(`  log "sigue colgándose tras 6 intentos"; return 1`)
		w(`}`)
		w(`# rclone+Proton deja a veces ficheros de 0 bytes dándolos por subidos, y`)
		w(`# restaurar falla. check los ve: 0 sano, 2 si ha quitado los dañados (hay que`)
		w(`# repetir la copia) y 1 si falla otra cosa. Se borran y se rehace el índice:`)
		w(`# «repair packs» con ficheros vacíos reintenta cada lectura durante horas.`)
		w(`comprobar() {`)
		w(`  local out rc ids id`)
		w(`  out=$(vigilado "${R[@]}" check 2>&1) && rc=0 || rc=$?`)
		w(`  [ "$rc" -eq 0 ] && { log "comprobación sin errores"; return 0; }`)
		w(`  ids=$(grep -oE '^restic repair packs .*' <<<"$out" | sed 's/^restic repair packs //' || true)`)
		w(`  if [ -z "$ids" ]; then log "la comprobación falla:"; grep -vE "NOTICE|rclone: " <<<"$out" | tail -5; return 1; fi`)
		w(`  log "comprobación: $(wc -w <<<"$ids") ficheros dañados; los borro y repito la copia"`)
		w(`  for id in $ids; do rclone deletefile "$REMOTO/data/${id:0:2}/$id"; done`)
		w(`  "${R[@]}" repair index`)
		w(`  return 2`)
		w(`}`)
		w(`# La copia que repite tras reparar vuelve a subir lo que faltaba y restic lo`)
		w(`# cuenta como error (3). Solo entonces vale: la comprobación de detrás decide.`)
		w(`tolerar_3() {`)
		w(`  local rc=$?`)
		w(`  if [ "${TRAS_REPARAR:-0}" = 1 ] && [ "$rc" -eq 3 ]; then log "3 tras reparar: ha vuelto a subir lo que faltaba"; return 0; fi`)
		w(`  return "$rc"`)
		w(`}`)
	}

	w("")
	w(`# Solo la primera vez: si el repositorio existe y no se lee, init falla y para.`)
	w(`"${R[@]}" cat config >/dev/null 2>&1 || { log "repositorio nuevo"; "${R[@]}" init; }`)
	w(`copia() {`)
	w(`  log "copia"`)
	b.WriteString(`  ` + V + `"${R[@]}" backup --tag "$TAG" --no-scan`)
	for _, x := range paths {
		b.WriteString(" \\\n    " + q(x))
	}
	for _, x := range exclude {
		b.WriteString(" \\\n    --exclude " + q(x))
	}
	if cloud {
		b.WriteString(" \\\n    || tolerar_3")
	}
	w("")
	if len(required) > 0 {
		w(`  # Lo que tiene que estar en cada versión, o la copia no vale.`)
		b.WriteString("  for f in")
		for _, x := range required {
			b.WriteString(" \\\n    " + q(x))
		}
		w("; do")
		w(`    "${R[@]}" ls latest --tag "$TAG" "$f" | grep -xF "$f" >/dev/null || { log "$f NO está en la versión nueva"; exit 1; }`)
		w("  done")
	}
	w(`}`)
	w(`copia`)
	if cloud {
		w(`rc=0; comprobar || rc=$?`)
		w(`if [ "$rc" -eq 2 ]; then`)
		w(`  TRAS_REPARAR=1 copia`)
		w(`  comprobar || { log "sigue dañado después de reparar"; exit 1; }`)
		w(`elif [ "$rc" -ne 0 ]; then exit 1; fi`)
	}
	prune := func(ind string) {
		w(`%slog "limpieza"`, ind)
		w(`%s%s"${R[@]}" prune`, ind, V)
		if cloud {
			// cleanup vacía la papelera de todo el remoto: en Drive se llevaría lo que la persona tiró a mano.
			w(`%sif rclone listremotes --long | grep -qE "^${REMOTO%%%%:*}:[[:space:]]+protondrive[[:space:]]*$"; then`, ind)
			w(`%s  rclone cleanup "${REMOTO%%%%:*}:" # Proton deja lo borrado en la papelera y cuenta en la cuota`, ind)
			w(`%sfi`, ind)
		}
	}
	k := p.Keep
	if k.Daily+k.Weekly+k.Monthly+k.Yearly > 0 {
		w("")
		w(`log "retención"`)
		// By tag, not by paths (restic's default): changing what a plan saves
		// must not leave its older snapshots outside the retention.
		b.WriteString(`"${R[@]}" forget --tag "$TAG" --group-by host,tags`)
		for _, x := range []struct {
			flag string
			n    int
		}{{"daily", k.Daily}, {"weekly", k.Weekly}, {"monthly", k.Monthly}, {"yearly", k.Yearly}} {
			if x.n > 0 {
				fmt.Fprintf(&b, " --keep-%s %d", x.flag, x.n)
			}
		}
		if p.PruneOn == 0 && !cloud {
			w(" --prune")
		} else {
			w("")
			if p.PruneOn > 0 {
				w(`if [ "$(date +%%u)" = %d ]; then`, p.PruneOn)
				prune("  ")
				w(`fi`)
			} else {
				prune("")
			}
		}
	}
	w("")
	readData, readLog := "--read-data", "comprobación completa"
	if p.ReadDataPct > 0 {
		readData, readLog = fmt.Sprintf("--read-data-subset=%d%%", p.ReadDataPct), fmt.Sprintf("comprobación del %d %% de los datos", p.ReadDataPct)
	}
	switch {
	case p.ReadDataOn > 0 && cloud:
		w(`if [ "$(date +%%u)" = %d ]; then`, p.ReadDataOn)
		w(`  log %s`, q(readLog))
		w(`  vigilado "${R[@]}" check %s`, readData)
		w(`fi`)
	case cloud: // comprobar already checked the structure
	case p.ReadDataOn > 0:
		w(`log "comprobación"`)
		w(`if [ "$(date +%%u)" = %d ]; then`, p.ReadDataOn)
		w(`  "${R[@]}" check %s`, readData)
		w(`else`)
		w(`  "${R[@]}" check`)
		w(`fi`)
	default:
		w(`log "comprobación"`)
		w(`"${R[@]}" check`)
	}
	if cloud {
		// Al final: antes de forget y prune, con la nube llena se saltaría justo lo que libera espacio.
		w(`# Freno: si se llena la nube, fallan todas las copias a la vez. Se avisa antes.`)
		w(`LIBRE=$(rclone about "${REMOTO%%%%:*}:" --json | python3 -c 'import json,sys; f=json.load(sys.stdin).get("free"); print(-1 if f is None else f//2**30)')`)
		w(`if [ "$LIBRE" -ge 0 ]; then`)
		w(`  log "${REMOTO%%%%:*}: $LIBRE GiB libres"`)
		w(`  [ "$LIBRE" -ge %d ] || { log "quedan menos de %d GiB libres en ${REMOTO%%%%:*}"; exit 1; }`, minFreeGiB, minFreeGiB)
		w(`fi`)
	}
	w(`log "hecho"`)
	return b.String()
}

// minFreeGiB: below it a cloud repository's backup fails, so the warning
// comes before every backup sharing the space fails at once (Proton: 510 GiB).
const minFreeGiB = 40

// withPlan writes d's script from its plan (nothing without one).
func (f *Fleet) withPlan(ctx context.Context, machine int64, d *agentproto.TaskDef) error {
	if d.Plan == nil {
		return nil
	}
	s, err := f.PlanScript(ctx, machine, d.Plan)
	if err != nil {
		return err
	}
	d.Script = s
	return nil
}
