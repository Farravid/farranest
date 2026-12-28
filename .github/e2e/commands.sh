#!/bin/sh
# Commands a person approves: off after a new install and after updating an old
# one, and with the permission the install page documents, not without an
# approval. Env from install.sh: HUB, API, JAR, CSRF, E2E_WORK, PINS.
set -eu
. .github/e2e/lib.sh

YML=/etc/farranest/agent.yml
MARK=/run/e2e-command
id=$(e2e_machine)
state() {
  curl -fsS -b "$JAR" "$API/machines" | jq -r '.[] | select(.name == "e2e") | .commands'
}
state_is() {
  [ "$(state)" = "$1" ]
}
# post <endpoint> <body>: prints the HTTP status; the answer is in command.json.
post() {
  printf '%s\n' "$2" | curl -sS -o "$E2E_WORK/command.json" -w '%{http_code}' -b "$JAR" \
    -H "X-Farranest-CSRF: $CSRF" -H 'Content-Type: application/json' -d @- "$API/machines/$id/$1"
}
refused() {
  expect "$1: status" "$2" "$(post "$4" "$5")"
  expect "$1: reason" "$3" "$(jq -r .error "$E2E_WORK/command.json")"
}
command=$(jq -nc --arg c "touch $MARK" '{command: $c}')

expect "a new install writes the permission as off" '  commands: false' "$(sudo grep '^  commands:' "$YML")"
until_ok "a new install does not run commands" state_is disabled
refused "a command on a machine that does not allow it" 403 commands_off command/preview "$command"

# An agent.yml from before this permission existed.
sudo cp -p "$YML" "$E2E_WORK/agent.yml.before"
sudo sed -i '/^allow:/,/^  commands:/d' "$YML"
reinstall_agent --yes
until_ok "an updated old install does not run commands" state_is disabled
if sudo grep -q commands "$YML"; then
  echo "FAILED: the update touched the permissions of agent.yml" >&2
  exit 1
fi
echo "ok: updating leaves agent.yml as it was"

page="#### Running commands you approve"
doc install "$page" 1 | sudo tee -a "$YML" >/dev/null
since=$(date +%s)
doc install "$page" 2 >"$E2E_WORK/allow-commands.sh"
sh -eu "$E2E_WORK/allow-commands.sh"
connected_since "$since" "allowed to run commands"
until_ok "the machine says that it runs commands" state_is ready

expect "the preview" 200 "$(post command/preview "$command")"
approved=$(printf '%s\n' "$command" | jq -c --slurpfile p "$E2E_WORK/command.json" '. + {sha256: $p[0].sha256, seen: $p[0].seen}')
refused "an administrator's own request without the card" 403 approval_required command "$approved"
if sudo test -e "$MARK"; then
  echo "FAILED: the command ran without an approval" >&2
  exit 1
fi
echo "ok: nothing ran"

# The agent's own code on real systemd, as its user and through that polkit rule.
go test -c -o "$E2E_WORK/agent.test" ./internal/agent
sudo install -m 755 "$E2E_WORK/agent.test" /usr/local/bin/e2e-agent.test
out=$(cd / && sudo -u farranest-agent env FARRANEST_TEST_SYSTEMD=1 TMPDIR=/tmp \
  /usr/local/bin/e2e-agent.test -test.run '^TestUnitCommand$' -test.v 2>&1) || {
  printf '%s\n' "$out" >&2
  exit 1
}
expect "a command as root through polkit, its exit and its time limit" '--- PASS: TestUnitCommand.*' \
  "$(printf '%s\n' "$out" | grep '^---')"
sudo rm /usr/local/bin/e2e-agent.test

# Off again, for the steps that follow.
sudo cp -p "$E2E_WORK/agent.yml.before" "$YML"
since=$(date +%s)
sh -eu "$E2E_WORK/allow-commands.sh"
connected_since "$since" "with commands off"
until_ok "turning it off is enough" state_is disabled
echo "ok: off again"
