#!/bin/sh
# Backups with the agent installed as root under systemd: a plan made through
# the API, a copy to a second repository, restores from both and repositories
# that are gone. Env from install.sh: HUB, API, JAR, CSRF, PINS, E2E_WORK.
set -eu
. .github/e2e/lib.sh

DATA=/srv/e2e-data
A=/var/backups/e2e-a
B=/var/backups/e2e-b
# Where restic reads what unlocks the repositories: random, made here.
KEYFILE=/etc/farranest-e2e/restic.key
# The version ci.yml tests with: Ubuntu's (0.16) cannot create repositories
# the way the agent does.
RESTIC=0.18.1
RESTIC_SHA256=680838f19d67151adba227e1570cdd8af12c19cf1735783ed1ba928bc41f363d

curl -fsSLo "$E2E_WORK/restic.bz2" "https://github.com/restic/restic/releases/download/v$RESTIC/restic_${RESTIC}_linux_amd64.bz2"
echo "$RESTIC_SHA256  $E2E_WORK/restic.bz2" | sha256sum -c -
bunzip2 "$E2E_WORK/restic.bz2"
sudo install -m 755 "$E2E_WORK/restic" /usr/bin/restic

sudo sh -c 'umask 077; mkdir -p "${1%/*}"; head -c 32 /dev/urandom | base64 >"$1"' sh "$KEYFILE"
sudo sh -eu -c '
  mkdir -p "$1/sub" /var/backups
  echo "invoice 1" >"$1/notes.txt"
  head -c 3000000 /dev/urandom >"$1/sub/photo.raw"
  echo "not yours" >"$1/sub/private.txt"
  ln -s sub/private.txt "$1/link"
  chown nobody:nogroup "$1/sub/private.txt"
  chmod 600 "$1/sub/private.txt"
  chown daemon:daemon "$1/sub"
  chmod 750 "$1/sub"
' sh "$DATA"

# What Farranest says of the backups, for the log of a failed run.
dump_jobs() {
  echo "GET /jobs:" >&2
  curl -sS -b "$JAR" "$API/jobs?kind=backup" | jq -c '.[] | {jobId, taskId, status, message, runs}' >&2
}
trap '[ "$?" = 0 ] || dump_jobs' EXIT

# manifest <folder>: type, owner, mode and link target of everything, and the
# content of every file.
manifest() {
  sudo sh -c 'cd "$1" && find . -printf "%P|%y|%U:%G|%m|%l\n" | sort && find . -type f -exec sha256sum {} + | sort -k2' sh "$1"
}
manifest "$DATA" >"$E2E_WORK/original"

machine=$(curl -fsS -b "$JAR" "$API/machines" | jq -r '.[] | select(.name == "e2e") | .id')

# init_repo <name> <folder>: prints the HTTP status; the answer is in init.json.
init_repo() {
  jq -nc --argjson m "$machine" --arg n "$1" --arg u "$2" --arg k "$KEYFILE" \
    '{machineId: $m, name: $n, url: $u, passwordFile: $k, passwordSaved: true}' |
    curl -sS -o "$E2E_WORK/init.json" -w '%{http_code}' -b "$JAR" -H "X-Farranest-CSRF: $CSRF" \
      -H 'Content-Type: application/json' -d @- "$API/backups/repos/init"
}

code=$(init_repo e2e-a "$A")
expect "an agent without --tasks creates no repository" '[45][0-9][0-9]' "$code"
expect "and says why" '.*tasks.*' "$(cat "$E2E_WORK/init.json")"
if sudo test -e "$A"; then
  echo "FAILED: $A was created by an agent without --tasks" >&2
  exit 1
fi

reinstall_agent --tasks
# Report every 5 s instead of 30: each result below is waited for.
echo 'interval: 5' | sudo tee -a /etc/farranest/agent.yml >/dev/null
wait_agent "reporting every 5 s"

# add_repo <name> <folder>: prints its id.
add_repo() {
  code=$(init_repo "$1" "$2")
  if [ "$code" != 201 ]; then
    echo "FAILED: creating the repository $1: $code $(cat "$E2E_WORK/init.json")" >&2
    return 1
  fi
  jq -r .id "$E2E_WORK/init.json"
}
repo_a=$(add_repo e2e-a "$A")
repo_b=$(add_repo e2e-b "$B")

task=$(jq -nc --argjson m "$machine" --argjson a "$repo_a" --argjson b "$repo_b" --arg d "$DATA" \
  '{machineId: $m, name: "e2e-backup", title: "E2E backup", kind: "backup", schedule: "manual", enabled: true,
    plan: {repo: $a, tag: "e2e", paths: [$d], keep: {daily: 7}, copyTo: [{repo: $b}]}}' |
  req -d @- "$API/tasks" | jq -r .id)
