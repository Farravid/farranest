#!/bin/bash
# Exports every wiki page in the format given in $1 (markdown or html) to the
# folder the file sync shares with the laptops.
set -euo pipefail

FORMAT="${1:-markdown}"
OUT=/srv/share/wiki-export
mkdir -p "$OUT"
cd /opt/stacks/wiki
docker compose exec -T wiki node export.js --format "$FORMAT" --out /export
rsync -a --delete /opt/stacks/wiki/export/ "$OUT/"
