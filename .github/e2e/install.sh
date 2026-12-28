#!/bin/sh
# Installs Farranest on a clean machine the way README.md says (compose), then
# enrolls this machine's agent with the command the hub hands out, and checks
# the machine reports in. Needs root for the agent install (sudo).
set -eu

HUB=http://127.0.0.1:8080
JAR=$(mktemp)
E2E_PASSWORD=$(openssl rand -hex 16)
E2E_WORK=$(mktemp -d)
export HUB JAR E2E_PASSWORD E2E_WORK
# The containers of the proxy matrix mount files from here.
chmod a+rx "$E2E_WORK"
mkdir "$E2E_WORK/compose.d"
. .github/e2e/lib.sh

# Proxy matrix (e2e-install.yml), all of it over HTTPS with a CA of its own.
# Each .github/e2e/proxy/<proxy>.sh has these steps, with the docs' examples:
#   up      puts the proxy in front of Farranest and of sample services, and
#           prints the URL to use instead
#   check   discovery finds the services, and which ones have a sign-in in front
#   header  sign-in by trusted header, behind a sign-in service
#   status  the status page is public and the panel is not
PROXY=${E2E_PROXY:-none}
# Without a proxy, the scripts to run once the agent is up.
STEPS=${E2E_STEPS:-backups checks commands edit diagnose}
if [ "$PROXY" = none ]; then
  cp .github/e2e/compose.http.yml "$E2E_WORK/compose.d/10-http.yml"
  if [ "$STEPS" = update ]; then
    # update.sh serves its images from a registry of its own, over HTTPS.
    cp .github/e2e/compose.registry.yml "$E2E_WORK/compose.d/15-registry.yml"
    .github/e2e/ca.sh
  fi
else
  cp .github/e2e/compose.proxy.yml "$E2E_WORK/compose.d/10-proxy.yml"
  .github/e2e/ca.sh
fi

openssl rand -base64 32 > secrets/farranest_secret_key.txt
# GHCR limits how many images it serves per minute: ask only for what is still
# missing and wait longer after each failure, about three minutes in all. If all
# five tries fail, a sixth and last one decides whether the script goes on.
pull() { compose pull -q --ignore-buildable --policy missing; }
pulled=
for wait in 5 10 20 40 80; do
  if pull; then
    pulled=1
    break
  fi
  echo "pull failed, trying again in $wait s" >&2
  sleep "$wait"
done
[ -n "$pulled" ] || pull
compose up -d --build --pull never --wait --wait-timeout 300

# The proxy's containers are the ones compose did not start.
proxy_logs() {
  docker ps -a >&2
  sudo ss -tanp '( sport = :443 or sport = :8443 or sport = :81 )' >&2
  for c in $(docker ps -a --format '{{.Names}}' | grep -v '^farranest-'); do
    docker logs --tail 40 "$c" >&2 2>&1
  done
}
if [ "$PROXY" != none ]; then
  # The proxy listens here only: the runner's own programs hold port 443 on
  # loopback addresses, and Docker cannot publish on all of them then. It is
  # also what «host-gateway» means to a container (compose.proxy.yml).
  PROXY_IP=$(docker network inspect bridge -f '{{(index .IPAM.Config 0).Gateway}}')
  export PROXY_IP
  # The DNS a user would point at the proxy: this runner.
  echo "$PROXY_IP farranest.example.com status.example.com whoami.example.com whoami-private.example.com whoami-labels.example.com whoami-labels-private.example.com" |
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
  -d "$(jq -nc --arg p "$E2E_PASSWORD" '{username: "e2e", password: $p}')" "$API/setup/admin" | jq -r .csrf)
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
  compose logs farranest | tail -50 >&2
  exit 1
fi
echo "agent enrolled and up"

# farranest-scanner reaches the hub through its own volume from the first
# start, with nothing else installed.
for _ in $(seq 45); do
  compose logs farranest 2>&1 | grep -q "farranest-scanner connected" && break
  sleep 2
done
if ! compose logs farranest 2>&1 | grep -q "farranest-scanner connected"; then
  echo "farranest-scanner did not connect" >&2
  compose logs farranest-scanner | tail -20 >&2
  compose logs farranest | tail -50 >&2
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
  compose logs farranest | tail -50 >&2
  exit 1
fi
hb=$(curl -fsS -b "$JAR" -H "X-Farranest-CSRF: $csrf" -X POST "$API/monitors/$mon/check")
if [ "$(printf "%s\n" "$hb" | jq -r .status)" != up ]; then
  echo "Docker proxy self-check: $hb" >&2
  compose logs socket-proxy-prune | tail -20 >&2
  exit 1
fi
echo "prune proxy prunes and refuses the rest"

# What the agent does as root under systemd, one script each. Once is enough:
# the proxy does not change any of it.
if [ "$PROXY" = none ]; then
  export API CSRF="$csrf" PINS="$pins"
  # The steps wait for what the agent reports: every 5 s instead of 30.
  echo 'interval: 5' | sudo tee -a /etc/farranest/agent.yml >/dev/null
  wait_agent "reporting every 5 s"
  # Every step runs even if another fails: one run then shows all of it.
  failed=
  for step in $STEPS; do
    echo "== agent: $step"
    ".github/e2e/$step.sh" || failed="$failed $step"
  done
  if [ -n "$failed" ]; then
    compose logs farranest | tail -50 >&2
    sudo journalctl -u farranest-agent -u 'farranest-task-*' --no-pager | tail -100 >&2
    echo "failed:$failed" >&2
    exit 1
  fi
fi

if [ "$PROXY" != none ]; then
  export API CSRF="$csrf"
  .github/e2e/https.sh "$mon"
  # Every step runs even if another fails: one run then shows all of it.
  failed=
  for step in check header status; do
    echo "== $PROXY: $step"
    ".github/e2e/proxy/$PROXY.sh" "$step" || failed="$failed $step"
  done
  if [ -n "$failed" ]; then
    compose logs farranest | tail -50 >&2
    proxy_logs
    echo "failed with $PROXY:$failed" >&2
    exit 1
  fi
fi
