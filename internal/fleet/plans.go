package fleet

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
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
	if len(p.CopyTo) > 5 {
		return bad("A backup can be copied to 5 other repositories at most")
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

// PlanScript is the script the backup plan of d runs on machine. It also
// writes the script of each of the plan's copies.
func (f *Fleet) PlanScript(ctx context.Context, machine int64, d *agentproto.TaskDef) (string, error) {
	p := d.Plan
	if err := validatePlan(p); err != nil {
		return "", err
	}
	repo, err := f.machineRepo(ctx, machine, p.Repo)
	if err != nil {
		return "", err
	}
	if err := f.writeCopies(ctx, machine, p, repo); err != nil {
		return "", err
	}
	var copies []string
	for _, c := range p.CopyTo {
		copies = append(copies, CopyTaskName(d.Name, c.Repo))
	}
	locks, err := f.copyLocks(ctx, machine, d)
	if err != nil {
		return "", err
	}
	return planScript(p, repo, locks, copies...), nil
}

// machineRepo is how to open a repository of machine.
func (f *Fleet) machineRepo(ctx context.Context, machine, id int64) (agentproto.ResticRepo, error) {
	mid, repo, err := f.repoArgs(ctx, id)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && mid != machine) {
		return repo, ErrTaskInvalid{"That repository does not belong to this machine"}
	}
	return repo, err
}

// planScript writes the backup's script; copies are the tasks it starts once
// the backup is made and checked.
func planScript(p *agentproto.BackupPlan, repo agentproto.ResticRepo, locks copyLocks, copies ...string) string {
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
		if l == "" || (locks.repo != 0 && l == copyLock(locks.repo)) {
			continue
		}
		wait, text := 3000, "50 min"
		if slices.Contains(locks.slow, l) {
			wait, text = 10800, "3 h"
		}
		w("exec %d>%s", fd, q(l))
		w(`flock -w %d %d || { log %s; exit 1; }`, wait, fd, q(l+" has been busy for "+text))
		fd++
	}
	if locks.repo != 0 {
		w(`# Copies of other backups come to this repository. They can be written at the`)
		w(`# same time as this backup, but not during their check and cleanup.`)
		w("exec %d>%s", fd, q(copyLock(locks.repo)))
		w(`flock -s -w 10800 %d || { log "a copy has been checking this repository for 3 h"; exit 1; }`, fd)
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
		writeWatched(w)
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
	if locks.repo != 0 {
		w(unlockStale + " # a copy that was killed leaves its own")
	}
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
	maintenance := b.Len()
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
	if keep := keepFlags(p.Keep); keep != "" {
		w("")
		w(`log "retention"`)
		// By tag, not by paths (restic's default): changing what a plan saves
		// must not leave its older snapshots outside the retention.
		b.WriteString(`"${R[@]}" forget --tag "$TAG" --group-by host,tags` + keep)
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
	if locks.repo != 0 {
		body := strings.TrimSpace(b.String()[maintenance:])
		head := b.String()[:maintenance]
		b.Reset()
		b.WriteString(head)
		w("")
		w(`# A copy that is being written can take hours. The backup is made: the rest can wait.`)
		w(`if flock -w 1800 %d; then`, fd)
		w(unlockStale)
		w("%s", body)
		w(`else`)
		w(`  log "a copy is being written to this repository: the retention and the check are left for the next backup"`)
		w(`fi`)
	}
	for i, c := range copies {
		if i == 0 {
			w("")
			w(`# The other repositories get this backup from their own tasks: what happens there`)
			w(`# is told there and does not change the result of this one.`)
		}
		w(`systemctl start --no-block %s || log "could not start the copy %s"`, q("farranest-task-"+c+".service"), c)
	}
	if cloud {
		// At the end: before forget and prune, a full cloud would skip exactly what frees space.
		w(`# Brake: if the cloud fills up, every backup fails at once. Warn before that.`)
		// S3 and others have no "about": pipefail would end a good backup here.
		w(`FREE=$(rclone about "${REMOTE%%%%:*}:" --json | python3 -c 'import json,sys; f=json.load(sys.stdin).get("free"); print(-1 if f is None else f//2**30)' 2>/dev/null) || { FREE=-1; log "${REMOTE%%%%:*} did not say how much is free"; }`)
		w(`if [ "$FREE" -ge 0 ]; then`)
		w(`  log "${REMOTE%%%%:*}: $FREE GiB free"`)
		w(`  [ "$FREE" -ge %d ] || { log "less than %d GiB free on ${REMOTE%%%%:*}"; exit 1; }`, minFreeGiB, minFreeGiB)
		w(`fi`)
	}
	w(`log "done"`)
	return b.String()
}

// writeWatched defines watched, which runs a restic command that may hang.
func writeWatched(w func(string, ...any)) {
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
}

// keepFlags are restic forget's --keep-*, empty when everything is kept.
func keepFlags(k agentproto.BackupKeep) string {
	var b strings.Builder
	for _, x := range []struct {
		flag string
		n    int
	}{{"daily", k.Daily}, {"weekly", k.Weekly}, {"monthly", k.Monthly}, {"yearly", k.Yearly}} {
		if x.n > 0 {
			fmt.Fprintf(&b, " --keep-%s %d", x.flag, x.n)
		}
	}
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

var (
	commentLine = regexp.MustCompile(`(?m)^\s*#.*$`)
	// After a restic command, "||" and an init on the same line, or on any line
	// of the { } that follows. A "#" after a space starts a comment.
	initOnFailure = regexp.MustCompile(`(?:(?i:restic)|\$\{R\[@\]\})[^\n]*\|\|[\s\\]*` +
		`(?:(?:[^\n#]|\S#)*|\{(?:\$\{[^}]*\}|[^}])*)\sinit(?:[\s;)}&|<>]|$)`)
)

// createsRepo: the script runs restic init when it can't read the repository.
// It only decides on a warning and on writing a plan's script again. An init
// inside an if is not found.
func createsRepo(script string) bool {
	return initOnFailure.MatchString(commentLine.ReplaceAllString(script, ""))
}

// dropPlanInit writes again the saved plans whose script creates the
// repository: until 0.1.0 all did, and the agents run the saved script, so
// changing planScript alone doesn't reach them. No edit is lost: a task with a
// plan has always had its script written from it (withPlan), and one with a
// script of its own has no plan. Those stay as they are, and Task.CreatesRepo
// warns about them.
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
		if r.def.Plan != nil {
			t, err := f.UpdateTask(ctx, r.id, r.version, r.def, false, "system")
			if err != nil {
				f.Log.Error("could not rewrite a plan that creates its repository", "task", r.def.Name, "machine", r.machine, "err", err)
				continue
			}
			if !t.CreatesRepo {
				continue
			}
		}
		f.Log.Warn("this script runs restic init when it cannot read the repository: take it out", "task", r.def.Name, "machine", r.machine, "beforeBackup", r.def.Plan != nil)
	}
}

// withPlan writes d's script from its plan (nothing without one).
func (f *Fleet) withPlan(ctx context.Context, machine int64, d *agentproto.TaskDef) error {
	if d.Plan == nil {
		return nil
	}
	s, err := f.PlanScript(ctx, machine, d)
	if err != nil {
		return err
	}
	if err := f.checkSharedTag(ctx, machine, d); err != nil {
		return err
	}
	d.Script = s
	return nil
}
