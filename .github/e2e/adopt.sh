#!/bin/sh
# The route to <host> ends as a card on Inicio with its URL, adopted from the
# Detected tray if Farranest did not incorporate it by itself, and the card's
# check comes up. With <container>, the main check must follow the service and
# not the login page in front of it: down while the container is stopped, and
# up when it is back.
#   adopt.sh <url> [<container>]
# Env from install.sh: API, JAR, CSRF.
set -eu
url=$1

req() { curl -fsS -b "$JAR" -H "X-Farranest-CSRF: $CSRF" -H 'Content-Type: application/json' "$@"; }

# wait_status <up|down>: checks monitor $mid until it says so.
wait_status() {
  for _ in $(seq 20); do
    hb=$(req -X POST "$API/monitors/$mid/check")
    if [ "$(printf '%s' "$hb" | jq -r .status)" = "$1" ]; then
      echo "card $url: $1 with the container $2"
      return 0
    fi
    sleep 2
  done
  echo "card $url: expected $1 with the container $2, got $hb" >&2
  req "$API/monitors/$mid" >&2
  return 1
}
follow_container() {
  docker stop -t 1 "$1" >/dev/null
  wait_status down stopped
  docker start "$1" >/dev/null
  wait_status up running
}

for _ in $(seq 60); do
  mid=$(req "$API/services" | jq -r --arg u "$url" 'first(.[] | select(.url == $u) | .monitorId // "none") // empty')
  case $mid in
    "")
      # Still in the tray (the route's own candidate, or the container's
      # that took the route's link): adopt it with its checks.
      for id in $(req "$API/discovered" | jq -r --arg u "$url" '.[] | select(.url == $u) | .id'); do
        req -X POST -d '{"createMonitor":true}' "$API/discovered/$id/accept" >/dev/null
      done ;;
    none) ;;
    *)
      status=$(req "$API/monitors/$mid" | jq -r .status)
      if [ "$status" = up ]; then
        echo "card $url: monitor $mid up"
        [ $# -ge 2 ] || exit 0
        follow_container "$2"
        exit 0
      fi ;;
  esac
  req -X POST "$API/discovery/scan" >/dev/null
  sleep 3
done
echo "card $url: monitor ${mid:-missing} not up (status: ${status:-none})" >&2
req "$API/services" >&2
req "$API/discovered" >&2
exit 1
