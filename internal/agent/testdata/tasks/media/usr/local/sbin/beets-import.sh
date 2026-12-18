#!/bin/bash
# Imports the albums left in the incoming folder into the music library,
# quietly and without moving the files.
set -euo pipefail

cd /opt/stacks/music
docker compose exec -T beets beet import -q -C /music/incoming
