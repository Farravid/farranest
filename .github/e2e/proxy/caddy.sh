#!/bin/sh
# Caddy in front of Farranest and of two whoami: one routed in a Caddyfile,
# the other by caddy-docker-proxy labels (the image reads both).
#   caddy.sh up     start it all, print the URL Farranest is served at
#   caddy.sh check  discovery finds both routes (caddyfile, caddy-labels)
set -eu
NET=farranest_default
WHOAMI=traefik/whoami:v1.12.0

case $1 in
up)
  # The folder docker-compose.yml mounts into Farranest.
  sudo mkdir -p /etc/caddy
  sudo tee /etc/caddy/Caddyfile >/dev/null <<'CADDY'
http://farranest.example.com {
	reverse_proxy farranest:8080
}

http://whoami.example.com {
	reverse_proxy whoami:80
}
CADDY
  docker run -d --name whoami --network "$NET" "$WHOAMI" >/dev/null
  docker run -d --name whoami-labels --network "$NET" \
    --label caddy=http://whoami-labels.example.com \
    --label 'caddy.reverse_proxy={{upstreams 80}}' "$WHOAMI" >/dev/null
  docker run -d --name caddy --network "$NET" -p 80:80 \
    -e CADDY_INGRESS_NETWORKS="$NET" \
    -e CADDY_DOCKER_CADDYFILE_PATH=/etc/caddy/Caddyfile \
    -v /var/run/docker.sock:/var/run/docker.sock:ro \
    -v /etc/caddy:/etc/caddy:ro \
    lucaslorentz/caddy-docker-proxy:2.13.1-alpine >/dev/null
  echo http://farranest.example.com
  ;;
check)
  .github/e2e/discover.sh caddyfile /host/caddy/Caddyfile whoami.example.com 'whoami:80'
  .github/e2e/discover.sh caddy-labels "" whoami-labels.example.com 'whoami-labels:80'
  .github/e2e/adopt.sh http://whoami.example.com
  ;;
esac
