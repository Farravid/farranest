#!/bin/sh
# Updates of an app that migrates its data, applied by the installed agent: a
# good one, two that fail after migrating, and three cut halfway. What counts
# is what is left on the machine: the container, its data and systemd's units.
# Env from install.sh: HUB, API, JAR, CSRF, PINS, E2E_WORK.
set -eu
. .github/e2e/lib.sh

APPS=/opt/appdata
COPIES=/var/lib/farranest-agent/copias # spanish:ok, existing name
REG=registry.example.com:5443
# Copying this much takes the runner a few seconds, enough to cut it halfway.
BIG_MB=3072

# --- the registry ---

echo "127.0.0.1 registry.example.com" | sudo tee -a /etc/hosts >/dev/null
sudo mkdir -p "/etc/docker/certs.d/$REG"
sudo cp my-ca.crt "/etc/docker/certs.d/$REG/ca.crt"
docker run -d --name e2e-registry -p 5443:5443 -v "$E2E_WORK/certs:/certs:ro" \
  -e REGISTRY_HTTP_ADDR=:5443 -e REGISTRY_HTTP_TLS_CERTIFICATE=/certs/tls.crt \
  -e REGISTRY_HTTP_TLS_KEY=/certs/tls.key registry:2 >/dev/null
until_ok "the registry answers" curl -fsS --cacert my-ca.crt "https://$REG/v2/"

# --- the app ---

# SCHEMA is the one an image understands. A newer image migrates the data when
# it starts; an older one refuses data it does not know, so that data left
# migrated shows.
mkdir "$E2E_WORK/app"
cat >"$E2E_WORK/app/app.sh" <<'APP'
#!/bin/sh
trap 'exit 0' TERM
have=$(cat /data/schema)
if [ "$have" -gt "$SCHEMA" ]; then
  echo "the data has schema $have and this version only knows $SCHEMA"
  exit 1
fi
if [ "$have" -lt "$SCHEMA" ]; then
  echo "$SCHEMA" >/data/schema
  echo migrated >>/data/db/items
  chown 0:0 /data/db/items
  chmod 644 /data/db/items
  rm /data/db/old-index
  echo new >/data/db/new-index
fi
if [ "$BROKEN" = 1 ]; then
  echo "cannot go on after migrating"
  exit 1
fi
echo "serving schema $SCHEMA"
while :; do sleep 1; done
APP
cat >"$E2E_WORK/app/Dockerfile" <<'APP'
FROM busybox:1.37
ARG SCHEMA BROKEN
ENV SCHEMA=$SCHEMA BROKEN=$BROKEN
COPY --chmod=755 app.sh /app.sh
CMD ["/app.sh"]
APP

# publish <repo:tag> <schema> <broken>
publish() {
  docker build -q --provenance=false --build-arg SCHEMA="$2" --build-arg BROKEN="$3" \
    -t "$REG/$1" "$E2E_WORK/app" >/dev/null
  docker push -q "$REG/$1" >/dev/null
}

data() {
  echo "/var/lib/docker/volumes/e2e-$1_data/_data"
}

# create_app <name> <repo:tag>: writes its compose file and data, and starts it.
create_app() {
  sudo mkdir -p "$APPS/e2e-$1"
  sudo tee "$APPS/e2e-$1/compose.yml" >/dev/null <<YAML
services:
  app:
    image: $REG/$2
    restart: unless-stopped
    volumes:
      - data:/data
volumes:
  data:
YAML
  sudo docker compose --progress quiet -f "$APPS/e2e-$1/compose.yml" create
  d=$(data "$1")
  sudo mkdir "$d/db"
  echo 1 | sudo tee "$d/schema" >/dev/null
  printf 'one\ntwo\n' | sudo tee "$d/db/items" >/dev/null
  head -c 100000 /dev/urandom | sudo tee "$d/db/old-index" >/dev/null
  sudo ln -s items "$d/db/current"
  sudo chown 999:998 "$d/db" "$d/db/items"
  sudo chown 70:70 "$d/db/old-index"
  sudo chmod 2750 "$d/db"
  sudo chmod 600 "$d/db/items"
  sudo chmod 440 "$d/db/old-index"
  if [ "$1" = big ]; then
    sudo dd if=/dev/zero of="$d/blob" bs=1M count="$BIG_MB" status=none
  fi
  sudo docker compose --progress quiet -f "$APPS/e2e-$1/compose.yml" up -d
}

