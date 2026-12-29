#!/bin/sh
# Caddy in front of Farranest and of four whoami: two in a Caddyfile and two
# by caddy-docker-proxy labels (the image reads both), one of each behind
# forward_auth. Steps: see install.sh.
set -eu
. .github/e2e/lib.sh
WHOAMI=traefik/whoami:v1.12.0

# caddyfile: Farranest's sites on stdin, after the sample ones. Caddy uses the
# certificate given in one site for every name it covers, so the examples of
# the docs go in as they are.
caddyfile() {
  # The folder docker-compose.yml mounts into Farranest.
  sudo mkdir -p /etc/caddy
  {
    cat <<'CADDY'
whoami.example.com {
	tls /certs/tls.crt /certs/tls.key
	reverse_proxy whoami:80
}

whoami-private.example.com {
	forward_auth authelia:9091 {
		uri /api/authz/forward-auth
	}
	reverse_proxy whoami-private:80
}
CADDY
    cat
  } | sudo tee /etc/caddy/Caddyfile >/dev/null
}

case $1 in
up)
  start_sign_in_service
  doc reverse-proxy '## Caddy' 1 | caddyfile
  docker run -d --name whoami --network proxy "$WHOAMI" >/dev/null
  docker run -d --name whoami-private --network proxy "$WHOAMI" >/dev/null
  docker run -d --name whoami-labels --network proxy \
    --label caddy=whoami-labels.example.com \
    --label 'caddy.reverse_proxy={{upstreams 80}}' "$WHOAMI" >/dev/null
  docker run -d --name whoami-labels-private --network proxy \
    --label caddy=whoami-labels-private.example.com \
    --label caddy.forward_auth=authelia:9091 \
    --label caddy.forward_auth.uri=/api/authz/forward-auth \
    --label 'caddy.reverse_proxy={{upstreams 80}}' "$WHOAMI" >/dev/null
  docker run -d --name caddy --network proxy --ip 172.30.0.10 -p "$PROXY_IP:443:443" -p "$PROXY_IP:8443:8443" \
    -e CADDY_INGRESS_NETWORKS=proxy \
    -e CADDY_DOCKER_CADDYFILE_PATH=/etc/caddy/Caddyfile \
    -v /var/run/docker.sock:/var/run/docker.sock:ro \
    -v /etc/caddy:/etc/caddy:ro \
    -v "$E2E_WORK/certs:/certs:ro" \
    lucaslorentz/caddy-docker-proxy:2.13.1-alpine >/dev/null
  echo https://farranest.example.com
  ;;
check)
  .github/e2e/discover.sh caddyfile /host/caddy/Caddyfile whoami.example.com 'whoami:80' false
  .github/e2e/discover.sh caddyfile /host/caddy/Caddyfile whoami-private.example.com 'whoami-private:80' true
  .github/e2e/discover.sh caddy-labels "" whoami-labels.example.com 'whoami-labels:80' false
  .github/e2e/discover.sh caddy-labels "" whoami-labels-private.example.com 'whoami-labels-private:80' true
  .github/e2e/adopt.sh https://whoami.example.com
  .github/e2e/adopt.sh https://whoami-private.example.com whoami-private
  .github/e2e/adopt.sh https://whoami-labels-private.example.com whoami-labels-private
  ;;
header)
  secret=$(openssl rand -hex 32)
  doc sign-in '## Caddy with a sign-in service' 1 | sed "s/your-secret/$secret/" >"$E2E_WORK/sign-in-site"
  caddyfile <"$E2E_WORK/sign-in-site"
  sed '1d;$d' "$E2E_WORK/sign-in-site" >"$E2E_WORK/sign-in-inner"
  docker restart caddy >/dev/null
  sign_in_as_alice
  until_ok "the panel behind the sign-in service" req "$API/machines"
  .github/e2e/header.sh caddy "$secret"
  ;;
status)
  page='### Caddy'
  failed=0
  .github/e2e/status.sh publish caddy
  echo "-- the panel on a port of its own"
  { doc status-page "$page" 1; doc status-page "$page" 2; } | caddyfile
  docker restart caddy >/dev/null
  .github/e2e/status.sh check https://farranest.example.com:8443 || failed=1
  echo "-- the panel for private addresses only"
  { doc status-page "$page" 1; doc status-page "$page" 3; } | caddyfile
  docker restart caddy >/dev/null
  .github/e2e/status.sh check https://farranest.example.com || failed=1
  # The example's «route» with the handle blocks of the sign-in service inside.
  echo "-- the same with a sign-in service"
  {
    doc status-page "$page" 1
    doc status-page "$page" 3 | sed "/reverse_proxy/{
      r $E2E_WORK/sign-in-inner
      d
    }"
  } | caddyfile
  docker restart caddy >/dev/null
  .github/e2e/status.sh check https://farranest.example.com || failed=1
  wait_agent "with the panel for private addresses only" || failed=1
  exit "$failed"
  ;;
esac