PLAN='.machineName == "e2e" and .task == "e2e-backup"'
COPY='.machineName == "e2e" and ((.task // "") | startswith("copy-"))'

# job <jq condition>: the backup job it matches, as GET /jobs gives it.
job() {
  curl -fsS -b "$JAR" "$API/jobs?kind=backup" | jq -c ".[] | select($1)"
}

# finished <jq condition> <since ms>: a run started after that has ended.
finished() {
  job "$1" | jq -e --argjson s "$2" '[.runs[] | select(.start >= $s and .result != "running")] | length > 0' >/dev/null
}

# run_plan [nocopy]: runs the plan as «Run now» does and waits for it and its
# copy.
run_plan() {
  since=$(date +%s%3N)
  until_ok "the plan starts" req -X POST "$API/tasks/$task/run"
  until_ok "the plan's run is reported" finished "$PLAN" "$since"
  if [ "${1:-}" != nocopy ]; then
    until_ok "the copy's run is reported" finished "$COPY" "$since"
  fi
}

run_plan
expect "the backup" ok "$(job "$PLAN" | jq -r .last.result)"
expect "the copy" ok "$(job "$COPY" | jq -r .last.result)"

listed() {
  curl -fsS -b "$JAR" "$API/backups/repos/$1/snapshots" | jq -e 'length > 0'
}

# snapshot <repo id>: reads the repository again and prints its newest one.
snapshot() {
  req -X POST "$API/backups/repos/$1/refresh" >/dev/null
  until_ok "repository $1 lists a snapshot" listed "$1" >&2
  curl -fsS -b "$JAR" "$API/backups/repos/$1/snapshots" | jq -r '.[0].id'
}
snap_a=$(snapshot "$repo_a")
snap_b=$(snapshot "$repo_b")
expect "the snapshot in the first repository" '[0-9a-f]{64}' "$snap_a"
expect "the snapshot in the second repository" '[0-9a-f]{64}' "$snap_b"

# restored <repo id> <snapshot> <which>: with the data gone, restores it and
# compares it with what was backed up.
restored() {
  sudo rm -rf "$DATA"
  op=$(jq -nc --arg s "$2" --arg d "$DATA" '{snapshot: $s, include: [$d]}' |
    req -d @- "$API/backups/repos/$1/restore" | jq -r .id)
  for _ in $(seq 45); do
    result=$(curl -fsS -b "$JAR" "$API/backups/repos/$1" | jq -c --arg o "$op" '.restores[] | select(.id == $o)')
    [ "$(printf '%s\n' "$result" | jq -r .state)" != running ] && break
    sleep 2
  done
  expect "the restore from $3" "done" "$(printf '%s\n' "$result" | jq -r .state)"
  target=$(printf '%s\n' "$result" | jq -r .restore.target)
  expect "it goes to a new folder" '/var/restores/.+' "$target"
  manifest "$target$DATA" >"$E2E_WORK/restored"
  diff "$E2E_WORK/original" "$E2E_WORK/restored"
  echo "ok: restored from $3: same content, owners, modes and link"
  # Back in place for the next run.
  sudo cp -a "$target$DATA" "$DATA"
}
restored "$repo_a" "$snap_a" "the first repository"
restored "$repo_b" "$snap_b" "the second repository"

# monitor_is <jq condition> <status>: checks the monitor of that job now, as
# the button does (on its own it looks every 5 minutes), and compares.
monitor_is() {
  id=$(job "$1" | jq -r .monitorId)
  req -X POST "$API/monitors/$id/check" >/dev/null
  [ "$(curl -fsS -b "$JAR" "$API/monitors/$id" | jq -r .status)" = "$2" ]
}

# The first repository is gone, as with a disk that did not mount.
sudo mv "$A" "$A.away"
run_plan nocopy
expect "a backup without its repository" failed "$(job "$PLAN" | jq -r .last.result)"
expect "it says why" ".*cannot open the repository.*" "$(job "$PLAN" | jq -r .last.message)"
until_ok "the backup's monitor goes down" monitor_is "$PLAN" down
if sudo test -e "$A"; then
  echo "FAILED: the plan made a repository where the missing one was" >&2
  exit 1
fi
echo "ok: nothing was created in its place"
sudo mv "$A.away" "$A"

# The second one is gone: the backup is fine, its copy says it is not.
sudo mv "$B" "$B.away"
run_plan
expect "the backup, without the second repository" ok "$(job "$PLAN" | jq -r .last.result)"
expect "the copy" failed "$(job "$COPY" | jq -r .last.result)"
expect "its error names the repository" ".*$B.*" "$(job "$COPY" | jq -r .last.message)"
until_ok "the copy's monitor goes down" monitor_is "$COPY" down
sudo mv "$B.away" "$B"
