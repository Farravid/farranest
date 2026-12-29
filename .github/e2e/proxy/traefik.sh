#!/bin/sh
# Traefik in front of Farranest and of two whoami, one of them behind
# forwardAuth, all by Docker labels. Steps: see install.sh.
set -eu
. .github/e2e/lib.sh
WHOAMI=traefik/whoami:v1.12.0
DYN=$E2E_WORK/traefik

# labels <name>: puts a block of the docs (stdin), as printed there, in the
# farranest service.
labels() {
  { printf 'services:\n  farranest:\n'; cat; } >"$E2E_WORK/compose.d/$1.yml"
}
# The docs give some labels as lines to add to the ones already there.
more_labels() { { echo '    labels:'; cat; } | labels "$1"; }
apply() { compose up -d --wait --wait-timeout 120 farranest >&2; }

case $1 in
up)
  start_sign_in_service
  mkdir "$DYN"
  cat >"$DYN/tls.yml" <<'YAML'
tls:
  certificates:
    - certFile: /certs/tls.crt
      keyFile: /certs/tls.key
YAML
  chmod -R a+rX "$DYN"
  doc reverse-proxy '## Traefik' 1 | labels 30-traefik
  apply
  docker run -d --name whoami --network proxy \
    --label traefik.enable=true \
    --label 'traefik.http.routers.whoami.rule=Host(`whoami.example.com`)' \
    --label traefik.http.routers.whoami.entrypoints=websecure \
    --label traefik.http.routers.whoami.tls=true \
    --label traefik.http.services.whoami.loadbalancer.server.port=80 \
    "$WHOAMI" >/dev/null
  docker run -d --name whoami-private --network proxy \
    --label traefik.enable=true \
    --label 'traefik.http.routers.whoami-private.rule=Host(`whoami-private.example.com`)' \
    --label traefik.http.routers.whoami-private.entrypoints=websecure \
    --label traefik.http.routers.whoami-private.tls=true \
    --label traefik.http.routers.whoami-private.middlewares=sign-in \
    --label traefik.http.middlewares.sign-in.forwardauth.address=http://authelia:9091/api/authz/forward-auth \
    --label traefik.http.services.whoami-private.loadbalancer.server.port=80 \
    "$WHOAMI" >/dev/null
  # api.insecure only so that discovery has an API to read on a throwaway
  # runner; the docs say not to use it.
  docker run -d --name traefik --network proxy --ip 172.30.0.10 -p "$PROXY_IP:443:443" -p "$PROXY_IP:8443:8443" \
    -v /var/run/docker.sock:/var/run/docker.sock:ro \
    -v "$DYN:/etc/traefik/dynamic:ro" \
    -v "$E2E_WORK/certs:/certs:ro" \
    traefik:v3.8.3 \
    --entrypoints.websecure.address=:443 \
    --entrypoints.lan.address=:8443 \
    --api.insecure=true \
    --providers.docker.exposedbydefault=false \
    --providers.docker.network=proxy \
    --providers.file.directory=/etc/traefik/dynamic >/dev/null
  echo https://farranest.example.com
  ;;
check)
  .github/e2e/discover.sh traefik-labels "" whoami.example.com 'http://whoami:80' false
  .github/e2e/discover.sh traefik-labels "" whoami-private.example.com 'http://whoami-private:80' true
  .github/e2e/adopt.sh https://whoami.example.com
  .github/e2e/adopt.sh https://whoami-private.example.com whoami-private
  # Labels off: the routes must now come from the API (the server's IP), not
  # linger from the labels.
  req -X PUT -d '{"enabled":false}' "$API/discovery/providers/traefik-labels" >/dev/null
  .github/e2e/discover.sh traefik-api http://traefik:8080 whoami.example.com 'http://[0-9.]+:80' false
  .github/e2e/discover.sh traefik-api http://traefik:8080 whoami-private.example.com 'http://[0-9.]+:80' true
  ;;
header)
  secret=$(openssl rand -hex 32)
  h='## Traefik with a sign-in service'
  doc sign-in "$h" 1 | sed "s/your-secret/$secret/" >"$DYN/farranest.yml"
  doc sign-in "$h" 2 | labels 40-sign-in
  sign_in_as_alice
  apply
  until_ok "the panel behind the sign-in service" req "$API/machines"
  .github/e2e/header.sh traefik "$secret"
  ;;
status)
  page='### Traefik'
  failed=0
  .github/e2e/status.sh publish traefik
  echo "-- the panel on an entry point of its own"
  rm "$E2E_WORK/compose.d/40-sign-in.yml"
  doc status-page "$page" 1 | labels 30-traefik
  apply
  .github/e2e/status.sh check https://farranest.example.com:8443 || failed=1
  echo "-- the panel for private addresses only"
  doc status-page "$page" 2 | more_labels 50-private
  apply
  .github/e2e/status.sh check https://farranest.example.com || failed=1
  echo "-- the same with a sign-in service"
  doc sign-in '## Traefik with a sign-in service' 2 | labels 40-sign-in
  doc status-page "$page" 3 | more_labels 60-both
  apply
  .github/e2e/status.sh check https://farranest.example.com || failed=1
  wait_agent "with the panel for private addresses only" || failed=1
  exit "$failed"
  ;;
esac
