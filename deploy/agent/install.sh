#!/bin/sh
# Instala farranest-agent como servicio de systemd en Linux.
#
# Uso (es el comando que da Farranest en Máquinas → Añadir máquina):
#   curl -fsSL https://farranest.home.arpa/api/v1/agent/install.sh | sudo sh -s -- --hub https://farranest.home.arpa --token farranestenr_...
# En el propio host de Farranest (se empareja solo por /run/farranest/agent.sock):
#   sudo sh install.sh --local --binary ./farranest-agent
#
# Opciones:
#   --hub URL        dirección de Farranest (obligatoria salvo con --local)
#   --token TOKEN    token de alta de un solo uso (sin él la máquina queda pendiente de aprobación)
#   --hub-key KEY    clave del hub («ed25519:…») para fijarla desde el principio
#   --name NOMBRE    nombre que verá Farranest (por defecto, el hostname)
#   --binary RUTA    binario farranest-agent ya descargado
#   --version VER    release to download (v1.2.3); default: the latest release
#   --from-hub       download the binary from --hub instead of the GitHub release
#   --local          host de Farranest: sin hub ni token, por el socket local
#   --smart          leer la salud de los discos físicos (SMART): da al agente
#                    CAP_SYS_RAWIO (SATA) y CAP_SYS_ADMIN (NVMe) en un drop-in
#                    aparte, que se queda aunque repitas el script sin --smart.
#                    Necesita smartmontools. Los eMMC se leen sin esto.
#   --tasks          dejar que Farranest cree, cambie y borre sus tareas aquí:
#                    scripts que systemd ejecuta como root (/etc/farranest/tasks).
#                    Equivale a dar root a Farranest en esta máquina. Pone
#                    tasks.enabled en agent.yml y un drop-in aparte; se queda
#                    aunque repitas el script sin --tasks.
#
# Without --binary it downloads farranest-agent and checksums.txt from the
# GitHub release and checks the SHA-256 (with --from-hub, from --hub instead).
# The agent then talks only to --hub. No toca nada fuera de /usr/local/bin/farranest-agent, /etc/farranest,
# /var/lib/farranest-agent y los ficheros de systemd/polkit del agente.
set -eu

HUB="" TOKEN="" HUBKEY="" NAME="" BINARY="" VERSION=latest FROM_HUB=0 LOCAL=0 SMART=0 TASKS=0
REPO=farravid/farranest
while [ $# -gt 0 ]; do
  case "$1" in
    --hub) HUB=$2; shift 2 ;;
    --token) TOKEN=$2; shift 2 ;;
    --hub-key) HUBKEY=$2; shift 2 ;;
    --name) NAME=$2; shift 2 ;;
    --binary) BINARY=$2; shift 2 ;;
    --version) VERSION=$2; shift 2 ;;
    --from-hub) FROM_HUB=1; shift ;;
    --local) LOCAL=1; shift ;;
    --smart) SMART=1; shift ;;
    --tasks) TASKS=1; shift ;;
    *) echo "opción desconocida: $1" >&2; exit 2 ;;
  esac
done

fail() { echo "farranest-agent: $*" >&2; exit 1; }
[ "$(id -u)" -eq 0 ] || fail "hay que ejecutarlo como root (sudo)"
command -v systemctl >/dev/null || fail "este script necesita systemd"
[ "$LOCAL" -eq 1 ] || [ -n "$HUB" ] || fail "falta --hub (o --local en el host de Farranest)"
# Las tareas se enlazan, activan y lanzan por D-Bus: sin polkit, systemd solo
# se lo permite a root.
[ "$TASKS" -eq 0 ] || [ -d /etc/polkit-1/rules.d ] || fail "--tasks necesita polkit: instala polkitd (apt install polkitd) y repite"
case "$HUB" in
  ""|https://*) ;;
  http://*) echo "farranest-agent: AVISO: --hub sin https://, el binario llega sin cifrar y cualquiera en la red podría cambiarlo. Úsalo solo en pruebas." >&2 ;;
  *) fail "--hub debe empezar por https://" ;;
esac

case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) fail "arquitectura no soportada: $(uname -m)" ;;
esac

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
FILE="farranest-agent-linux-$ARCH"
if [ -z "$BINARY" ] && [ "$FROM_HUB" -eq 1 ]; then
  [ -n "$HUB" ] || fail "--from-hub needs --hub"
  URL="${HUB%/}/api/v1/agent/download/linux-$ARCH"
  echo "Downloading $URL"
  curl -fsSL "$URL" -o "$TMP/$FILE" || fail "could not download the binary; download it by hand and use --binary"
  BINARY="$TMP/$FILE"
elif [ -z "$BINARY" ]; then
  case "$VERSION" in
    latest) BASE="https://github.com/$REPO/releases/latest/download" ;;
    v*) BASE="https://github.com/$REPO/releases/download/$VERSION" ;;
    *) BASE="https://github.com/$REPO/releases/download/v$VERSION" ;;
  esac
  echo "Downloading $BASE/$FILE"
  { curl -fsSL "$BASE/$FILE" -o "$TMP/$FILE" && curl -fsSL "$BASE/checksums.txt" -o "$TMP/checksums.txt"; } ||
    fail "could not download the release; use --from-hub or --binary"
  # checksums.txt is signed with cosign (keyless); README explains how to verify it.
  (cd "$TMP" && grep "  $FILE\$" checksums.txt | sha256sum -c --status -) || fail "SHA-256 of $FILE does not match checksums.txt"
  BINARY="$TMP/$FILE"
