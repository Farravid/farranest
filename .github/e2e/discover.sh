#!/bin/sh
# Points Farranest's discovery at one reverse proxy, as Settings › Discovery
# does, and waits for the route to <host> on the homelab map with the upstream
# the proxy's own configuration gives it, marked as protected or not.
#   discover.sh <kind> <endpoint> <host> <upstream ERE> <protected: true|false> [<user> <secret>]
# Env from install.sh: API, JAR, CSRF.
set -eu
kind=$1 endpoint=$2 host=$3 upstream=$4 protected=$5

req() { curl -fsS -b "$JAR" -H "X-Farranest-CSRF: $CSRF" -H 'Content-Type: application/json' "$@"; }

body=$(jq -nc --arg e "$endpoint" '{enabled: true, endpoint: $e}')
if [ $# -ge 7 ]; then
  body=$(printf '%s' "$body" | jq -c --arg u "$6" --arg s "$7" '. + {user: $u, secret: $s}')
fi
req -X PUT -d "$body" "$API/discovery/providers/$kind" >/dev/null

for _ in $(seq 60); do
  st=$(req "$API/discovery/providers" | jq -c --arg k "$kind" '.[] | select(.kind == $k)')
  got=$(req "$API/homelab?layer=route" | jq -r --arg h "$host" '.nodes[]? | select(.props.host == $h) | "\(.props.upstream) protected=\(.props.protected // false)"')
  if [ "$(printf '%s' "$st" | jq -r .status)" = ok ] && printf '%s\n' "$got" | grep -qxE "($upstream) protected=$protected"; then
    echo "$kind: $host -> $got"
    exit 0
  fi
  req -X POST "$API/discovery/scan" >/dev/null
  sleep 3
done
echo "$kind: no route $host -> /$upstream/ with protected=$protected (provider: $st; map: ${got:-none})" >&2
exit 1
