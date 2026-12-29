#!/bin/sh
# Installs farranest-agent as a systemd service on Linux.
#
# Usage (this is the command Farranest gives under Machines → Add machine):
#   curl -fsSL https://farranest.home.arpa/api/v1/agent/install.sh | sudo sh -s -- --hub https://farranest.home.arpa --hub-key ed25519:… --token farranestenr_...
# On Farranest's own host (it pairs by itself through /run/farranest/agent.sock):
#   sudo sh install.sh --local --binary ./farranest-agent
#
# Options:
#   --hub URL        Farranest address (required unless --local)
#   --token TOKEN    one-time sign-up token (without it the machine waits for approval)
#   --hub-key KEY    hub key ("ed25519:…") to pin it from the start (required with --hub)
#   --name NAME      name Farranest will show (default: the hostname)
#   --binary PATH    farranest-agent binary already downloaded
#   --version VER    release to download (v1.2.3); default: the latest release
#   --sha256 LIST    SHA-256 the binary must have, by architecture
#                    ("amd64:HEX,arm64:HEX"). The command Farranest gives has it.
#   --from-hub       download the binary from --hub instead of the GitHub release
#   --local          Farranest's own host: no hub or token, through the local socket
#   --smart          read the health of the physical disks (SMART): gives the agent
#                    CAP_SYS_RAWIO (SATA) and CAP_SYS_ADMIN (NVMe) in a separate
#                    drop-in that stays even if you run the script again without --smart.
#                    Needs smartmontools. eMMC disks are read without this.
#   --tasks          let Farranest create, change and delete its tasks here:
#                    scripts that systemd runs as root (/etc/farranest/tasks).
#                    This is the same as giving Farranest root on this machine. It sets
#                    tasks.enabled in agent.yml and a separate drop-in; both stay
#                    even if you run the script again without --tasks.
#   --checks         let Farranest check monitors from here: HTTP, TCP, ping and
#                    DNS requests to this machine's loopback and networks. It sets
#                    checks.enabled in agent.yml, which stays even if you run
#                    the script again without --checks.
#   --yes            ask nothing. It does not turn anything on: what the questions
#                    below offer stays off.
#
# A new install at a terminal asks whether Farranest may change the apps'
# configuration (allow.edit) and run commands a person approves
# (allow.commands). Both are off unless you answer yes, and only agent.yml, on
# this machine, changes them later. An agent.yml that exists is left as it is.
#
# Without --binary it downloads farranest-agent and checksums.txt from the
# GitHub release and checks the SHA-256 (with --from-hub, from --hub instead,
# and only --sha256 checks it).
# The agent then talks only to --hub. It touches nothing outside /usr/local/bin/farranest-agent, /etc/farranest,
# /var/lib/farranest-agent and the agent's systemd/polkit files.
set -eu

HUB="" TOKEN="" HUBKEY="" NAME="" BINARY="" VERSION=latest SHA256="" FROM_HUB=0 LOCAL=0 SMART=0 TASKS=0 CHECKS=0 YES=0 EDIT=false COMMANDS=false
REPO=farravid/farranest
while [ $# -gt 0 ]; do
  case "$1" in
    --hub) HUB=$2; shift 2 ;;
    --token) TOKEN=$2; shift 2 ;;
    --hub-key) HUBKEY=$2; shift 2 ;;
    --name) NAME=$2; shift 2 ;;
    --binary) BINARY=$2; shift 2 ;;
    --version) VERSION=$2; shift 2 ;;
    --sha256)
      [ -n "$2" ] || { echo "--sha256 is empty: copy the whole command again" >&2; exit 2; }
      SHA256=$2; shift 2 ;;
    --from-hub) FROM_HUB=1; shift ;;
    --local) LOCAL=1; shift ;;
    --smart) SMART=1; shift ;;
    --tasks) TASKS=1; shift ;;
    --checks) CHECKS=1; shift ;;
    --yes) YES=1; shift ;;
    *) echo "unknown option: $1" >&2; exit 2 ;;
  esac
