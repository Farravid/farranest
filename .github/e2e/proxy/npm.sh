#!/bin/sh
# Nginx Proxy Manager in front of Farranest and of a whoami, both proxy hosts
# created through NPM's API as its UI does.
#   npm.sh up     start it all, print the URL Farranest is served at
#   npm.sh check  discovery finds the whoami host (npm)
set -eu
NET=farranest_default
NPM_USER=admin@example.com
NPM_PASS=e2e-npm-password
ADMIN=http://127.0.0.1:81/api

case $1 in
up)
  docker run -d --name whoami --network "$NET" traefik/whoami:v1.12.0 >/dev/null
  docker run -d --name npm --network "$NET" -p 80:80 -p 127.0.0.1:81:81 \
    -v npm-data:/data -v npm-letsencrypt:/etc/letsencrypt \
    -e INITIAL_ADMIN_EMAIL="$NPM_USER" -e INITIAL_ADMIN_PASSWORD="$NPM_PASS" \
    jc21/nginx-proxy-manager:2.17.1 >/dev/null
  for _ in $(seq 90); do
    curl -fsS "$ADMIN/" >/dev/null 2>&1 && break
    sleep 2
  done
  token=$(curl -fsS -H 'Content-Type: application/json' \
    -d "$(jq -nc --arg i "$NPM_USER" --arg s "$NPM_PASS" '{identity: $i, secret: $s}')" \
    "$ADMIN/tokens" | jq -r .token)
  for h in farranest.example.com=farranest:8080 whoami.example.com=whoami:80; do
    domain=${h%%=*} fwd=${h#*=}
    jq -nc --arg d "$domain" --arg h "${fwd%:*}" --argjson p "${fwd#*:}" \
      '{domain_names: [$d], forward_scheme: "http", forward_host: $h, forward_port: $p,
        allow_websocket_upgrade: true, access_list_id: 0, certificate_id: 0,
        block_exploits: false, caching_enabled: false, ssl_forced: false,
        http2_support: false, hsts_enabled: false, hsts_subdomains: false,
        advanced_config: "", locations: [], meta: {}}' |
      curl -fsS -H "Authorization: Bearer $token" -H 'Content-Type: application/json' \
        -d @- "$ADMIN/nginx/proxy-hosts" >/dev/null
  done
  echo http://farranest.example.com
  ;;
check)
  .github/e2e/discover.sh npm http://npm:81 whoami.example.com 'http://whoami:80' "$NPM_USER" "$NPM_PASS"
  .github/e2e/adopt.sh http://whoami.example.com
  ;;
esac