# tree <folder>: every file with its owner, mode and content.
tree() {
  sudo sh -c 'cd "$1" && find . -printf "%p %y %m %U:%G %l\n" | sort && find . -type f -print0 | sort -z | xargs -0 sha256sum' sh "$1"
}

# --- looking at the machine ---

# running <name>: the tag of its container, if it runs and has not been
# restarting.
running() {
  docker inspect -f '{{.State.Running}} {{.RestartCount}} {{.Config.Image}}' "e2e-$1-app-1" |
    sed -n 's/^true 0 .*://p' | grep .
}
runs() {
  [ "$(running "$1")" = "$2" ]
}

# as_before <name> <tag>: it runs that version with the data it had.
as_before() {
  until_ok "$1 runs $2" runs "$1" "$2"
  sleep 3 # a version that refuses its data would be restarting by now
  expect "$1: the version that runs" "$2" "$(running "$1")"
  expect "$1: the version in the compose file" ".*:$2" "$(grep image: "$APPS/e2e-$1/compose.yml")"
  tree "$(data "$1")" >"$E2E_WORK/$1.now"
  if ! diff "$E2E_WORK/$1.before" "$E2E_WORK/$1.now" >&2; then
    echo "FAILED: $1: the data are not the ones from before" >&2
    return 1
  fi
  echo "ok: $1: the data are the ones from before, with their owners and modes"
}

no_copy() {
  ! sudo sh -c 'ls -d "$1" "$1".*' sh "$COPIES/run-$1" 2>/dev/null
}
no_units() {
  [ -z "$(systemctl list-units --all --plain --no-legend 'farranest-copy-*' 'farranest-check-*' 'farranest-restore-*')" ]
}
# clean <run>: neither its copy nor any unit of it is left.
clean() {
  until_ok "the copy of run $1 is deleted" no_copy "$1"
  until_ok "no unit of a copy is left" no_units
  expect "failed units" 0 "$(systemctl list-units --state=failed --plain --no-legend 'farranest*' | wc -l)"
}

# --- updates ---

# apply <name> <tag>: prints the run's id.
apply() {
  answer=$(req --no-fail --fail-with-body -d "{\"tag\":\"$2\"}" "$API/updates/$(container_id "e2e-$1-app-1")/apply") || {
    echo "FAILED: apply $2 to $1: $answer" >&2
    return 1
  }
  echo "$answer" | jq -r .id
}
run() {
  curl -fsS -b "$JAR" "$API/updates/runs/$1"
}
# ended <run> <state> [diagnosis]: waits for its end and checks it.
ended() {
  state=
  for _ in $(seq 150); do
    # The hub may be restarting.
    state=$(run "$1" 2>/dev/null | jq -r .state) || state=
    case $state in succeeded | failed | reverted | revert_failed) break ;; esac
    sleep 2
  done
  run "$1" | jq -r '"run \(.id): \(.state): \(.diagnosis)", (.steps[] | "  \(.name) \(.status): \(.message)")'
  expect "run $1 ends" "$2" "$state"
  if [ -n "${3:-}" ]; then
    expect "and says why" "$3" "$(run "$1" | jq -r .diagnosis)"
  fi
}
backed_up() {
  expect "run $1 copied the data" ok "$(run "$1" | jq -r '.steps[] | select(.name == "backup") | .status')"
}

copying() {
  systemctl list-units --all --plain --no-legend 'farranest-copy-*' |
    grep -qE '^farranest-copy-[0-9a-f]{12}\.service .* activating '
}
# soon <what> <command...>: until_ok without the wait between tries.
soon() {
  what=$1
  shift
  for _ in $(seq 600); do
    "$@" >/dev/null 2>&1 && return 0
    sleep 0.1
  done
  echo "FAILED: $what" >&2
  return 1
}
# halfway: the copy is being made, with the app stopped.
halfway() {
  expect "the app during the copy" false "$(docker inspect -f '{{.State.Running}}' e2e-big-app-1)"
  copying || {
    echo "FAILED: the copy ended before it could be cut: raise BIG_MB" >&2
    return 1
  }
}

# --- setup ---

publish good:1.0.0 1 0
publish good:1.0.1 2 0
publish bad:1.0.0 1 0
publish bad:1.0.1 2 1
publish moving:stable 1 0
create_app good good:1.0.0
create_app bad bad:1.0.0
create_app moving moving:stable
create_app big good:1.0.0
for a in good bad moving big; do
  runs "$a" 1.0.0 || runs "$a" stable
  tree "$(data "$a")" >"$E2E_WORK/$a.before"
done