done

fail() { echo "farranest-agent: $*" >&2; exit 1; }
[ "$(id -u)" -eq 0 ] || fail "run it as root (sudo)"
command -v systemctl >/dev/null || fail "this script needs systemd"
[ "$LOCAL" -eq 1 ] || [ -n "$HUB" ] || fail "--hub is missing (or --local on Farranest's own host)"
# Without a pinned key the agent would trust whatever answers at --hub the
# first time. An existing agent.yml is kept as it is, so --hub-key changes nothing there.
[ -z "$HUB" ] || [ -n "$HUBKEY" ] || [ -f /etc/farranest/agent.yml ] || fail "--hub-key is missing: copy the whole command from Machines → Add machine"
# Tasks are linked, enabled and started over D-Bus: without polkit, systemd
# only allows that to root.
[ "$TASKS" -eq 0 ] || [ -d /etc/polkit-1/rules.d ] || fail "--tasks needs polkit: install polkitd (apt install polkitd) and run again"
case "$HUB" in
  ""|https://*) ;;
  http://*) if [ -n "$SHA256" ]; then
      echo "farranest-agent: WARNING: --hub without https://. --sha256 protects the binary only if this script and the command reached you by a trusted route, not over http://." >&2
    else
      echo "farranest-agent: WARNING: --hub without https://, the binary arrives unencrypted and anyone on the network could change it. Use it only for tests." >&2
    fi ;;
  *) fail "--hub must start with https://" ;;
esac

case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) fail "unsupported architecture: $(uname -m)" ;;
esac

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
FILE="farranest-agent-linux-$ARCH"
WHAT="the agent downloaded"
if [ -n "$BINARY" ]; then
  # A copy only root can write: what is checked is what is installed.
  WHAT=$BINARY
  cp -- "$BINARY" "$TMP/$FILE" || fail "could not read $BINARY"
  BINARY="$TMP/$FILE"
elif [ "$FROM_HUB" -eq 1 ]; then
  [ -n "$HUB" ] || fail "--from-hub needs --hub"
  URL="${HUB%/}/api/v1/agent/download/linux-$ARCH"
  echo "Downloading $URL"
  curl -fsSL "$URL" -o "$TMP/$FILE" || fail "could not download the binary; download it by hand and use --binary"
  BINARY="$TMP/$FILE"
else
  case "$VERSION" in
    latest) BASE="https://github.com/$REPO/releases/latest/download" ;;
    v*) BASE="https://github.com/$REPO/releases/download/$VERSION" ;;
    *) BASE="https://github.com/$REPO/releases/download/v$VERSION" ;;
  esac
  echo "Downloading $BASE/$FILE"
  if ! { curl -fsSL "$BASE/$FILE" -o "$TMP/$FILE" && curl -fsSL "$BASE/checksums.txt" -o "$TMP/checksums.txt"; }; then
    # --from-hub needs --hub, which --local does not take: on the hub's own
    # host the agent comes out of the hub's image.
    [ "$LOCAL" -eq 1 ] && [ -z "$HUB" ] && fail "could not download the release. Use the agent inside your hub's image; from the folder of docker-compose.yml:
  docker compose cp farranest:/usr/local/share/farranest/agents/$FILE ./farranest-agent
  sudo sh deploy/agent/install.sh --local --binary ./farranest-agent"
    fail "could not download the release; use --from-hub or --binary"
  fi
  # checksums.txt is signed with cosign (keyless); the docs explain how to verify it (add-machines).
  (cd "$TMP" && grep "  $FILE\$" checksums.txt | sha256sum -c --status -) || fail "SHA-256 of $FILE does not match checksums.txt"
  BINARY="$TMP/$FILE"
