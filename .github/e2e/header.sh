#!/bin/sh
# Sign-in by trusted header with a proxy secret, with the docs' example for
# the proxy already in place. Only a visitor the sign-in service lets in, and
# only through the proxy, may be signed in.
#   header.sh <proxy container> <secret>
# Env from install.sh: HUB, API, JAR, CSRF, E2E_WORK.
set -eu
. .github/e2e/lib.sh
proxy=$1 secret=$2 failed=0
S=X-Farranest-Proxy-Secret
WRONG=0000000000000000000000000000000000000000000000000000000000000000

req -X PUT -d "$(jq -nc --arg s "$secret" \
  '{proxy: {enabled: true, header: "Remote-User", trustedIp: "172.30.0.10", secret: $s}}')" \
  "$API/settings/auth" >/dev/null

# who <curl command...>: who Farranest says the visitor is, «nobody», or the
# status code when the proxy does not let the request reach it.
who() {
  out=$("$@" -s -w '\n%{http_code}') || true
  case ${out##*
} in
  200) printf '%s\n' "$out" | sed '$d' | jq -r '.user.username // "nobody"' 2>/dev/null || echo "not Farranest's API" ;;
  *) echo "HTTP ${out##*
}" ;;
  esac
}
check() { expect "$@" || failed=1; }

direct() { who docker run --rm --network "$1" curlimages/curl:8.18.0 http://farranest:8080/api/v1/bootstrap "$2" "$3" "$4" "$5"; }
from_proxy="container:$proxy"
check "proxy's address, right secret" alice "$(direct "$from_proxy" -H "Remote-User: alice" -H "$S: $secret")"
check "proxy's address, no secret" nobody "$(direct "$from_proxy" -H "Remote-User: alice" -H "X-Other: 1")"
check "proxy's address, wrong secret" nobody "$(direct "$from_proxy" -H "Remote-User: alice" -H "$S: $WRONG")"
check "another container, right secret" nobody "$(direct proxy -H "Remote-User: alice" -H "$S: $secret")"

me() { who curl "$@" "$API/bootstrap"; }
check "signed in at the sign-in service" alice "$(me -b session=alice)"
check "signed in, sends another user" alice "$(me -b session=alice -H 'Remote-User: mallory')"
check "signed in, sends a wrong secret" alice "$(me -b session=alice -H "$S: $WRONG")"
check "not signed in" 'HTTP 302' "$(me)"
check "not signed in, sends a user" 'HTTP 302' "$(me -H 'Remote-User: mallory')"
check "not signed in, sends a user and the right secret" 'HTTP 302' "$(me -H 'Remote-User: mallory' -H "$S: $secret")"
check "let in without a name" nobody "$(me -b session=guest)"
check "let in without a name, sends a user" nobody "$(me -b session=guest -H 'Remote-User: mallory')"
check "let in without a name, sends a user and the right secret" nobody \
  "$(me -b session=guest -H 'Remote-User: mallory' -H "$S: $secret")"

# The stream stays open: --max-time ends it, and the code has arrived by then.
events() { curl -s -o /dev/null -w '%{http_code}' --max-time 4 "$@" "$API/events" || true; }
check "events, signed in" 200 "$(events -b session=alice)"
check "events, not signed in, sends a user" 302 "$(events -H 'Remote-User: mallory' -H "$S: $secret")"
check "events, let in without a name, sends a user" 401 "$(events -b session=guest -H 'Remote-User: mallory')"

# The paths that skip the sign-in service answer without it, and don't lead to
# the panel. Nothing here sees whether they still carry the visitor's user.
code() { curl -s -o /dev/null -w '%{http_code}' --path-as-is "$@"; }
check "install.sh without signing in" 200 "$(code "$API/agent/install.sh")"
check "push URL without signing in reaches Farranest" 404 "$(code "$API/push/none")"
check "panel through the agents' path" '30[0-9]|40[0-9]' \
  "$(code -H 'Remote-User: mallory' -H "$S: $secret" "$API/agent/../machines")"
check "panel through the agents' path, encoded" '30[0-9]|40[0-9]' \
  "$(code -H 'Remote-User: mallory' -H "$S: $secret" "$API/agent/%2e%2e/machines")"
wait_agent "past the sign-in service" || failed=1
check "accounts created by the header" alice \
  "$(req "$API/users" | jq -r '[.[].username | select(. != "e2e")] | join(" ")')"
exit "$failed"
