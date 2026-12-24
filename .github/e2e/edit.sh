#!/bin/sh
# A change of an app's compose file by the installed agent, with the permission
# the install page documents, and its way back. Env from install.sh: HUB, API,
# JAR, CSRF, E2E_WORK.
set -eu
. .github/e2e/lib.sh

APPS=/opt/appdata
FILE=$APPS/e2e-app/compose.yml
sudo mkdir -p "$APPS/e2e-app"
sudo tee "$FILE" >/dev/null <<'YAML'
# A comment and the spacing have to survive a change and its undo.
services:
  sleeper:
    image: alpine:3.22.1
    init: true
    command: ["sleep", "infinity"]   # does nothing
YAML
sudo chown nobody:nogroup "$FILE"
sudo chmod 640 "$FILE"
sudo cp -a "$FILE" "$E2E_WORK/compose.before"
sudo docker compose -f "$FILE" up -d --quiet-pull

agent_reads_docker
until_ok "Farranest lists the app's container" container_id e2e-app-sleeper-1
id=$(container_id e2e-app-sleeper-1)

# The change: a memory limit under the command line.
change() {
  jq -nc --arg p "$FILE" --arg o '    command: ["sleep", "infinity"]   # does nothing
' '{path: $p, old: $o, new: ($o + "    mem_limit: 64m\n")}'
}
# post <endpoint> <body>: prints the HTTP status; the answer is in edit.json.
post() {
  printf '%s\n' "$2" | curl -sS -o "$E2E_WORK/edit.json" -w '%{http_code}' -b "$JAR" \
    -H "X-Farranest-CSRF: $CSRF" -H 'Content-Type: application/json' -d @- "$API/containers/$id/$1"
}

code=$(post files/preview "$(change)")
echo "refused with $code: $(cat "$E2E_WORK/edit.json")"
expect "without the permission, the change is refused" 403 "$code"
expect "and says why" '.*allow\.edit.*' "$(cat "$E2E_WORK/edit.json")"

# The install page's steps.
PAGE="#### Changing the apps' files"
sudo usermod -aG docker farranest-agent
sudo mkdir -p /etc/systemd/system/farranest-agent.service.d
doc install "$PAGE" 1 | sudo tee /etc/systemd/system/farranest-agent.service.d/override.conf >/dev/null
doc install "$PAGE" 2 | sudo tee -a /etc/farranest/agent.yml >/dev/null
sudo systemctl daemon-reload
wait_agent "allowed to change apps"
until_ok "the agent says it can change apps" sh -c \
  'test "$(curl -sS -o /dev/null -w "%{http_code}" -b "$JAR" -H "X-Farranest-CSRF: $CSRF" -H "Content-Type: application/json" -d "$1" "$2")" = 200' \
  sh "$(change)" "$API/containers/$id/files/preview"

expect "the preview" 200 "$(post files/preview "$(change)")"
expect "a memory limit needs no approval" true "$(jq -r .free "$E2E_WORK/edit.json")"
body=$(change | jq -c --slurpfile p "$E2E_WORK/edit.json" '. + {version: $p[0].version, state: $p[0].state}')
code=$(post files/content "$body")
expect "the change" 200 "$code" || {
  cat "$E2E_WORK/edit.json" >&2
  exit 1
}
expect "and how it ends" "done" "$(jq -r .status "$E2E_WORK/edit.json")"
audit=$(jq -r .auditId "$E2E_WORK/edit.json")

memory() {
  docker inspect -f '{{.HostConfig.Memory}}' e2e-app-sleeper-1
}
expect "the container runs with the limit" 67108864 "$(memory)"
expect "the file keeps its owner and mode" 'nobody:nogroup 640' "$(sudo stat -c '%U:%G %a' "$FILE")"

req -X POST "$API/audit/$audit/undo" >/dev/null
until_ok "the undo puts the file back byte for byte" sudo cmp "$E2E_WORK/compose.before" "$FILE"
echo "ok: the file is back byte for byte"
expect "with its owner and mode" 'nobody:nogroup 640' "$(sudo stat -c '%U:%G %a' "$FILE")"
until_ok "the container runs without the limit" sh -c \
  'test "$(docker inspect -f "{{.HostConfig.Memory}}" e2e-app-sleeper-1)" = 0'
echo "ok: the container runs without the limit"
