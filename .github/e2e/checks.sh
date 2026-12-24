#!/bin/sh
# Monitor checks made by the installed agent, against something that only
# listens on this machine's 127.0.0.1. Env from install.sh: HUB, API, JAR,
# CSRF, PINS, E2E_WORK.
set -eu
. .github/e2e/lib.sh

PORT=18765
mkdir "$E2E_WORK/www"
listener=
listen() {
  python3 -I -m http.server "$PORT" --bind 127.0.0.1 --directory "$E2E_WORK/www" >>"$E2E_WORK/www.log" 2>&1 &
  listener=$!
  until_ok "the listener answers" curl -fsS "http://127.0.0.1:$PORT/"
}
stop_listening() {
  kill "$listener"
  wait "$listener" 2>/dev/null || true
  listener=
}
trap '[ -z "$listener" ] || kill "$listener"' EXIT
listen

machine=$(e2e_machine)
checks_of_machine() {
  curl -fsS -b "$JAR" "$API/machines/$machine" | jq -r .checks
}
check_once() {
  jq -nc --arg t "127.0.0.1:$PORT" '{type: "tcp", target: $t}' | req -d @- "$API/machines/$machine/check"
}

expect "an agent without --checks" disabled "$(checks_of_machine)"
refused=$(check_once)
expect "it makes no check" inconclusive "$(printf '%s\n' "$refused" | jq -r .outcome)"
expect "and says why" '.*does not allow checks.*' "$(printf '%s\n' "$refused" | jq -r .message)"

reinstall_agent --checks
until_ok "the agent says it checks" sh -c \
  'curl -fsS -b "$JAR" "$API/machines/$1" | jq -e ".checks == \"ready\""' sh "$machine"

# monitor <type> <target>: prints the id of a monitor checked by the agent.
monitor() {
  jq -nc --arg t "$1" --arg u "$2" --argjson m "$machine" \
    '{name: ("e2e " + $t), type: $t, target: $u, checkFrom: $m}' |
    req -d @- "$API/monitors" | jq -r .id
}
http=$(monitor http "http://127.0.0.1:$PORT/")
tcp=$(monitor tcp "127.0.0.1:$PORT")

# monitor_is <id> <status>: checks it now, as the button does, and compares.
monitor_is() {
  req -X POST "$API/monitors/$1/check" >/dev/null
  [ "$(curl -fsS -b "$JAR" "$API/monitors/$1" | jq -r .status)" = "$2" ]
}
both_are() {
  until_ok "the HTTP monitor goes $1" monitor_is "$http" "$1"
  until_ok "the TCP monitor goes $1" monitor_is "$tcp" "$1"
  echo "ok: the HTTP and TCP monitors are $1"
}

both_are up
stop_listening
both_are down
listen
both_are up