fi
install -m 0755 "$BINARY" /usr/local/bin/farranest-agent

# Usuario y grupo sin login.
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

# Valor YAML entre comillas simples: un nombre como «PC: salón» o «#1» no
# rompe agent.yml (el agente no arrancaría).
yq() { printf "'%s'" "$(printf '%s' "$1" | sed "s/'/''/g")"; }

# Configuración: no se sobrescribe si ya existe (la decide el dueño de la máquina).
install -d -m 0750 -o root -g farranest-agent /etc/farranest
if [ ! -f /etc/farranest/agent.yml ]; then
  {
    echo "# Generado por install.sh. Referencia: deploy/agent/agent.example.yml"
    [ -n "$HUB" ] && echo "hub: $(yq "$HUB")"
    [ -n "$TOKEN" ] && echo "token: $(yq "$TOKEN")"
    [ -n "$HUBKEY" ] && echo "hubKey: $(yq "$HUBKEY")"
    [ -n "$NAME" ] && echo "name: $(yq "$NAME")"
    echo "power: auto"
    echo "units:"
    echo "  match: [auto]"
    echo "  # Unidades que Farranest puede reiniciar (lista cerrada). Tras cambiarla:"
    echo "  #   farranest-agent polkit > /etc/polkit-1/rules.d/50-farranest-agent.rules"
    echo "  restartable: []"
  } > /etc/farranest/agent.yml
  chown root:farranest-agent /etc/farranest/agent.yml
  chmod 0640 /etc/farranest/agent.yml
else
  echo "/etc/farranest/agent.yml ya existe: se deja como está"
fi

# Tareas de Farranest: su carpeta, tasks.enabled y el drop-in que la deja escribir.
# Antes de la regla de polkit, que se genera desde agent.yml.
if [ "$TASKS" -eq 1 ]; then
  install -d -m 0750 -o farranest-agent -g farranest-agent /etc/farranest/tasks
  grep -q '^tasks:' /etc/farranest/agent.yml || printf '\ntasks:\n  # Farranest crea, cambia y borra aquí sus tareas (install.sh --tasks).\n  enabled: true\n' >> /etc/farranest/agent.yml
  mkdir -p /etc/systemd/system/farranest-agent.service.d
  cat > /etc/systemd/system/farranest-agent.service.d/tasks.conf <<'EOF'
# Escrito por install.sh --tasks: el agente escribe las tareas de Farranest, que
# systemd ejecuta como root. Bórralo (y daemon-reload) para quitárselo.
[Service]
ReadWritePaths=-/etc/farranest/tasks
EOF
fi

# Regla de polkit generada desde units.restartable (vacía: no reinicia nada).
if [ -d /etc/polkit-1/rules.d ]; then
  /usr/local/bin/farranest-agent polkit -config /etc/farranest/agent.yml > /etc/polkit-1/rules.d/50-farranest-agent.rules
  chmod 0644 /etc/polkit-1/rules.d/50-farranest-agent.rules
fi

cat > /etc/systemd/system/farranest-agent.service <<'EOF'
# Copia de deploy/systemd/farranest-agent.service (mantener iguales).
[Unit]
Description=Farranest: agente de métricas, contenedores y systemd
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
# SMART: smartctl hereda las capacidades del agente. CAP_SYS_ADMIN es amplia;
# por eso solo con --smart, en las máquinas con discos físicos.
if [ "$SMART" -eq 1 ]; then
  mkdir -p /etc/systemd/system/farranest-agent.service.d
  cat > /etc/systemd/system/farranest-agent.service.d/smart.conf <<'EOF'
# Escrito por install.sh --smart: leer la salud de los discos (SMART).
# smartctl hereda estas capacidades: SATA necesita CAP_SYS_RAWIO y NVMe
# CAP_SYS_ADMIN. Bórralo (y daemon-reload) para quitárselas.
[Service]
CapabilityBoundingSet=CAP_SYS_RAWIO CAP_SYS_ADMIN
AmbientCapabilities=CAP_SYS_RAWIO CAP_SYS_ADMIN
EOF
  [ -x /usr/sbin/smartctl ] || command -v smartctl >/dev/null ||
    echo "farranest-agent: AVISO: falta smartctl; instala smartmontools para leer el SMART de los discos" >&2
fi

systemctl daemon-reload
systemctl enable farranest-agent.service
# restart, not start: run again to update, the old binary would keep running.
systemctl restart farranest-agent.service

echo
echo "farranest-agent instalado. Huella de esta máquina:"
runuser -u farranest-agent -- /usr/local/bin/farranest-agent fingerprint -config /etc/farranest/agent.yml 2>/dev/null \
  || echo "(se mostrará en: journalctl -u farranest-agent)"
if [ -z "$TOKEN" ] && [ "$LOCAL" -eq 0 ]; then
  echo "Sin token de alta: aprueba la máquina en Farranest comprobando que la huella coincide."
fi