fi
# The hash came with the command, not with the download.
if [ -n "$SHA256" ]; then
  WANT=$(printf '%s\n' "$SHA256" | tr , '\n' | sed -n "s/^$ARCH://p")
  [ -n "$WANT" ] || fail "--sha256 has no hash for $ARCH"
  [ "$(sha256sum < "$BINARY" | cut -d' ' -f1)" = "$WANT" ] || fail "$WHAT is not the agent this command was made for; nothing was installed.
If Farranest was updated after you copied the command, copy a new one from Machines → Add machine.
If it was not, the file may have been tampered with: do not install it, and report it (https://github.com/$REPO/security)."
fi
install -m 0755 "$BINARY" /usr/local/bin/farranest-agent

# User and group without login.
mkdir -p /etc/sysusers.d /etc/tmpfiles.d
cat > /etc/sysusers.d/farranest-agent.conf <<'EOF'
u farranest-agent - "Farranest agent" /var/lib/farranest-agent /usr/sbin/nologin
EOF
systemd-sysusers /etc/sysusers.d/farranest-agent.conf

if [ "$LOCAL" -eq 1 ]; then
  cat > /etc/tmpfiles.d/farranest-agent.conf <<'EOF'
d /run/farranest 2770 65532 farranest-agent -
EOF
  systemd-tmpfiles --create /etc/tmpfiles.d/farranest-agent.conf
fi

# The script itself comes through stdin (curl | sh), so the answers are read from
# the terminal. Anything but a yes is a no.
ask() {
  printf '%s [y/N] ' "$1" > /dev/tty
  ANSWER=""
  read -r ANSWER < /dev/tty || true
  case "$ANSWER" in y|Y|yes|Yes|YES) return 0 ;; *) return 1 ;; esac
}
if [ "$YES" -eq 0 ] && [ ! -f /etc/farranest/agent.yml ] && (: < /dev/tty > /dev/tty) 2>/dev/null; then
  cat > /dev/tty <<'EOF'

Farranest looks and measures. It can also change this machine, if you let it.
Whoever controls Farranest could then become root here. You can change both
answers later, in /etc/farranest/agent.yml.

EOF
  if ask "Let Farranest change the configuration files of your apps?"; then EDIT=true; fi
  if ask "Let Farranest run, as root, commands that an administrator approves one by one?"; then COMMANDS=true; fi
  if [ "$COMMANDS" = true ] && [ ! -d /etc/polkit-1/rules.d ]; then
    echo "farranest-agent: WARNING: commands need polkit: install polkitd (apt install polkitd) and run again" >&2
  fi
fi

