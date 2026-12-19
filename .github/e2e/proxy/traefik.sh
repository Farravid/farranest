#!/bin/sh
# Traefik in front of Farranest (file provider) and of a whoami (Docker
# labels).
#   traefik.sh up     start it all, print the URL Farranest is served at
#   traefik.sh check  discovery finds the route by labels (traefik-labels),
#                     then, with labels off, by Traefik's API (traefik-api)
set -eu
NET=farranest_default

case $1 in
up)
  dyn=$(mktemp -d)
  cat >"$dyn/farranest.yml" <<'YAML'
http:
  routers:
    farranest:
      rule: Host(`farranest.example.com`)
      service: farranest
  services:
    farranest:
      loadBalancer:
        servers:
          - url: http://farranest:8080
YAML
  chmod -R a+rX "$dyn"
  docker run -d --name whoami --network "$NET" \
    --label traefik.enable=true \
    --label 'traefik.http.routers.whoami.rule=Host(`whoami.example.com`)' \
    --label traefik.http.services.whoami.loadbalancer.server.port=80 \
    traefik/whoami:v1.12.0 >/dev/null
  docker run -d --name traefik --network "$NET" -p 80:80 \
    -v /var/run/docker.sock:/var/run/docker.sock:ro \
    -v "$dyn:/etc/traefik/dynamic:ro" \
    traefik:v3.8.3 \
    --entrypoints.web.address=:80 \
    --api.insecure=true \
    --providers.docker.exposedbydefault=false \
    --providers.docker.network="$NET" \
    --providers.file.directory=/etc/traefik/dynamic >/dev/null
  echo http://farranest.example.com
  ;;
check)
  .github/e2e/discover.sh traefik-labels "" whoami.example.com 'http://whoami:80'
  .github/e2e/adopt.sh http://whoami.example.com
  # Labels off: the route must now come from the API (the server's IP), not
  # linger from the labels.
  curl -fsS -b "$JAR" -H "X-Farranest-CSRF: $CSRF" -H 'Content-Type: application/json' \
    -X PUT -d '{"enabled":false}' "$API/discovery/providers/traefik-labels" >/dev/null
  .github/e2e/discover.sh traefik-api http://traefik:8080 whoami.example.com 'http://[0-9.]+:80'
  ;;
esac
