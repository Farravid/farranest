#!/bin/sh
# Installs Farranest on a clean machine the way README.md says (compose), then
# enrolls this machine's agent with the command the hub hands out, and checks
# the machine reports in. Needs root for the agent install (sudo).
set -eu

HUB=http://127.0.0.1:8080
JAR=$(mktemp)
COMPOSE="docker compose -f docker-compose.yml -f .github/e2e/compose.ci.yml"

openssl rand -base64 32 > secrets/farranest_secret_key.txt
$COMPOSE up -d --build --wait --wait-timeout 300

# Proxy matrix (e2e-install.yml): the script puts that proxy in front of
# Farranest and prints the URL to use instead.
if [ "${E2E_PROXY:-none}" != none ]; then
  HUB=$(".github/e2e/proxy/$E2E_PROXY.sh")
fi
API=$HUB/api/v1

curl -fsS "$API/bootstrap" >/dev/null

csrf=$(curl -fsS -c "$JAR" -H 'Content-Type: application/json' \
  -d '{"username":"e2e","password":"e2e-password-0123"}' "$API/setup/admin" | jq -r .csrf)
enroll=$(curl -fsS -b "$JAR" -H "X-Farranest-CSRF: $csrf" -X POST "$API/agents/enroll")
token=$(printf "%s\n" "$enroll" | jq -r .token)
hubkey=$(printf "%s\n" "$enroll" | jq -r .hubKey)

# --from-hub until there are GitHub releases; then also the default path.
curl -fsS "$API/agent/install.sh" |
  sudo sh -s -- --hub "$HUB" --hub-key "$hubkey" --token "$token" --name e2e --from-hub

for _ in $(seq 60); do
  status=$(curl -fsS -b "$JAR" "$API/machines" | jq -r '.[] | select(.name == "e2e") | .status')
  if [ "$status" = up ]; then
    echo "agent enrolled and up"
    exit 0
  fi
  sleep 2
done
echo "agent did not come up (status: ${status:-missing})" >&2
sudo journalctl -u farranest-agent --no-pager | tail -50 >&2
$COMPOSE logs farranest | tail -50 >&2
exit 1
