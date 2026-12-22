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

# Proxy matrix (e2e-install.yml): «<proxy>.sh up» puts that proxy in front of
# Farranest and of a sample service and prints the URL to use instead;
# «<proxy>.sh check», once signed in, checks discovery finds the service.
PROXY=${E2E_PROXY:-none}
# The proxy's containers are the ones compose did not start.
proxy_logs() {
  docker ps -a >&2
  for c in $(docker ps -a --format '{{.Names}}' | grep -v '^farranest-'); do
    docker logs --tail 40 "$c" >&2 2>&1
  done
}
if [ "$PROXY" != none ]; then
  # The DNS a user would point at the proxy: this runner, and Farranest's
  # container (compose.ci.yml).
  echo "127.0.0.1 farranest.example.com whoami.example.com whoami-labels.example.com" |
    sudo tee -a /etc/hosts >/dev/null
  if ! HUB=$(".github/e2e/proxy/$PROXY.sh" up); then
    proxy_logs
    exit 1
  fi
fi
API=$HUB/api/v1

for _ in $(seq 60); do
  curl -fsS "$API/bootstrap" >/dev/null 2>&1 && break
  sleep 2
done
curl -fsS "$API/bootstrap" >/dev/null

csrf=$(curl -fsS -c "$JAR" -H 'Content-Type: application/json' \
  -d '{"username":"e2e","password":"e2e-password-0123"}' "$API/setup/admin" | jq -r .csrf)
enroll=$(curl -fsS -b "$JAR" -H "X-Farranest-CSRF: $csrf" -X POST "$API/agents/enroll")
token=$(printf "%s\n" "$enroll" | jq -r .token)
hubkey=$(printf "%s\n" "$enroll" | jq -r .hubKey)

# This image is no release, so the command downloads from the hub and pins the
# agent this image ships.
pins=$(printf "%s\n" "$enroll" | jq -r .commands.linux | grep -o -- '--from-hub --sha256 [^ ]*')

# A binary changed after the command was made is not installed.
altered=$(mktemp)
refusal=$(mktemp)
curl -fsS "$API/agent/download/linux-$(dpkg --print-architecture)" -o "$altered"
printf x >> "$altered"
if curl -fsS "$API/agent/install.sh" |
  sudo sh -s -- --hub "$HUB" --hub-key "$hubkey" --name e2e --binary "$altered" --sha256 "${pins##* }" 2>"$refusal"; then
  echo "install.sh installed an altered agent" >&2
  exit 1
fi
cat "$refusal"
if ! grep -q "nothing was installed" "$refusal"; then
  echo "install.sh failed, but not because of the altered agent" >&2
  exit 1
fi
if [ -e /usr/local/bin/farranest-agent ]; then
  echo "install.sh left an altered agent behind" >&2
  exit 1
fi

# shellcheck disable=SC2086 # two options in one variable
curl -fsS "$API/agent/install.sh" |
  sudo sh -s -- --hub "$HUB" --hub-key "$hubkey" --token "$token" --name e2e $pins

for _ in $(seq 60); do
  status=$(curl -fsS -b "$JAR" "$API/machines" | jq -r '.[] | select(.name == "e2e") | .status')
  if [ "$status" = up ]; then
    break
  fi
  sleep 2
done
if [ "$status" != up ]; then
  echo "agent did not come up (status: ${status:-missing})" >&2
  sudo journalctl -u farranest-agent --no-pager | tail -50 >&2
  $COMPOSE logs farranest | tail -50 >&2
  exit 1
fi
echo "agent enrolled and up"

# farranest-scanner reaches the hub through its own volume from the first
# start, with nothing else installed.
for _ in $(seq 45); do
  $COMPOSE logs farranest 2>&1 | grep -q "farranest-scanner connected" && break
  sleep 2
done
if ! $COMPOSE logs farranest 2>&1 | grep -q "farranest-scanner connected"; then
  echo "farranest-scanner did not connect" >&2
  $COMPOSE logs farranest-scanner | tail -20 >&2
  $COMPOSE logs farranest | tail -50 >&2
  exit 1
fi
echo "scanner connected"

# The prune proxy runs deploy/socket-proxy/prune.cfg: a prune goes through,
# and the proxy self-check, which tries to tag an image, finds it refused.
local_id=$(curl -fsS -b "$JAR" "$API/machines" | jq -r '.[] | select(.local) | .id')
curl -fsS -b "$JAR" -H "X-Farranest-CSRF: $csrf" -H 'Content-Type: application/json' \
  -d '{"what":"builder"}' "$API/machines/$local_id/docker/prune" >/dev/null
# all=1: the self-check is a system monitor, which the plain list leaves out.
mon=$(curl -fsS -b "$JAR" "$API/monitors?all=1" | jq -r '.[] | select(.type == "proxies") | .id')
if [ -z "$mon" ]; then
  echo "no Docker proxy self-check monitor (type proxies) in GET /monitors?all=1" >&2
  $COMPOSE logs farranest | tail -50 >&2
  exit 1
fi
hb=$(curl -fsS -b "$JAR" -H "X-Farranest-CSRF: $csrf" -X POST "$API/monitors/$mon/check")
if [ "$(printf "%s\n" "$hb" | jq -r .status)" != up ]; then
  echo "Docker proxy self-check: $hb" >&2
  $COMPOSE logs socket-proxy-prune | tail -20 >&2
  exit 1
fi
echo "prune proxy prunes and refuses the rest"

if [ "$PROXY" != none ]; then
  export API JAR CSRF="$csrf"
  if ! ".github/e2e/proxy/$PROXY.sh" check; then
    $COMPOSE logs farranest | tail -50 >&2
    proxy_logs
    exit 1
  fi
fi
