#!/bin/sh
# The public status page, seen from outside: a client on a network that only
# the proxy's container shares, with a public (documentation) address.
#   status.sh publish <proxy container>  turns the page on, checks that the
#                                        panel can be seen from outside as is
#   status.sh check <panel url>          only the page can be seen from outside
# Env from install.sh: HUB, API, JAR, CSRF, E2E_WORK.
set -eu
. .github/e2e/lib.sh
failed=0
check() { expect "$@" || failed=1; }

outside() {
  docker run --rm --network outside -v "$PWD/my-ca.crt:/ca.crt:ro" curlimages/curl:8.18.0 \
    -s --max-time 10 --cacert /ca.crt --connect-to ::203.0.113.10:443 "$@"
}
# The code, and whether it was Farranest that answered: the panel sends this
# header with every answer.
seen() {
  outside -o /dev/null -w '%{http_code} %header{content-security-policy}' "$@" |
    sed -E 's/^([0-9]+) .+$/\1 from Farranest/; s/ $//' || true
}

case $1 in
publish)
  docker network create --internal --subnet 203.0.113.0/24 outside >/dev/null
  docker network connect --ip 203.0.113.10 outside "$2"
  mon=$(req "$API/services" | jq -r 'first(.[] | select(.url == "https://whoami.example.com") | .monitorId)')
  got=$(req -X PUT -d "$(jq -nc --argjson m "$mon" \
    '{enabled: true, title: "Home", items: [{monitorId: $m, name: "Photos", group: ""}]}')" "$API/status-page")
  expect "the page's port is open" true "$(printf '%s' "$got" | jq .listening)"
  # Without this, a client that reaches nothing would pass every check below.
  expect "the panel from outside, before restricting it" '200 from Farranest' \
    "$(seen https://farranest.example.com/api/v1/agent/install.sh)"
  ;;
check)
  panel=$2
  until_ok "the panel at $panel" curl -fsS -b "$JAR" "$panel/api/v1/machines"
  until_ok "the status page" curl -fsS https://status.example.com/
  check "the page from outside" 1 "$(outside https://status.example.com/ | grep -c 'Photos' | sed 's/^[1-9].*/1/')"
  for p in /api/v1/bootstrap /api/v1/machines /api/v1/events /api/v1/openapi.json /api/v1/agent/ws \
    /api/v1/agent/install.sh /api/v1/push/none /login /settings /machines /healthz /mcp /index.html; do
    check "status.example.com$p from outside" '404 from Farranest' "$(seen "https://status.example.com$p")"
  done
  check "signing in at status.example.com from outside" '40[45] from Farranest' \
    "$(seen -d '{"username":"e2e","password":"x"}' https://status.example.com/api/v1/auth/login)"
  # By the panel's name, in TLS and in Host, and only in Host. What the proxy
  # answers by itself is fine (Caddy gives an empty 200 to unknown names), but
  # not a redirect to the login page.
  for p in / /api/v1/bootstrap /api/v1/events /api/v1/agent/ws /api/v1/agent/install.sh /api/v1/push/none; do
    check "farranest.example.com$p from outside" '000|200|4[0-9][0-9]' "$(seen "https://farranest.example.com$p")"
    check "farranest.example.com$p from outside, by the page's certificate" '000|200|4[0-9][0-9]' \
      "$(seen -H 'Host: farranest.example.com' "https://status.example.com$p")"
  done
  ;;
esac
exit "$failed"
