#!/bin/bash
# Sends a push notice for every site whose certificate expires within 14 days.
set -euo pipefail

SITES=(wiki.home.arpa music.home.arpa push.home.arpa)
PUSH="https://push.home.arpa/message"
TOKEN_FILE=/etc/cert-check/app-token

[[ -s "$TOKEN_FILE" ]] || { echo "missing the app token in $TOKEN_FILE" >&2; exit 1; }

for s in "${SITES[@]}"; do
  end=$(echo | openssl s_client -connect "$s:443" -servername "$s" 2>/dev/null | openssl x509 -noout -enddate | cut -d= -f2)
  if (( $(date -d "$end" +%s) - $(date +%s) < 14 * 86400 )); then
    curl -fsS -X POST "$PUSH" -H "X-Gotify-Key: $(< "$TOKEN_FILE")" \
      -F title="Certificate" -F message="$s expires on $end" >/dev/null
  fi
done
