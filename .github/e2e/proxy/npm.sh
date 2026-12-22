#!/bin/sh
# Nginx Proxy Manager in front of Farranest and of two whoami, one of them
# behind an access list, created through NPM's API as its UI does. Steps: see
# install.sh.
set -eu
. .github/e2e/lib.sh
WHOAMI=traefik/whoami:v1.12.0
NPM_USER=admin@example.com
NPM_PASS_FILE=$E2E_WORK/npm-pass
ADMIN=http://127.0.0.1:81/api

login() {
  token=$(curl -fsS -H 'Content-Type: application/json' \
    -d "$(jq -nc --arg i "$NPM_USER" --arg s "$(cat "$NPM_PASS_FILE")" '{identity: $i, secret: $s}')" \
    "$ADMIN/tokens" | jq -r .token)
}
# npm <method> <path> [curl options]
npm() {
  method=$1 path=$2
  shift 2
  curl -sS --fail-with-body -X "$method" -H "Authorization: Bearer $token" "$ADMIN/nginx/$path" "$@"
}
npm_json() { npm "$1" "$2" -H 'Content-Type: application/json' -d "$3"; }

# host <domain> <forward host:port> <access list> [<advanced> <locations>]:
# creates the proxy host, or changes it if there is one.
host() {
  body=$(jq -nc --arg d "$1" --arg h "${2%:*}" --argjson p "${2#*:}" --argjson acl "$3" \
    --argjson cert "$(cat "$E2E_WORK/npm-cert")" --arg adv "${4:-}" --argjson loc "${5:-[]}" \
    '{domain_names: [$d], forward_scheme: "http", forward_host: $h, forward_port: $p,
      allow_websocket_upgrade: true, access_list_id: $acl, certificate_id: $cert,
      block_exploits: false, caching_enabled: false, ssl_forced: true,
      http2_support: true, hsts_enabled: false, hsts_subdomains: false,
      advanced_config: $adv, locations: $loc, meta: {}}')
  id=$(npm GET proxy-hosts | jq --arg d "$1" '.[] | select(.domain_names == [$d]) | .id')
  if [ -n "$id" ]; then
    got=$(npm_json PUT "proxy-hosts/$id" "$body")
  else
    got=$(npm_json POST proxy-hosts "$body")
  fi
  # NPM saves a host that nginx refuses, and says so here.
  expect "nginx takes the host $1" null "$(printf '%s' "$got" | jq -c .meta.nginx_err)" >&2
}
# location <path> <lines>: a custom location to Farranest.
location() {
  jq -nc --arg p "$1" --arg c "$2" \
    '{path: $p, advanced_config: $c, forward_scheme: "http", forward_host: "farranest", forward_port: 8080}'
}

case $1 in
up)
  openssl rand -hex 16 >"$NPM_PASS_FILE"
  start_sign_in_service
  docker run -d --name whoami --network proxy "$WHOAMI" >/dev/null
  docker run -d --name whoami-private --network proxy "$WHOAMI" >/dev/null
  docker run -d --name npm --network proxy --ip 172.30.0.10 -p 443:443 -p 127.0.0.1:81:81 \
    -v npm-data:/data -v npm-letsencrypt:/etc/letsencrypt \
    -e INITIAL_ADMIN_EMAIL="$NPM_USER" -e INITIAL_ADMIN_PASSWORD="$(cat "$NPM_PASS_FILE")" \
    jc21/nginx-proxy-manager:2.17.1 >/dev/null || start_again npm
  until_ok "Nginx Proxy Manager starts" curl -fsS "$ADMIN/"
  login
  cert=$(npm_json POST certificates '{"provider":"other","nice_name":"e2e"}' | jq .id)
  npm POST "certificates/$cert/upload" -F "certificate=@$E2E_WORK/certs/tls.crt" \
    -F "certificate_key=@$E2E_WORK/certs/tls.key" >/dev/null
  echo "$cert" >"$E2E_WORK/npm-cert"
  list=$(npm_json POST access-lists "$(jq -nc --arg p "$(openssl rand -hex 16)" \
    '{name: "family", satisfy_any: false, pass_auth: false, clients: [], items: [{username: "alice", password: $p}]}')" | jq .id)
  host farranest.example.com farranest:8080 0
  host whoami.example.com whoami:80 0
  host whoami-private.example.com whoami-private:80 "$list"
  echo https://farranest.example.com
  ;;
check)
  pass=$(cat "$NPM_PASS_FILE")
  .github/e2e/discover.sh npm http://npm:81 whoami.example.com 'http://whoami:80' false "$NPM_USER" "$pass"
  .github/e2e/discover.sh npm http://npm:81 whoami-private.example.com 'http://whoami-private:80' true "$NPM_USER" "$pass"
  .github/e2e/adopt.sh https://whoami.example.com
  .github/e2e/adopt.sh https://whoami-private.example.com whoami-private
  ;;
header)
  login
  secret=$(openssl rand -hex 32)
  h='#### Nginx Proxy Manager with a sign-in service'
  doc install "$h" 1 >"$E2E_WORK/npm-advanced"
  root=$(doc install "$h" 2 | sed "s/your-secret/$secret/")
  machines=$(doc install "$h" 3)
  { location / "$root"; location /api/v1/agent/ "$machines"; location /api/v1/push/ "$machines"; } |
    jq -sc . >"$E2E_WORK/npm-locations"
  host farranest.example.com farranest:8080 0 "$(cat "$E2E_WORK/npm-advanced")" "$(cat "$E2E_WORK/npm-locations")"
  sign_in_as_alice
  until_ok "the panel behind the sign-in service" req "$API/machines"
  .github/e2e/header.sh npm "$secret"
  ;;
status)
  login
  failed=0
  .github/e2e/status.sh publish npm
  # The access list of status-page.md.
  list=$(npm_json POST access-lists '{"name":"private addresses","satisfy_any":false,"pass_auth":false,"items":[],
    "clients":[{"directive":"allow","address":"10.0.0.0/8"},{"directive":"allow","address":"172.16.0.0/12"},
    {"directive":"allow","address":"192.168.0.0/16"}]}' | jq .id)
  host status.example.com farranest:8081 0
  echo "-- the panel for private addresses only"
  host farranest.example.com farranest:8080 "$list"
  .github/e2e/status.sh check https://farranest.example.com || failed=1
  echo "-- the same with a sign-in service"
  host farranest.example.com farranest:8080 "$list" "$(cat "$E2E_WORK/npm-advanced")" "$(cat "$E2E_WORK/npm-locations")"
  .github/e2e/status.sh check https://farranest.example.com || failed=1
  wait_agent "with the panel for private addresses only" || failed=1
  exit "$failed"
  ;;
esac
