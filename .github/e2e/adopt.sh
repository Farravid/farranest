#!/bin/sh
# The route to <host> ends as a card on Inicio with its URL, adopted from the
# Detected tray if Farranest did not incorporate it by itself, and the card's
# check comes up.
#   adopt.sh <url>
# Env from install.sh: API, JAR, CSRF.
set -eu
url=$1

req() { curl -fsS -b "$JAR" -H "X-Farranest-CSRF: $CSRF" -H 'Content-Type: application/json' "$@"; }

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
