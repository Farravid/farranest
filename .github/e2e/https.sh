#!/bin/sh
# Farranest behind HTTPS with the default FARRANEST_COOKIE_SECURE: the session
# cookie is Secure, signing in works, and events and the agent pass the proxy.
#   https.sh <monitor id>
# Env from install.sh: HUB, API, JAR, CSRF, E2E_WORK.
set -eu
. .github/e2e/lib.sh

expect "Farranest's address" 'https://.*' "$HUB"
expect "setup leaves a Secure session cookie" TRUE \
  "$(awk '$6 == "__Host-farranest_session" { print $4 }' "$JAR")"
expect "no warning about cookies over http" false "$(curl -fsS "$API/bootstrap" | jq .cookieWarning)"

jar=$(mktemp)
expect "signing in with the password" 200 "$(curl -sS -o /dev/null -w '%{http_code}' -c "$jar" \
  -H 'Content-Type: application/json' -d "$(jq -nc --arg p "$E2E_PASSWORD" '{username: "e2e", password: $p}')" "$API/auth/login")"
expect "the new session's user" e2e "$(curl -fsS -b "$jar" "$API/bootstrap" | jq -r .user.username)"

expect "the agent's hub address" "$HUB" "$(sudo grep -oE 'https?://[a-z.]+' /etc/farranest/agent.yml | sort -u)"

events=$(mktemp)
curl -sSN --max-time 60 -b "$JAR" "$API/events" >"$events" &
stream=$!
until_ok "the event stream opens" grep -q '^: connected' "$events"
req -X POST "$API/monitors/$1/check" >/dev/null
sleep 3
got=$(grep -c "^data: {\"monitorId\":$1," "$events" || true)
kill "$stream" 2>/dev/null || true
expect "heartbeats of monitor $1 received within 3 s of its check" '[1-9][0-9]*' "$got"
