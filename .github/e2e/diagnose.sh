#!/bin/sh
# diagnose on a container that has just died. Env from install.sh: API, JAR,
# CSRF.
set -eu
. .github/e2e/lib.sh

LINE="fatal: cannot open /data/library.db"
agent_reads_docker
docker run -d --name e2e-crash alpine:3.22.1 sh -c "echo '$LINE'; exit 3" >/dev/null

# The report has the line once the agent has told of the container.
explains() {
  id=$(container_id e2e-crash) &&
    curl -fsS -b "$JAR" "$API/diagnose?container=$id" >"$E2E_WORK/diagnose.json" &&
    jq -e --arg l "$LINE" '.logs | tostring | contains($l)' "$E2E_WORK/diagnose.json" >/dev/null
}
until_ok "diagnose brings the line that explains it" explains || {
  cat "$E2E_WORK/diagnose.json" >&2 || true
  exit 1
}
jq -c '{abnormal, logs}' "$E2E_WORK/diagnose.json"
echo "ok: diagnose brings the line that explains it"