# YAML value in single quotes: a name like "PC: living room" or "#1" does
# not break agent.yml (the agent would not start).
yq() { printf "'%s'" "$(printf '%s' "$1" | sed "s/'/''/g")"; }

# Configuration: not overwritten if it exists (the machine's owner decides it).
install -d -m 0750 -o root -g farranest-agent /etc/farranest
if [ ! -f /etc/farranest/agent.yml ]; then
  {
    echo "# Generated by install.sh. Reference: deploy/agent/agent.example.yml"
    [ -n "$HUB" ] && echo "hub: $(yq "$HUB")"
    [ -n "$TOKEN" ] && echo "token: $(yq "$TOKEN")"
    [ -n "$HUBKEY" ] && echo "hubKey: $(yq "$HUBKEY")"
    [ -n "$NAME" ] && echo "name: $(yq "$NAME")"
    echo "power: auto"
    echo "units:"
    echo "  match: [auto]"
    echo "  # Units Farranest may restart (closed list). After changing it:"
    echo "  #   farranest-agent polkit > /etc/polkit-1/rules.d/50-farranest-agent.rules"
    echo "  restartable: []"
    echo "allow:"
    echo "  # Farranest may change the files apps declare, inside compose.roots."
    echo "  edit: $EDIT"
    echo "  # Farranest may run, as root, commands that an administrator approves one by one."
    echo "  # After changing it, write the polkit rule again (above) and restart the agent."
    echo "  commands: $COMMANDS"
  } > /etc/farranest/agent.yml
  chown root:farranest-agent /etc/farranest/agent.yml
  chmod 0640 /etc/farranest/agent.yml
else
  echo "/etc/farranest/agent.yml already exists: left as it is"
fi

# Farranest tasks: their folder, tasks.enabled and the drop-in that lets the agent write it.
# Before the polkit rule, which is generated from agent.yml.
if [ "$TASKS" -eq 1 ]; then
  install -d -m 0750 -o farranest-agent -g farranest-agent /etc/farranest/tasks
  if ! grep -q '^tasks:' /etc/farranest/agent.yml; then
    printf '\ntasks:\n  # Farranest creates, changes and deletes its tasks here (install.sh --tasks).\n  enabled: true\n' >> /etc/farranest/agent.yml
  elif ! sed -n '/^tasks:/,/^[a-z]/p' /etc/farranest/agent.yml | grep -q '^ *enabled: *true'; then
    echo "farranest-agent: WARNING: agent.yml already has a tasks section: set tasks.enabled to true there and run this again" >&2
  fi
  mkdir -p /etc/systemd/system/farranest-agent.service.d
  cat > /etc/systemd/system/farranest-agent.service.d/tasks.conf <<'EOF'
# Written by install.sh --tasks: the agent writes Farranest's tasks, which
# systemd runs as root. Delete it (and daemon-reload) to take that away.
[Service]
ReadWritePaths=-/etc/farranest/tasks
EOF
fi

if [ "$CHECKS" -eq 1 ]; then
  if ! grep -q '^checks:' /etc/farranest/agent.yml; then
    printf '\nchecks:\n  # Farranest checks monitors from here (install.sh --checks).\n  enabled: true\n' >> /etc/farranest/agent.yml
  elif ! sed -n '/^checks:/,/^[a-z]/p' /etc/farranest/agent.yml | grep -q '^ *enabled: *true'; then
    echo "farranest-agent: WARNING: agent.yml already has a checks section: set checks.enabled to true there and restart the agent" >&2
  fi
fi

# Create the identity as the agent's user before anything runs the agent as
# root (polkit, below), which would leave identity.json unreadable for it. And
# before the service starts, or both would write it at once. chown: an earlier
# version of this script did leave it to root.
install -d -m 0700 -o farranest-agent -g farranest-agent /var/lib/farranest-agent
KNOWN=0
[ ! -f /var/lib/farranest-agent/identity.json ] || KNOWN=1
[ ! -f /var/lib/farranest-agent/identity.json ] || chown -h farranest-agent:farranest-agent /var/lib/farranest-agent/identity.json
FINGERPRINT=$(runuser -u farranest-agent -- /usr/local/bin/farranest-agent fingerprint -config /etc/farranest/agent.yml 2>/dev/null) || FINGERPRINT=""

# Polkit rule generated from units.restartable (empty: restarts nothing).
if [ -d /etc/polkit-1/rules.d ]; then
  /usr/local/bin/farranest-agent polkit -config /etc/farranest/agent.yml > /etc/polkit-1/rules.d/50-farranest-agent.rules
  chmod 0644 /etc/polkit-1/rules.d/50-farranest-agent.rules
fi

cat > /etc/systemd/system/farranest-agent.service <<'EOF'
# Copy of deploy/systemd/farranest-agent.service (keep them equal).
[Unit]
Description=Farranest: metrics, containers and systemd agent
Wants=network-online.target
After=network-online.target dbus.service

[Service]
Type=simple
User=farranest-agent
Group=farranest-agent
SupplementaryGroups=systemd-journal
ExecStart=/usr/local/bin/farranest-agent run -config /etc/farranest/agent.yml
Restart=always
RestartSec=10s
TimeoutStopSec=10s
StateDirectory=farranest-agent
StateDirectoryMode=0700
ConfigurationDirectoryMode=0750
ConfigurationDirectory=farranest
CapabilityBoundingSet=CAP_DAC_READ_SEARCH CAP_SYS_PTRACE
AmbientCapabilities=CAP_DAC_READ_SEARCH CAP_SYS_PTRACE
SystemCallFilter=@system-service
SystemCallFilter=~ptrace process_vm_readv process_vm_writev
SystemCallArchitectures=native
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
InaccessiblePaths=-/etc/shadow -/etc/shadow- -/etc/gshadow -/etc/gshadow- -/etc/ssh -/etc/ssl/private
DevicePolicy=closed
DeviceAllow=char-195 rw
PrivateTmp=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectClock=yes
ProtectHostname=yes
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK
UMask=0077

[Install]
WantedBy=multi-user.target
EOF
# SMART: smartctl inherits the agent's capabilities. CAP_SYS_ADMIN is broad,
# so only with --smart, on machines with physical disks. An existing drop-in
# keeps what its owner changed; it only gains the device lines, without which
# the unit above hides the disks.
SMART_CONF=/etc/systemd/system/farranest-agent.service.d/smart.conf
if [ -f "$SMART_CONF" ]; then
  SMART=1
  if ! grep -q '^DeviceAllow=' "$SMART_CONF"; then
    cat >> "$SMART_CONF" <<'EOF'

# Added by install.sh: the agent's unit closes every device not named here.
[Service]
DeviceAllow=block-* r
DeviceAllow=char-nvme rw
EOF
    echo "farranest-agent: added the disks (DeviceAllow) to $SMART_CONF"
  fi
  echo "$SMART_CONF already exists: the rest is left as it is. To write it again, delete it and run this with --smart"
elif [ "$SMART" -eq 1 ]; then
  mkdir -p "${SMART_CONF%/*}"
  cat > "$SMART_CONF" <<'EOF'
# Written by install.sh --smart: read the health of the disks (SMART).
# smartctl inherits these capabilities: SATA needs CAP_SYS_RAWIO and NVMe
# CAP_SYS_ADMIN. Delete it (and daemon-reload) to take them away.
[Service]
CapabilityBoundingSet=CAP_SYS_RAWIO CAP_SYS_ADMIN
AmbientCapabilities=CAP_SYS_RAWIO CAP_SYS_ADMIN
# systemd 251 and earlier close every device as soon as ProtectClock= is on,
# so the disks are named: SATA, SAS and eMMC are block devices, NVMe is not.
# A RAID controller needs a line of its own (its name is in /proc/devices).
DeviceAllow=block-* r
DeviceAllow=char-nvme rw
EOF
fi
if [ "$SMART" -eq 1 ]; then
  [ -x /usr/sbin/smartctl ] || command -v smartctl >/dev/null ||
    echo "farranest-agent: WARNING: smartctl is missing; install smartmontools to read the disks' SMART" >&2
fi

systemctl daemon-reload
systemctl enable farranest-agent.service
# restart, not start: run again to update, the old binary would keep running.
systemctl restart farranest-agent.service

echo
echo "farranest-agent installed. Fingerprint of this machine:"
if [ -n "$FINGERPRINT" ]; then echo "$FINGERPRINT"; else echo "(it will show in: journalctl -u farranest-agent)"; fi
if [ "$KNOWN" -eq 1 ] && [ "$LOCAL" -eq 0 ]; then
  echo "This machine keeps its identity. If Farranest doesn't show it yet, approve it there after checking that the fingerprint matches."
  echo "If it was removed from Farranest, delete /var/lib/farranest-agent/identity.json and /etc/farranest/agent.yml and run this again with a new token."
elif [ -z "$TOKEN" ] && [ "$LOCAL" -eq 0 ]; then
  echo "No sign-up token: approve the machine in Farranest after checking that the fingerprint matches."
fi
