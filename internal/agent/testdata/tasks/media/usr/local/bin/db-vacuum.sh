#!/bin/bash
# VACUUM ANALYZE of every app database, and a full REINDEX when the last one is
# older than $1 days.
set -euo pipefail

DAYS="${1:-7}"
STAMP=/var/lib/db-vacuum/reindexed
cd /opt/stacks/db
for db in $(docker compose exec -T postgres psql -U postgres -Atc "select datname from pg_database where not datistemplate"); do
  docker compose exec -T postgres vacuumdb -U postgres --analyze -d "$db"
done
if [[ ! -e "$STAMP" || -n "$(find "$STAMP" -mtime +"$DAYS")" ]]; then
  docker compose exec -T postgres reindexdb -U postgres --all
  mkdir -p "$(dirname "$STAMP")" && touch "$STAMP"
fi
