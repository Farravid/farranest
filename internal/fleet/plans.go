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

// Backup plans (step 2 of the backup-plans design): a backup task defined by what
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
			return bad(fmt.Sprintf("%s: at most %d", what, max))
		}
		for _, x := range l {
			if !cleanAbsPath(x) {
				return bad(fmt.Sprintf("%s: “%s” is not an absolute path", what, x))
			}
		}
		return nil
	}
	switch {
	case p.Repo <= 0:
		return bad("Choose the repository the backup goes to")
	case !planTag.MatchString(p.Tag):
		return bad("The tag allows lowercase letters, digits and hyphens (40 at most)")
	case len(p.Paths) == 0:
		return bad("Give at least one folder to back up")
	case p.ReadDataOn < 0 || p.ReadDataOn > 7:
		return bad("The day of the full check is from 1 (Monday) to 7 (Sunday), or 0 for none")
	case p.ReadDataPct < 0 || p.ReadDataPct > 99:
		return bad("The share of data read is from 1 to 99 %, or 0 for all of it")
	case p.PruneOn < 0 || p.PruneOn > 7:
		return bad("The day of the cleanup is from 1 (Monday) to 7 (Sunday), or 0 for every run")
	case len(p.Before) > 4000 || strings.ContainsRune(p.Before, 0):
		return bad("Before backing up: at most 4000 characters")
	case p.WaitLock != "" && (!strings.HasPrefix(p.WaitLock, "/run/lock/") || !cleanAbsPath(p.WaitLock)):
		return bad("The lock to wait for is a file under /run/lock")
	}
	for _, n := range []int{p.Keep.Daily, p.Keep.Weekly, p.Keep.Monthly, p.Keep.Yearly} {
		if n < 0 || n > 1000 {
			return bad("How many to keep is from 0 to 1000")
		}
	}
	if err := paths("What to back up", p.Paths, 50); err != nil {
		return err
	}
	if err := paths("SQLite databases", p.SQLite, 20); err != nil {
		return err
	}
	if err := paths("Required files", p.Required, 50); err != nil {
		return err
	}
	if len(p.Exclude) > 100 {
		return bad("Exclude: at most 100")
	}
	for _, x := range p.Exclude {
		if strings.TrimSpace(x) == "" || strings.ContainsAny(x, "\x00\r\n") {
			return bad("Exclude: one pattern per line")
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
		return "", ErrTaskInvalid{"That repository does not belong to this machine"}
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
	w("# Written by Farranest from the backup plan \"%s\": change the plan, not this script.", p.Tag)
	w("set -euo pipefail")
	w("export HOME=/root # restic cache, rclone.conf and root's ssh keys")
	w("export RESTIC_REPOSITORY=%s", q(repo.URL))
	w("export RESTIC_PASSWORD_FILE=%s", q(repo.PasswordFile))
	b.WriteString("R=(restic")
	for _, o := range repo.Options {
		b.WriteString(" -o " + q(o))
	}
	w(")")
	w("TAG=%s", q(p.Tag))
	w(`log() { echo "[$(date +%%H:%%M:%%S)] $*"; }`)
	w("renice -n 10 $$ >/dev/null; ionice -c 3 -p $$ # stay out of the way of what runs on the machine")
	w("")
	w(`[ -s "$RESTIC_PASSWORD_FILE" ] || { log "repository password file missing: $RESTIC_PASSWORD_FILE"; exit 1; }`)
	fd := 8
	for _, l := range []string{p.WaitLock, repo.Lock} {
		if l == "" {
			continue
		}
		w("exec %d>%s", fd, q(l))
		w(`flock -w 3000 %d || { log %s; exit 1; }`, fd, q(l+" has been busy for 50 min"))
		fd++
	}

	if p.Before != "" {
		w("")
		w(`log "before backup"`)
		w("%s", strings.TrimRight(p.Before, "\n"))
	}

	required := append([]string{}, p.Required...)
	paths := append([]string{}, p.Paths...)
	exclude := append([]string{}, p.Exclude...)
	if len(p.SQLite) > 0 {
		copies := sqliteCopies + p.Tag
		w("")
		w("# SQLite in use: a raw copy can be a corrupt database. It is copied with its API")
		w("# backup, the copy is checked and the copy is what gets saved.")
		w("COPIES=%s", q(copies))
		w(`rm -rf "$COPIES"`)
		w(`copy_sqlite() {`)
		w(`  [ -f "$1" ] || { log "missing $1"; exit 1; }`)
		w(`  mkdir -p "$COPIES$(dirname "$1")"`)
		w(`  python3 - "$1" "$COPIES$1" <<'EOF'`)
		w(`import sqlite3, sys`)
		w(`src = sqlite3.connect(sys.argv[1], timeout=60)`)
		w(`dst = sqlite3.connect(sys.argv[2])`)
		w(`src.backup(dst)`)
		w(`ok = dst.execute("PRAGMA integrity_check").fetchone()[0]`)
		w(`if ok != "ok":`)
		w(`    sys.exit("integrity_check of %%s: %%s" %% (sys.argv[2], ok))`)
		w(`EOF`)
		w(`}`)
		w(`log "SQLite copies"`)
		for _, db := range p.SQLite {
			w("copy_sqlite %s", q(db))
			required = append(required, copies+db)
			for _, s := range []string{"", "-wal", "-shm", "-journal"} {
				exclude = append(exclude, db+s)
			}
		}
		w(`chmod -R go-rwx "$COPIES"`)
		paths = append(paths, copies)
	}

	// A cloud repository through rclone can hang and lose packs.
	cloud := strings.HasPrefix(repo.URL, "rclone:")
	V := "" // runs a long restic command under the hang watchdog
	if cloud {
		V = "watched "
		w("")
		w("REMOTE=%s", q(strings.TrimPrefix(repo.URL, "rclone:")))
		w(`# restic over rclone sometimes hangs after a remote error: no connections`)
		w(`# and no error, forever. Hung = the process tree moves less than 1 MiB`)
		w(`# in 10 min (even hung it renews the lock); it is killed and retried, and restic`)
		w(`# reuses what was uploaded. A real failure is not retried.`)
		w(`io_tree() {`)
		w(`  local p s=0 all=("$1") i=0`)
		w(`  while [ $i -lt ${#all[@]} ]; do all+=($(pgrep -P "${all[$i]}" || true)); i=$((i+1)); done`)
		w(`  for p in "${all[@]}"; do`)
		w(`    s=$(( s + $(awk '/^(rchar|wchar)/{t+=$2} END{print t+0}' "/proc/$p/io" 2>/dev/null || echo 0) ))`)
		w(`  done`)
		w(`  echo "$s"`)
		w(`}`)
		w(`watched() {`)
		w(`  local attempt pid last now idle rc`)
		w(`  for attempt in 1 2 3 4 5 6; do`)
		w(`    "$@" & pid=$!`)
		w(`    last=$(io_tree "$pid"); idle=0`)
		w(`    while kill -0 "$pid" 2>/dev/null; do`)
		w(`      for s in $(seq 60); do sleep 1; kill -0 "$pid" 2>/dev/null || break; done`)
		w(`      kill -0 "$pid" 2>/dev/null || break`)
		w(`      now=$(io_tree "$pid")`)
		w(`      if [ $(( now - last )) -lt 1048576 ]; then idle=$((idle+1)); else idle=0; fi`)
		w(`      last=$now`)
		w(`      if [ "$idle" -ge 10 ]; then`)
		w(`        log "hung for 10 min (attempt $attempt): stopping and retrying"`)
		w(`        pkill -INT -P "$pid" 2>/dev/null || true; kill -INT "$pid" 2>/dev/null || true; sleep 30`)
		w(`        for p in $(pgrep -P "$pid"); do pkill -KILL -P "$p" 2>/dev/null || true; done`)
		w(`        pkill -KILL -P "$pid" 2>/dev/null || true; kill -KILL "$pid" 2>/dev/null || true`)
		w(`        break`)
		w(`      fi`)
		w(`    done`)
		w(`    wait "$pid" && return 0`)
		w(`    rc=$?`)
		w(`    [ "$idle" -ge 10 ] || return "$rc"`)
		w(`    "${R[@]}" unlock || true`)
		w(`  done`)
		w(`  log "still hanging after 6 attempts"; return 1`)
		w(`}`)
		w(`# rclone sometimes leaves 0-byte files and counts them as uploaded, and`)
		w(`# restoring fails. check sees them: 0 healthy, 2 if it removed the damaged ones (the`)
		w(`# backup must be repeated) and 1 if anything else fails. They are deleted and the index rebuilt:`)
		w(`# "repair packs" with empty files retries every read for hours.`)
		w(`check_repo() {`)
		w(`  local out rc ids id`)
		w(`  out=$(watched "${R[@]}" check 2>&1) && rc=0 || rc=$?`)
		w(`  [ "$rc" -eq 0 ] && { log "check found no errors"; return 0; }`)
		w(`  ids=$(grep -oE '^restic repair packs .*' <<<"$out" | sed 's/^restic repair packs //' || true)`)
		w(`  if [ -z "$ids" ]; then log "the check fails:"; grep -vE "NOTICE|rclone: " <<<"$out" | tail -5; return 1; fi`)
		w(`  log "check: $(wc -w <<<"$ids") damaged files; deleting them and repeating the backup"`)
		w(`  for id in $ids; do rclone deletefile "$REMOTE/data/${id:0:2}/$id"; done`)
		w(`  "${R[@]}" repair index`)
		w(`  return 2`)
		w(`}`)
		w(`# The backup repeated after repairing uploads what was missing again and restic`)
		w(`# counts it as an error (3). Only then is it accepted: the check after it decides.`)
		w(`tolerate_3() {`)
		w(`  local rc=$?`)
		w(`  if [ "${AFTER_REPAIR:-0}" = 1 ] && [ "$rc" -eq 3 ]; then log "3 after repairing: it uploaded what was missing again"; return 0; fi`)
		w(`  return "$rc"`)
		w(`}`)
	}

	w("")
	b.WriteString(openRepo)
	b.WriteString(noScan)
	w(`backup_run() {`)
	w(`  log "backup"`)
	b.WriteString(`  ` + V + `"${R[@]}" backup --tag "$TAG" "${NO_SCAN[@]}"`)
	for _, x := range paths {
		b.WriteString(" \\\n    " + q(x))
	}
	for _, x := range exclude {
		b.WriteString(" \\\n    --exclude " + q(x))
	}
	if cloud {
		b.WriteString(" \\\n    || tolerate_3")
	}
	w("")
	if len(required) > 0 {
		w(`  # What must be in every snapshot, or the backup is worthless.`)
		b.WriteString("  for f in")
		for _, x := range required {
			b.WriteString(" \\\n    " + q(x))
		}
		w("; do")
		w(`    "${R[@]}" ls latest --tag "$TAG" "$f" | grep -xF "$f" >/dev/null || { log "$f is NOT in the new snapshot"; exit 1; }`)
		w("  done")
	}
	w(`}`)
	w(`backup_run`)
	if cloud {
		w(`rc=0; check_repo || rc=$?`)
		w(`if [ "$rc" -eq 2 ]; then`)
		w(`  AFTER_REPAIR=1 backup_run`)
		w(`  check_repo || { log "still damaged after repairing"; exit 1; }`)
		w(`elif [ "$rc" -ne 0 ]; then exit 1; fi`)
	}
	prune := func(ind string) {
		w(`%slog "cleanup"`, ind)
		w(`%s%s"${R[@]}" prune`, ind, V)
	}
	k := p.Keep
	if k.Daily+k.Weekly+k.Monthly+k.Yearly > 0 {
		w("")
		w(`log "retention"`)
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
	readData, readLog := "--read-data", "full check"
	if p.ReadDataPct > 0 {
		readData, readLog = fmt.Sprintf("--read-data-subset=%d%%", p.ReadDataPct), fmt.Sprintf("check of %d %% of the data", p.ReadDataPct)
	}
	switch {
	case p.ReadDataOn > 0 && cloud:
		w(`if [ "$(date +%%u)" = %d ]; then`, p.ReadDataOn)
		w(`  log %s`, q(readLog))
		w(`  watched "${R[@]}" check %s`, readData)
		w(`fi`)
	case cloud: // check_repo already checked the structure
	case p.ReadDataOn > 0:
		w(`log "check"`)
		w(`if [ "$(date +%%u)" = %d ]; then`, p.ReadDataOn)
		w(`  "${R[@]}" check %s`, readData)
		w(`else`)
		w(`  "${R[@]}" check`)
		w(`fi`)
	default:
		w(`log "check"`)
		w(`"${R[@]}" check`)
	}
	if cloud {
		// At the end: before forget and prune, a full cloud would skip exactly what frees space.
		w(`# Brake: if the cloud fills up, every backup fails at once. Warn before that.`)
		w(`FREE=$(rclone about "${REMOTE%%%%:*}:" --json | python3 -c 'import json,sys; f=json.load(sys.stdin).get("free"); print(-1 if f is None else f//2**30)')`)
		w(`if [ "$FREE" -ge 0 ]; then`)
		w(`  log "${REMOTE%%%%:*}: $FREE GiB free"`)
		w(`  [ "$FREE" -ge %d ] || { log "less than %d GiB free on ${REMOTE%%%%:*}"; exit 1; }`, minFreeGiB, minFreeGiB)
		w(`fi`)
	}
	w(`log "done"`)
	return b.String()
}

// minFreeGiB: below it a cloud repository's backup fails, so the warning
// comes before every backup sharing the space fails at once.
const minFreeGiB = 40

// openRepo is how a plan opens its repository, and it never creates one. A
// repository that can't be read may be on a disk that isn't mounted, where init
// leaves an empty one that passes every check, or behind a passing network
// error, where the init of restic before 0.17 writes another key and config over the
// good one and its snapshots can't be read again. The log leaves the URL out:
// it can carry a password.
const openRepo = `# A plan never creates its repository: what cannot be read may still exist.
"${R[@]}" cat config >/dev/null || { log "cannot open the repository, so nothing was backed up. Check that its disk is mounted, its password and the network. If it does not exist yet, create it in Farranest, under Automation > Backups"; exit 1; }
`

// noScan skips the walk that only estimates the size for a progress bar.
// Debian 12 has restic 0.14, which stops at an option it doesn't know.
const noScan = `NO_SCAN=()
if restic backup --help | grep -e --no-scan >/dev/null; then NO_SCAN=(--no-scan); fi # restic 0.15 or newer
`

// openOrInit is what plans had in place of openRepo until 0.1.0.
const openOrInit = `# Only the first time: if the repository exists and cannot be read, init fails and stops.
"${R[@]}" cat config >/dev/null 2>&1 || { log "new repository"; "${R[@]}" init; }
`

// planScript010 turns a script of planScript into the one 0.1.0 wrote for the
// same plan.
var planScript010 = strings.NewReplacer(openRepo, openOrInit, noScan, "", `"${NO_SCAN[@]}"`, "--no-scan")

var initOnFailure = regexp.MustCompile(`(?m)^[^#\n]*(?:\brestic\b|\$\{R\[@\]\}).*\|\|.*\binit\b`)

// createsRepo: the script runs restic init when it can't read the repository.
func createsRepo(script string) bool { return initOnFailure.MatchString(script) }

// planWithoutInit is d with the script its plan gives now, when the saved one
// is exactly what 0.1.0 wrote; false leaves d as it is.
func (f *Fleet) planWithoutInit(ctx context.Context, machine int64, d agentproto.TaskDef) (agentproto.TaskDef, bool, error) {
	if d.Plan == nil || !createsRepo(d.Script) {
		return d, false, nil
	}
	s, err := f.PlanScript(ctx, machine, d.Plan)
	if err != nil || d.Script != planScript010.Replace(s) {
		return d, false, err
	}
	d.Script = s
	return d, true, nil
}

// dropPlanInit rewrites the saved plans that still have openOrInit: the agents
// run the saved script, so changing planScript alone doesn't reach them. Any
// other script with an init stays as it is and Task.CreatesRepo warns about it.
func (f *Fleet) dropPlanInit(ctx context.Context) {
	rows, err := f.taskRows(ctx, "")
	if err != nil {
		f.Log.Error("could not look for plans that create their repository", "err", err)
		return
	}
	for _, r := range rows {
		if !createsRepo(r.def.Script) {
			continue
		}
		d, ok, err := f.planWithoutInit(ctx, r.machine, r.def)
		if ok {
			_, err = f.UpdateTask(ctx, r.id, r.version, d, false, "system")
		}
		switch {
		case err != nil:
			f.Log.Error("could not rewrite a plan that creates its repository", "task", r.def.Name, "machine", r.machine, "err", err)
		case !ok:
			f.Log.Warn("this script runs restic init when it cannot read the repository, and it is not the one Farranest writes: review it", "task", r.def.Name, "machine", r.machine)
		}
	}
}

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
