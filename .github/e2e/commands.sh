#!/bin/sh
# Commands a person approves: off after a new install and after updating an old
# one, and with the permission the add-machines page documents, not without an
# approval, nor one an agent left proposed without a person's. Env from
# install.sh: HUB, API, JAR, CSRF, E2E_WORK, PINS.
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
command=$(jq -nc --arg c "touch $MARK" '{command: $c, why: "A test."}')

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

page="## Running commands you approve"
doc add-machines "$page" 1 | sudo tee -a "$YML" >/dev/null
since=$(date +%s)
doc add-machines "$page" 2 >"$E2E_WORK/allow-commands.sh"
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

# A command that an agent left proposed with nobody there. There is no model
# here, so its proposal is written as the watchdog would.
proposed=$(jq -nc --arg c "echo ran >>$MARK" '{command: $c, why: "A test."}')
expect "the card of a proposal" 200 "$(post command/preview "$proposed")"
params=$(printf '%s\n' "$proposed" | jq -c --argjson m "$id" --slurpfile p "$E2E_WORK/command.json" \
  '. + {machineId: $m, sha256: $p[0].sha256, seen: $p[0].seen}')
data=$(docker volume ls -q | grep 'farranest-data$')
review=$(sudo sqlite3 -bail -cmd '.timeout 10000' "$(docker volume inspect -f '{{.Mountpoint}}' "$data")/farranest.db" <<SQL
BEGIN IMMEDIATE;
INSERT INTO review_items(kind,resource,resource_id,title,created_at)
  VALUES('approval','pilot','e2e','Run a command on e2e',unixepoch()*1000);
INSERT INTO pilot_actions(action,target,title,source,mode,state,params,created_at,review_id)
  VALUES('command.run','incident:e2e','Run a command on e2e','agent:watchdog','ask','awaiting','$params',unixepoch()*1000,last_insert_rowid());
UPDATE review_items SET undo=json_object('kind','pilot.approve','data',json_object('id',last_insert_rowid())),
  resource_id=last_insert_rowid() WHERE resource_id='e2e';
SELECT review_id FROM pilot_actions WHERE id=last_insert_rowid();
COMMIT;
SQL
)
key=$(req -d '{"name":"e2e approver","scopes":["read","admin"]}' "$API/apikeys" | jq -r .token)
expect "an API key does not approve it" 403 "$(curl -sS -o "$E2E_WORK/approve.json" -w '%{http_code}' \
  -X POST -H "Authorization: Bearer $key" "$API/review/$review/approve")"
if sudo test -e "$MARK"; then
  echo "FAILED: the proposal ran without a person" >&2
  exit 1
fi
approve() {
  curl -sS -H 'Content-Type: application/json' -d "$1" -o "$E2E_WORK/approve.json" -w '%{http_code}' -X POST -b "$JAR" -H "X-Farranest-CSRF: $CSRF" "$API/review/$review/approve"
}
expect "nor an administrator who has not seen the command" 409 "$(approve '{}')"
if sudo test -e "$MARK"; then
  echo "FAILED: the proposal ran without its card" >&2
  exit 1
fi
card=$(printf '%s\n' "$params" | jq -c '{sha256, seen}')
expect "an administrator approves it" '20[04]' "$(approve "$card")" || { cat "$E2E_WORK/approve.json" >&2; exit 1; }
expect "it ran on the machine" ran "$(sudo cat "$MARK")"
expect "it is not approved twice" '4[0-9][0-9]' "$(approve "$card")"
expect "it ran once" 1 "$(sudo cat "$MARK" | wc -l)"
sudo rm "$MARK"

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
