# shellcheck shell=sh
# Sourced by install.sh and the proxy scripts. E2E_WORK is a scratch folder
# that install.sh creates.

# The compose files of README.md plus the ones in $E2E_WORK/compose.d, where
# the scripts put the changes the docs ask for.
compose() {
  files="-f docker-compose.yml -f .github/e2e/compose.ci.yml"
  for f in "$E2E_WORK"/compose.d/*.yml; do
    [ -e "$f" ] && files="$files -f $f"
  done
  # shellcheck disable=SC2086 # a list of options; no path has spaces
  docker compose $files "$@"
}

# doc <page> <heading> <n>: the n-th code block under a heading of the docs,
# so that what is tested is what people copy.
doc() {
  awk -v h="$2" -v n="$3" '
    /^ *```/ { if (code) code = 0; else { code = 1; indent = index($0, "`") - 1; if (on) c++ } next }
    !code && /^#/ { on = ($0 == h) }
    code && on && c == n { print substr($0, indent + 1); found = 1 }
    END { exit !found }
  ' "website/src/content/docs/$1.md" || {
    echo "docs: no code block $3 under «$2» in $1.md" >&2
    return 1
  }
}

# expect <what> <wanted ERE> <got>
expect() {
  if printf '%s\n' "$3" | grep -qxE -- "$2"; then
    echo "ok: $1: $3"
  else
    echo "FAILED: $1: expected «$2», got «$3»" >&2
    return 1
  fi
}

# until_ok <what> <command...>: runs it until it succeeds, up to 90 s.
until_ok() {
  what=$1
  shift
  for _ in $(seq 45); do
    "$@" >/dev/null 2>&1 && return 0
    sleep 2
  done
  echo "FAILED: $what: still failing after 90 s: $*" >&2
  "$@" >&2 || true
  return 1
}

# req <curl options>: a request with the admin's session.
req() {
  curl -fsS -b "$JAR" -H "X-Farranest-CSRF: $CSRF" -H 'Content-Type: application/json' "$@"
}

# A stand-in for Authelia: with the cookie session=alice it lets the visitor
# in as alice, with session=guest it lets them in without a name, and it sends
# everyone else to the login page.
start_sign_in_service() {
  cat >"$E2E_WORK/sign-in.Caddyfile" <<'CADDY'
:9091 {
	@alice header_regexp Cookie (^|;\s*)session=alice(;|$)
	@guest header_regexp Cookie (^|;\s*)session=guest(;|$)
	handle @alice {
		header Remote-User alice
		respond 200
	}
	handle @guest {
		respond 200
	}
	handle /api/authz/auth-request {
		header Location https://auth.example.com/
		respond 401
	}
	handle {
		redir https://auth.example.com/ 302
	}
}
CADDY
  docker run -d --name authelia --network proxy \
    -v "$E2E_WORK/sign-in.Caddyfile:/etc/caddy/Caddyfile:ro" \
    caddy:2.11.4-alpine >/dev/null
}

# connected_since <epoch s> <msg>: the agent's journal says it connected.
connected_since() {
  for _ in $(seq 45); do
    if sudo journalctl -u farranest-agent --since "@$1" --no-pager | grep -q "connected to the hub"; then
      echo "ok: the agent connects $2"
      return 0
    fi
    sleep 2
  done
  echo "FAILED: the agent does not connect $2" >&2
  sudo journalctl -u farranest-agent --since "@$1" --no-pager | tail -20 >&2
  return 1
}

# wait_agent: restarts the agent and waits until it is connected again.
wait_agent() {
  since=$(date +%s)
  sudo systemctl restart farranest-agent
  connected_since "$since" "$1"
}

# reinstall_agent <options>: install.sh again, to add what an option allows.
# The agent keeps its agent.yml and identity, so no hub address is needed.
# Env from install.sh: HUB, API, PINS.
reinstall_agent() {
  since=$(date +%s)
  # shellcheck disable=SC2086 # two options in one variable
  curl -fsS "$API/agent/install.sh" | sudo sh -s -- $PINS --hub "$HUB" "$@"
  connected_since "$since" "after install.sh $*"
}

# agent_reads_docker: the agent reads this machine's containers through a
# read-only socket proxy on loopback, as agent.example.yml sets it up.
agent_reads_docker() {
  docker inspect e2e-dsp >/dev/null 2>&1 && return 0
  docker run -d --name e2e-dsp --read-only --tmpfs /run -p 127.0.0.1:2375:2375 \
    -e CONTAINERS=1 -e IMAGES=1 -e NETWORKS=1 -e ALLOW_LOGS=1 -e EVENTS=1 -e POST=0 \
    -v /var/run/docker.sock:/var/run/docker.sock:ro ghcr.io/linuxserver/socket-proxy:latest >/dev/null
  printf '\ndocker:\n  endpoint: tcp://127.0.0.1:2375\n' | sudo tee -a /etc/farranest/agent.yml >/dev/null
  wait_agent "reading Docker"
}

# allow_edit: the add-machines page's steps to let the agent change the apps under
# /opt/appdata.
allow_edit() {
  page="## Changing the apps' files"
  sudo usermod -aG docker farranest-agent
  sudo mkdir -p /etc/systemd/system/farranest-agent.service.d
  doc add-machines "$page" 1 | sudo tee /etc/systemd/system/farranest-agent.service.d/override.conf >/dev/null
  # The page says to change the section that install.sh writes; two would not load.
  sudo sed -i '/^allow:/,/^  commands:/d' /etc/farranest/agent.yml
  doc add-machines "$page" 2 | sudo tee -a /etc/farranest/agent.yml >/dev/null
  sudo systemctl daemon-reload
  wait_agent "allowed to change apps"
}

# e2e_machine: the id of the enrolled agent's machine.
e2e_machine() {
  curl -fsS -b "$JAR" "$API/machines" | jq -r '.[] | select(.name == "e2e") | .id'
}

# container_id <name>: the id Farranest gives a container of that machine.
container_id() {
  curl -fsS -b "$JAR" "$API/containers" |
    jq -re --argjson m "$(e2e_machine)" --arg n "$1" '.[] | select(.machineId == $m and .name == $n) | .id'
}

# sign_in_as_alice: the admin's browser also passes the sign-in service. The
# admin's own session still says who they are in Farranest.
sign_in_as_alice() {
  printf 'farranest.example.com\tFALSE\t/\tTRUE\t0\tsession\talice\n' >>"$JAR"
}