# The tag moves in the registry only: this machine keeps the image it runs.
old_image=$(docker inspect -f '{{.Image}}' e2e-moving-app-1)
publish moving:stable 2 1
new_image=$(docker image inspect -f '{{.Id}}' "$REG/moving:stable")
docker tag "$old_image" "$REG/moving:stable"
docker image rm "$REG/good:1.0.1" "$REG/bad:1.0.1" >/dev/null

# Copying data needs the tasks' permission; changing the compose file, the one
# to change apps.
sudo mkdir -p "$APPS"
reinstall_agent --tasks
agent_reads_docker
allow_edit
for a in good bad moving big; do
  until_ok "Farranest lists $a" container_id "e2e-$a-app-1"
done
curl -fsS -b "$JAR" "$API/settings/updates" |
  jq '. + {enabled: true, verifySeconds: 60, deployTimeoutSeconds: 60, registries: [], releaseNotes: {github: false}}
    | .git |= {provider, url, repos}' >"$E2E_WORK/updates.json"
req -X PUT -d "@$E2E_WORK/updates.json" "$API/settings/updates" >/dev/null
req -X POST "$API/updates/check" >/dev/null
# offered <name> <kind of change>, in the app's compose file.
offered() {
  curl -fsS -b "$JAR" "$API/updates/$(container_id "e2e-$1-app-1")" |
    jq -e --arg c "$2" '.source == "compose" and .available.change == $c'
}
until_ok "the patch of good is offered" offered good patch
until_ok "the patch of bad is offered" offered bad patch
until_ok "the new image of moving is offered" offered moving digest
until_ok "the patch of big is offered" offered big patch

# --- three updates nobody cuts, side by side ---

good=$(apply good 1.0.1)
bad=$(apply bad 1.0.1)
moving=$(apply moving stable)

echo "== a patch that migrates its data"
ended "$good" succeeded
backed_up "$good"
expect "good: the version that runs" 1.0.1 "$(running good)"
expect "good: the version in the compose file" '.*:1\.0\.1' "$(grep image: "$APPS/e2e-good/compose.yml")"
expect "good: its schema" 2 "$(sudo cat "$(data good)/schema")"
expect "good: its data" 'one two migrated' "$(sudo cat "$(data good)/db/items" | xargs)"
copy=$(sudo find "$COPIES/run-$good" -name schema -printf '%h\n')
tree "$copy" >"$E2E_WORK/good.copy"
diff "$E2E_WORK/good.before" "$E2E_WORK/good.copy" >&2
echo "ok: good: the copy has the data from before"

echo "== a patch that migrates its data and fails"
ended "$bad" reverted '.*its data as they were before updating.*'
backed_up "$bad"
as_before bad 1.0.0
clean "$bad"

echo "== another image under the same tag, which migrates and fails"
ended "$moving" reverted '.*its data as they were before updating.*'
backed_up "$moving"
expect "the new image got here" "$new_image" "$(docker image inspect -f '{{.Id}}' "$new_image")"
as_before moving stable
expect "moving: the image that runs" "$old_image" "$(docker inspect -f '{{.Image}}' e2e-moving-app-1)"
expect "moving: the image of the tag" "$old_image" "$(docker image inspect -f '{{.Id}}' "$REG/moving:stable")"
clean "$moving"

echo "== the agent dies during the copy"
id=$(apply big 1.0.1)
soon "the copy starts" copying
halfway
since=$(date +%s)
sudo systemctl kill -s KILL farranest-agent
connected_since "$since" "after dying"
ended "$id" failed '.*agent stopped answering while it backed up the data.*The version was not changed.*'
as_before big 1.0.0
clean "$id"

echo "== the hub restarts during the copy"
# Farranest looked at the app while its agent was away.
req -X POST "$API/updates/check" >/dev/null
until_ok "the patch of big is offered again" offered big patch
id=$(apply big 1.0.1)
soon "the copy starts" copying
halfway
compose restart farranest
ended "$id" failed '.*restarted halfway through the update before changing anything.*'
as_before big 1.0.0
clean "$id"

echo "== the hub restarts right after deploying"
id=$(apply big 1.0.1)
soon "the new version starts" runs big 1.0.1
compose restart farranest
ended "$id" 'reverted|succeeded'
backed_up "$id"
if [ "$state" = reverted ]; then
  as_before big 1.0.0
  clean "$id"
else
  # Farranest had already seen it running and went on verifying.
  expect "big: the version that runs" 1.0.1 "$(running big)"
  expect "big: its data" 'one two migrated' "$(sudo cat "$(data big)/db/items" | xargs)"
fi
