# Farranest

Panel autoalojado para el homelab. Reúne en un solo sitio lo que hoy hacen
varias herramientas: un inicio con todos tus servicios (descubiertos solos),
la vigilancia de que responden con avisos por ntfy que no te despiertan por un
fallo puntual, las máquinas con sus GPU, contenedores y servicios de systemd,
y, en las próximas fases, inventario de la red y actualizaciones de
contenedores que no rompen nada.

- **Cero telemetría.** Farranest solo se conecta a lo que tú configuras, y te lo
  enseña en *Ajustes → Conexiones salientes*. El modo aislado corta todo lo
  opcional.
- **Seguro por defecto.** Login obligatorio, argon2id, TOTP, sin acceso directo
  a Docker, contenedor sin root y de solo lectura. Detalles en
  [SECURITY.md](SECURITY.md).
- **Ligero.** Un binario Go con SQLite. Objetivo: menos de 150 MB de RAM con
  50 servicios vigilados.

- **Se configura solo.** Lo que detecta (servicios, contenedores, máquinas,
  rutas de Caddy) lo incorpora con valores sensatos; tú revisas un resumen y
  apruebas solo lo irreversible.

Estado: **fases 1 y 2** (Inicio, Disponibilidad, Máquinas y contenedores).


## Instalación en 5 minutos

Necesitas Docker con el plugin `compose` y un proxy inverso con HTTPS (Caddy,
Traefik, Nginx Proxy Manager…) delante de Farranest.

```sh
git clone <este repositorio> farranest && cd farranest/app
openssl rand -base64 32 > secrets/farranest_secret_key.txt
chmod 600 secrets/farranest_secret_key.txt
docker compose up -d --build
```

El compose publica Farranest solo en `127.0.0.1:8080`. Apunta tu proxy a `farranest:8080`
si está en la misma red de Docker, o a `http://127.0.0.1:8080` si corre en el
host, y abre la dirección HTTPS. El asistente
de primer arranque te guía:

1. **Crear la cuenta de administración** (contraseña de 10 caracteres o más).
2. **Conectar Docker**: ya viene apuntando al proxy de socket del compose
   (`tcp://socket-proxy:2375`). Los contenedores aparecen en la bandeja
   *Detectados* para aceptarlos con un clic.
3. **Avisos por ntfy**: servidor (el tuyo o `https://ntfy.sh`), tema y, si hace
   falta, token. Botón para mandar una prueba.
4. **IA** (opcional): URL base, modelo y clave. Si tienes Ollama o llama.cpp en
   la red, Farranest lo encuentra y lo deja apuntado pero **apagado**: no le manda
   nada hasta que una persona lo apruebe en el resumen de Inicio o lo active en
   *Ajustes → IA*.

> **¿Solo quieres probar por `http://` en tu red?** Los navegadores descartan
> las cookies `Secure` fuera de HTTPS (salvo en `localhost`), así que no podrías
> iniciar sesión. Descomenta `FARRANEST_COOKIE_SECURE: "false"` en
> `docker-compose.yml` mientras pruebas y vuelve a quitarlo después. Farranest avisa
> en la pantalla de acceso si detecta esta situación.

### Detrás de un proxy inverso

- Indica la IP o red del proxy en `FARRANEST_TRUSTED_PROXIES` para que Farranest vea la IP
  real de quien entra (límite de intentos, lista de sesiones).
- Rellena *Ajustes → General → URL pública* (por ejemplo
  `https://farranest.home.arpa`): se usa en los enlaces de los avisos y en OIDC.
- El flujo de eventos en vivo usa SSE: desactiva el buffering para
  `/api/v1/events` si tu proxy lo hace (Nginx: `proxy_buffering off`).

Ejemplo con Caddy:

```
farranest.home.arpa {
    reverse_proxy farranest:8080
}
```

### Inicio de sesión único

- **OIDC** (Authentik, Authelia, Keycloak, Pocket ID…): *Ajustes → Seguridad*.
  URI de retorno: `https://<tu-farranest>/api/v1/auth/oidc/callback`.
- **Cabecera de confianza**: si tu proxy ya autentica, Farranest puede aceptar su
  cabecera (`Remote-User`), pero solo desde la IP exacta del proxy.

## Modo demostración

Para ver todas las pantallas llenas sin tocar tu red:

```sh
docker run --rm -p 127.0.0.1:8080:8080 -e FARRANEST_DEMO=1 -e FARRANEST_COOKIE_SECURE=false farranest:latest
```

Entra en `http://localhost:8080` con **admin / farranest-demo**. Hay 21 servicios
en cinco grupos, uno caído (responde la página de login de Authelia), uno
degradado (429), uno en mantenimiento, un certificado a punto de caducar, una
copia nocturna por push, la bandeja de detectados con tres propuestas,
máquinas y el tiempo. Las comprobaciones están simuladas y los avisos no salen
de la máquina.

La carpeta `dist/` (la interfaz compilada) también se puede servir como web
estática sin el binario: entonces arranca una vista previa con estos mismos
datos simulados en el navegador y una banda que lo indica.

## Variables de entorno

Todas aceptan también la forma `NOMBRE_FILE=/ruta` para leer el valor de un
fichero (Docker secrets).

| Variable | Por defecto | Para qué |
|---|---|---|
| `FARRANEST_SECRET_KEY` | — (obligatoria) | Clave con la que se cifran los secretos guardados. 32 bytes aleatorios. |
| `FARRANEST_ADDR` | `127.0.0.1:8080` (la imagen Docker usa `:8080` dentro del contenedor) | Dirección y puerto de escucha. |
| `FARRANEST_DATA_DIR` | `/data` | Carpeta de la base de datos SQLite. |
| `FARRANEST_DOCKER_HOST` | `tcp://socket-proxy:2375` | Dónde está la API de Docker para leer (también `unix:///ruta`). |
| `FARRANEST_DOCKER_OPS_HOST` | `tcp://socket-proxy-ops:2375` | Proxy que solo permite arrancar, parar y reiniciar contenedores. Vacío: esas acciones no están disponibles en este host. |
| `FARRANEST_AGENT_SOCKET` | `/run/farranest/agent.sock` | Socket por el que el agente nativo de este host se empareja solo. |
| `FARRANEST_DOCKER_PRUNE_HOST` | `tcp://socket-proxy-prune:2375` | Proxy que solo permite podar imágenes colgantes y la caché de compilación. Vacío: la poda no está disponible. |
| `FARRANEST_SCANNER_SOCKET` | `/run/farranest/scanner.sock` | Socket por el que se conecta `farranest-scanner`. |
| `FARRANEST_DOCKER_UPDATER_HOST` | `tcp://socket-proxy-updater:2375` | Proxy para actualizar en el sitio (perfil `updater`, apagado por defecto). Vacío: no se actualiza en el sitio. |
| `FARRANEST_READ_ONLY` | `0` | `1`: modo solo lectura (ver abajo). Farranest vigila, pero no reinicia, para, poda, actualiza ni ejecuta runbooks. |
| `FARRANEST_AGENT_DIST` | `/usr/local/share/farranest/agents` | Binarios del agente que el hub ofrece para descargar al dar de alta una máquina. |
| `FARRANEST_UPDATES_AUTO` | `patch` | Hasta dónde se actualiza solo un contenedor sin etiquetas de actualización (`none`, `digest`, `patch`, `minor`, `major`). `none`: solo avisa, como WUD con los contenedores que no tenían disparador. |
| `FARRANEST_COOKIE_SECURE` | `true` | `false` solo para probar por HTTP en la LAN. |
| `FARRANEST_TRUSTED_PROXIES` | — | IPs o redes (CIDR) de tus proxies, separadas por comas. |
| `FARRANEST_DEMO` | `0` | `1` carga los datos de demostración y simula las comprobaciones. |
| `FARRANEST_CLAUDE_BIN` | `claude` en el `PATH` | Dónde está el CLI de Claude Code, para las conexiones de IA «Claude Code». Farranest no lo incluye: es software de Anthropic con licencia propia (https://code.claude.com/docs/en/legal-and-compliance); si lo quieres, instálalo tú y acepta sus términos. |
| `FARRANEST_LOG_LEVEL` | `info` | `debug`, `info`, `warn` o `error`. |
| `HTTPS_PROXY` / `HTTP_PROXY` | — | Proxy (por ejemplo, el de un contenedor VPN) para las conexiones salientes: ntfy, webhook, latido, tiempo, IA. |
| `NO_PROXY` | — | Destinos que van directos, separados por comas (`localhost,.home.arpa,10.0.0.0/8`). Las comprobaciones a tus servicios siempre van directas. |

«Ajustes → Conexiones salientes» muestra para cada destino si va directo o por
qué proxy (`host:puerto`, sin credenciales).

### Modo solo lectura

Para desplegar Farranest con datos reales sin que pueda tocar nada:

```yaml
    environment:
      FARRANEST_READ_ONLY: "1"
```

y quita del compose `socket-proxy-ops`, `socket-proxy-prune` y
`socket-proxy-updater` (y sus `depends_on`). Con `FARRANEST_READ_ONLY=1`:

- Farranest ignora `FARRANEST_DOCKER_OPS_HOST`, `FARRANEST_DOCKER_PRUNE_HOST` y
  `FARRANEST_DOCKER_UPDATER_HOST`: solo usa el proxy de lectura (`FARRANEST_DOCKER_HOST`,
  con `POST=0`), que únicamente hace `GET`.
- La API responde `403 read_only` a arrancar, parar y reiniciar contenedores,
  reiniciar unidades de systemd, podar Docker, aplicar o revertir
  actualizaciones y abrir el PR de un arreglo, venga de quien venga: una
  persona, una clave de API, el MCP, el chat, una aprobación de ntfy o el
  propio Farranest.
- Los runbooks solo se pueden simular (`dryRun`); una ejecución real responde
  `403 read_only`, así que tampoco salen sus llamadas `http`.
- El piloto nunca actualiza ni lanza runbooks ante un aviso. Lo que solo cambia
  a Farranest (añadir comprobaciones, nombrar dispositivos, ajustar umbrales,
  archivar) sigue igual; si tampoco lo quieres, pulsa «Pausar piloto».
- Las actualizaciones se pueden buscar, pero nunca se aplican ni revierten.

Sigue funcionando todo lo que mira: descubrimiento, Disponibilidad, avisos,
métricas de los agentes, red, mapa y, si la apruebas, la IA. La IA que Farranest
encuentre en la red no se usa hasta que una persona la aprueba en Inicio.

## Configurar servicios con etiquetas Docker

Sin tocar la interfaz:

```yaml
services:
  jellyfin:
    image: jellyfin/jellyfin
    labels:
      farranest.name: "Jellyfin"
      farranest.group: "Multimedia"
      farranest.icon: "jellyfin"
      farranest.url: "https://jellyfin.home.arpa"
      # farranest.enable: "false"   # para que Farranest lo ignore
```

Sin etiquetas, Farranest usa el nombre del servicio de compose, el proyecto como
grupo, el nombre de la imagen como icono y el primer puerto publicado como
dirección.

## Vigilar un cron o una copia de seguridad

Crea una comprobación de tipo **push** y llama a su enlace al terminar:

```sh
restic backup /datos && curl -fsS "https://farranest.home.arpa/api/v1/push/<token>?msg=ok"
# o para informar de un fallo:
curl -fsS "https://farranest.home.arpa/api/v1/push/<token>?status=down&msg=sin+espacio"
```

Si no llega en *intervalo + periodo de gracia* (`grace`, por defecto 5 min),
cuenta como un fallo y sigue la misma confirmación que el resto (N fallos
seguidos con reintentos). Úsalo también como latido del agente de IA: si Hermes
llama a su push cada 5 minutos y deja de hacerlo, Farranest avisa.

```sh
# en el bucle de Hermes / n8n, cada 5 minutos
curl -fsS "https://farranest.home.arpa/api/v1/push/<token>?msg=Hermes+atento"
```

## Agentes de IA y automatizaciones (API)

Farranest está pensado para que lo maneje un agente (vía n8n o MCP) tanto
como una persona. Crea una clave en *Ajustes → Claves de API* (o por la API)
con solo los permisos que necesita:

| Permiso | Para qué |
|---|---|
| `read` | Ver servicios, monitores, incidencias, historial. |
| `logs` | Leer los logs de los contenedores. |
| `restart` | Abrir ventanas de mantenimiento; arrancar, parar y reiniciar contenedores; reiniciar las unidades de systemd de la lista cerrada de cada agente. |
| `update` | Actualizar y revertir (fase 5). |
| `destructive` | Borrar servicios y monitores. |
| `admin` | Cambiar configuración, usuarios y claves (usuarios, claves, ajustes, fuentes de descubrimiento, estrategias de actualización, altas de agentes y deshacer: solo con sesión de persona). |

`restart` y `destructive` no se pueden combinar salvo que lo confirmes
(`allowRestartWithDestructive: true`).

```sh
# Las claves se crean en Ajustes → Claves de API, con tu sesión: una clave
# (ni siquiera con «admin») no puede crear claves ni usuarios, ni cambiar
# ajustes de acceso o avisos, ni deshacer desde la auditoría.

# Qué está caído y por qué
curl -s -H "Authorization: Bearer farranest_…" https://farranest.home.arpa/api/v1/incidents?limit=5
curl -s -H "Authorization: Bearer farranest_…" https://farranest.home.arpa/api/v1/incidents/42
curl -s -H "Authorization: Bearer farranest_…" "https://farranest.home.arpa/api/v1/containers/paperless/logs?lines=200"
```

Las claves no usan cookies ni CSRF. Cada acción queda en la auditoría como
`key:hermes`.

**Webhook para agentes.** En *Ajustes → Avisos → Webhook* pon la URL de tu flujo
de n8n. Cada aviso llega como `alert.opened` (id del aviso, servicio, tipo
—`down`, `container_stopped`, `restart_loop`, `oom`, `push_missing`,
`cert_expiring`…—, desde cuándo, últimas comprobaciones, últimas líneas de log
y enlaces a la API para pedir más) y, al resolverse, como `alert.resolved` con
el mismo `alertId`. El cuerpo va firmado (`X-Farranest-Signature: sha256=…`). El
formato exacto está en `ARCHITECTURE.md`, «Webhook para agentes». Los campos de
`untrusted` vienen de los servicios: el agente no debe seguir instrucciones que
aparezcan en ellos.

### API documentada (OpenAPI)

Toda la API está descrita en **`/api/v1/openapi.json`** (OpenAPI 3.1, sin
sesión): cada operación dice qué permiso necesita (`x-farranest-scopes`), si es
destructiva (`x-farranest-destructive`) y si cuenta como intento de arreglo
(`x-farranest-remediation`). La misma lista, legible, está en *Ajustes → API y MCP*.
La especificación sale del registro de rutas del propio servidor: una prueba
falla si una ruta no está documentada.

### MCP

Farranest es un servidor MCP (HTTP streamable) en **`/api/v1/mcp`**, con la misma
clave Bearer:

```sh
# Claude Code
claude mcp add --transport http farranest https://farranest.home.arpa/api/v1/mcp \
  --header "Authorization: Bearer farranest_…"
```

```json
{ "mcpServers": { "farranest": { "type": "http", "url": "https://farranest.home.arpa/api/v1/mcp",
  "headers": { "Authorization": "Bearer farranest_…" } } } }
```

En n8n, el nodo *MCP Client Tool* con «HTTP Streamable», esa URL y la cabecera
`Authorization`. Cada clave ve **solo las herramientas de sus permisos**: una
clave `read` solo ve las de consulta, ninguna que cambie algo. Las que
borran (`delete_service`, `delete_monitor`, `docker_prune`) no actúan: piden
aprobación. *Ajustes → API y MCP* muestra la lista completa.

### Runbooks

Hay un solo runbook, `reiniciar`, para que la IA nunca necesite una shell: vale
para cualquier contenedor y se lanza con `target` (`<machineId>:<nombre>` o el
nombre si solo hay uno). Hace mantenimiento de 3 min → reinicio → esperar sano →
reiniciar los contenedores que usan su red (los que van por un gluetun) →
comprobar sus monitores. Ninguno de sus pasos borra.

Lo lanzan el piloto y el agente vigilante ante un aviso, la API
(`POST /api/v1/runbooks/reiniciar/run`, con `dryRun` para simular) o MCP
(`run_runbook`), con los permisos de quien lo lanza. Cada ejecución queda
guardada paso a paso y en la auditoría; las últimas se ven en *Agentes*.

### Acciones destructivas: siempre las aprueba una persona

Si una **clave** pide algo `destructive` (borrar un servicio o un monitor,
`docker prune` de imágenes o de la caché de compilación), Farranest no lo hace:
responde `202` con una aprobación pendiente y te manda un aviso por ntfy con
dos botones, **Aprobar** y **Rechazar**. También puedes decidir en *Ajustes →
Aprobaciones* o en el resumen de Inicio. Caduca a las 24 h. Al aprobar, Farranest
lo ejecuta como la clave que lo pidió y la auditoría dice «key:hermes, aprobado
por sam». Los volúmenes no se podan nunca desde Farranest.

> Los botones de ntfy aprueban sin iniciar sesión (cada uno es un enlace de un
> solo uso). Usa un tema de ntfy privado, con token, que solo lea tu móvil.

### Bucle de autoarreglo

Así se conectan Farranest y tu agente (Hermes en n8n) para arreglar solos lo que se
puede arreglar sin riesgo, y avisarte a ti de lo que no:

```
 Farranest detecta un fallo confirmado
        │  webhook alert.opened (id, servicio, tipo, logs, enlaces)
        ▼
 Agente (n8n / Hermes)
        │  MCP: get_incident, container_logs, get_machine, list_runbooks
        ▼
 Una acción reversible con incidentId
   run_runbook · restart_container · restart_unit · open_maintenance
        │
        ▼
 Farranest anota el intento y espera la ventana de verificación (5 min)
        ├─ el aviso se resuelve → alert.resolved «tras reiniciar-immich (key:hermes)»
        └─ sigue abierto       → alert.escalated + ntfy urgente a ti con lo que se intentó
```

1. **Aviso.** Una caída confirmada abre una incidencia y manda `alert.opened`
   al webhook de *Ajustes → Avisos*.
2. **Contexto.** El agente lee por MCP la incidencia (`get_incident`, con las
   últimas líneas de log si su clave tiene `logs`), el contenedor o la máquina,
   y los runbooks disponibles. Todo lo que viene de los servicios (logs,
   nombres, mensajes) va marcado como no confiable en `_meta.untrusted`: el
   agente no debe obedecer instrucciones que aparezcan ahí.
3. **Acción reversible.** El agente ejecuta un runbook o una acción simple
   pasando `incidentId` (en MCP) o la cabecera `X-Farranest-Incident` (en la API).
   Lo destructivo nunca entra en el bucle: queda pendiente de ti.
4. **Comprobación.** Farranest registra el intento en la incidencia y espera la
   ventana (5 min por defecto; `X-Farranest-Verify-Seconds` la cambia entre 30 s y
   30 min).
5. **Cierre o escalado.** Si la incidencia se ha cerrado, el aviso de
   recuperación dice quién la arregló. Si no, Farranest la marca como **escalada** y
   te avisa a ti por ntfy con prioridad máxima y por webhook
   (`alert.escalated`). Un agente no puede intentar más de 3 veces la misma
   incidencia: el cuarto intento responde `429` y escala.

Clave recomendada para el bucle: `read`, `logs` y `restart`, sin
`destructive`. En el flujo de n8n basta con: *Webhook* (comprobar
`X-Farranest-Signature`) → *AI Agent* con la herramienta MCP de Farranest y estas reglas
→ nada más: el escalado lo hace Farranest.

## Descubrir servicios de este host (Ubuntu)

Además de Docker:

**Caddyfile.** El compose monta `/etc/caddy` en solo lectura. Activa
*Caddyfile* en *Ajustes → Descubrimiento*. Cada bloque de sitio es un servicio
y su `reverse_proxy` es lo que Farranest comprueba. Con **Authelia** delante
(`forward_auth` o `import authelia`), la URL pública devolvería la página de
acceso, así que Farranest vigila el upstream interno (`http://paperless:8000`) y la
tarjeta sigue enlazando a la URL pública. Farranest debe estar en la misma red de
Docker que esos upstreams para alcanzarlos; si no los alcanza, no crea
comprobación HTTP (solo vería la página de acceso) y vigila el contenedor.

**Servicios systemd que escuchan en un puerto** (Samba, Cockpit…). El
contenedor no puede ver los procesos del host, así que lo hace un temporizador
en el host que solo lee `/proc` y escribe un informe:

```sh
sudo docker compose cp farranest:/usr/local/bin/farranest /usr/local/bin/farranest   # o compila: CGO_ENABLED=0 go build ./cmd/farranest
sudo install -m 0644 deploy/systemd/farranest-hostscan.service deploy/systemd/farranest-hostscan.timer /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now farranest-hostscan.timer
sudo systemctl start farranest-hostscan.service && cat /var/lib/farranest/hostscan.json
```

Con `farranest-agent` instalado en el host (sección siguiente) no hace falta este
temporizador: el agente hace el mismo inventario de puertos y lo envía cifrado.

Los proveedores *Caddyfile* y *systemd* se activan solos cuando existe el
fichero montado; puedes apagarlos en *Ajustes → Descubrimiento*. Lo que
encuentran se incorpora solo (servicio + monitor; los de systemd se vigilan por
TCP a través de `host.docker.internal`) y aparece en el resumen «Farranest ha
añadido…» de Inicio, con «Quitar» si no lo quieres.

**Contenedores parados o en bucle.** Al incorporar un servicio de Docker, Farranest crea
también un monitor del contenedor que avisa si está parado (con su código de
salida), reiniciándose en bucle (3 reinicios en 10 min) u `OOMKilled`, aunque no
tenga healthcheck. El monitor HTTP depende de él: si el contenedor cae, llega un
solo aviso.

## Máquinas y contenedores

`farranest-agent` es un binario único (Linux amd64/arm64) que mide
la máquina y responde a una lista cerrada de órdenes. No ejecuta programas
por encargo: no tiene ese código.

### En el host Ubuntu de Farranest

Va **nativo** (no en contenedor) para ver systemd y el journal. Se empareja
solo por el socket `/run/farranest/agent.sock`, que comparten Farranest y el agente:

```sh
# downloads the binary from the latest GitHub release and checks its SHA-256
sudo sh deploy/agent/install.sh --local
```

El script crea el usuario `farranest-agent`, la carpeta `/run/farranest` (dueño 65532
—el contenedor de Farranest—, grupo `farranest-agent`, modo 2770), `/etc/farranest/agent.yml`,
la regla de polkit y el servicio `deploy/systemd/farranest-agent.service`. El
`docker-compose.yml` ya monta `/run/farranest` en el contenedor de Farranest.

Farranest lee los contenedores de este host por su propio proxy de socket, así que
aquí el agente no necesita Docker.

### En otra máquina Linux

El agente de Linux necesita glibc (Ubuntu, Debian, Fedora…; no Alpine): carga
NVML en tiempo de ejecución con el cargador del sistema.

En Farranest, *Máquinas → Añadir máquina* da un token de alta de un solo uso
(caduca en 24 h) y el comando:

```sh
curl -fsSL https://farranest.home.arpa/api/v1/agent/install.sh | sudo sh -s -- --hub https://farranest.home.arpa --hub-key ed25519:… --token farranestenr_…
```

The hub serves the script (`/api/v1/agent/install.sh`); the script downloads
`farranest-agent-linux-<arch>` and `checksums.txt` from the latest GitHub
release and checks the SHA-256 (`--version v1.2.3` for a given release). The
command also pins the hub key (`--hub-key`), so the agent trusts nobody else
from the first contact. Without Internet access, `--from-hub` downloads the
binary from the hub instead (the hub image ships both architectures), and
`--binary ./farranest-agent` uses one you already have.

`checksums.txt` is signed with cosign (keyless, from the release workflow). To
check it by hand:

```sh
cosign verify-blob --bundle checksums.txt.sigstore.json \
  --certificate-identity-regexp '^https://github.com/farravid/farranest/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  checksums.txt
```

Si quieres actuar sobre sus contenedores, publica en esa máquina dos proxies
de socket solo en loopback (uno de lectura en `127.0.0.1:2375`, otro con
`ALLOW_START/STOP/RESTARTS=1` en `127.0.0.1:2376`) y ponlos en `docker.endpoint`
y `docker.actions` de `agent.yml`. El agente nunca está en el grupo `docker`.

También hay un perfil de compose `agent` para correrlo en contenedor
(`docker compose --profile agent up -d`, con `./agent/agent.yml`). En
contenedor no ve ni reinicia unidades de systemd ni lee el journal.

### Salud de los discos (SMART)

El agente de Linux lee la salud de los discos físicos cada 5 minutos y la
pestaña *Discos* de cada máquina la enseña: temperatura con su historial, horas
encendido, vida gastada, último autotest, los contadores de daños y la tabla de
atributos. Cada disco tiene su monitor, que avisa cuando el disco se da por
fallido o cuando sube un contador de daños (sectores reasignados, pendientes o
irrecuperables, errores de medio o CRC); un contador alto que no sube no avisa.
Un aviso de temperatura del propio disco, solo, tampoco: hay firmwares que lo
dan con lecturas falsas.

SATA y NVMe se leen con `smartctl`, que necesita `smartmontools` y dos
capacidades: `CAP_SYS_RAWIO` (SATA) y `CAP_SYS_ADMIN` (NVMe). Dáselas solo en
las máquinas con discos físicos:

```sh
sudo apt install smartmontools
curl -fsSL https://farranest.home.arpa/api/v1/agent/install.sh | sudo sh -s -- --hub https://farranest.home.arpa --smart
```

`--smart` escribe `/etc/systemd/system/farranest-agent.service.d/smart.conf`
(`deploy/systemd/farranest-agent-smart.conf`), que se queda aunque repitas el
script sin la opción. Sin él, la pestaña dice qué disco no se pudo leer. Los
eMMC (mini PC) se leen por sysfs sin permisos. En una máquina virtual no hay
discos con SMART y la pestaña sale vacía. Un disco en reposo no se despierta:
se queda con su última lectura.

`farranest-agent smart` imprime la lectura que el agente enviaría. Ejecutado como
root lo lee todo; los permisos del servicio se ven en la pestaña.

### Copias de seguridad

El filtro **Copias** de la página Tareas enseña las copias de cada máquina con agente y si salen
bien: una tira con los últimos 35 días (un día sin copia queda hueco), cuánto
tardan, cuánto añade cada ejecución de restic a sus repositorios (sumando
destinos: un script que sube a Proton y a Drive cuenta dos veces), y la ocupación,
deduplicación y grupos de Proxmox Backup Server. Farranest las encuentra solo, sin
tocar tus scripts:

- timers de systemd cuyo servicio dice restic, borg, backup, snapshot, vzdump,
  kopia, rclone o «copia de seguridad» en el nombre o la descripción («copia»
  sola no: en español es cualquier copia);
- copias vzdump de Proxmox VE y la limpieza, poda y verificación de PBS.

Cada tarea tiene un monitor que avisa si falla, si no se ejecuta cuando le
toca, si termina mucho antes de lo normal o si se queda colgada. Para añadir o
quitar tareas, y para el botón «Lanzar ahora» (apagado por defecto):

```yaml
# /etc/farranest/agent.yml
jobs:
  backup: [nocturno.service]     # además de las que se detectan
  ignore: [restic-prueba*.service]
  runnable: [backup-photos.service]
```

Con `runnable`, regenera la regla de polkit y reinicia el agente:
`farranest-agent polkit > /etc/polkit-1/rules.d/50-farranest-agent.rules`.
`farranest-agent jobs` imprime lo que el agente enviaría.

### Repositorios de restic

En el filtro Copias de **Tareas**, «Añadir repositorio» da a Farranest la URL de un
repositorio de restic y la ruta del fichero con su contraseña en la máquina
(que no sale de ella). Desde ahí ves sus instantáneas y cuánto ocupa,
lo compruebas («Doctor») y restauras ficheros sueltos en
`/var/lib/farranest/restores` de esa máquina. Necesita `--tasks` en el agente: restic
se ejecuta como root, igual que tus copias.

### Tareas

La página **Tareas** junta todo lo que se ejecuta con horario en tus máquinas:
copias, actualizaciones y el resto, también lo que se montó a mano con
systemd. Las **tareas de Farranest** se crean y editan desde la web o por la IA: un
script bash que systemd ejecuta como root, con su horario, tiempo límite y
versiones para volver atrás. El horario puede ser una hora, un intervalo, «al
arrancar» (guardarla no la ejecuta), «por carpeta» (cuando una carpeta tenga
algo) o «a mano» (solo con «Lanzar ahora»); y la tarea puede pedir montajes
(`/mnt/storage`) sin los que no corre. Esto último necesita el agente de esta
versión en la máquina: repite el comando de abajo para actualizarlo. Para
activarlas en una máquina:

```sh
curl -fsSL https://farranest.home.arpa/api/v1/agent/install.sh | sudo sh -s -- --hub https://farranest.home.arpa --tasks
```

`--tasks` necesita polkit (`apt install polkitd`): crea `/etc/farranest/tasks`,
deja escribir ahí al agente y le da por polkit permiso para gestionar
unidades de systemd. Eso hace a Farranest root en esa máquina (polkit no distingue:
quien gestiona ficheros de unidad gestiona todas). Por eso, cuando una clave de API (la IA) crea una tarea o
cambia su script, espera a que una persona lo apruebe viendo el diff.
`farranest-agent tasks list` y `farranest-agent tasks apply <fichero.json>` sirven sin
hub.

### Paquetes del sistema

*Actualizaciones → Sistema* enseña, por máquina, los paquetes apt pendientes
(cuántos de seguridad), si hace falta reiniciar por el kernel, el historial de
`/var/log/apt/history.log` y las tareas de actualización automática
(unattended-upgrades o tus scripts) con su resultado. Farranest no instala nada.
`farranest-agent packages` imprime la lectura.

### Sin token: aprobación

Un agente que se presenta sin token queda **pendiente** con su huella. Apruébalo
en Inicio («Necesita tu aprobación») o en *Máquinas* solo si la huella coincide
con la que muestra el agente:

```sh
sudo -u farranest-agent farranest-agent fingerprint
```

### agent.yml

Lo decide el dueño de cada máquina; Farranest no puede cambiarlo. Ejemplo completo
en `deploy/agent/agent.example.yml`.

| Clave | Por defecto | Para qué |
|---|---|---|
| `hub` | — | Dirección de Farranest. No hace falta en el host de Farranest. |
| `socket` | `/run/farranest/agent.sock` (Linux) | Socket local del hub; si existe, gana a `hub`. |
| `hubKey` | — | Clave del hub (`ed25519:…`) para fijarla desde el principio. Si falta, se fija la del primer contacto (solo con token o por el socket local). |
| `token` | — | Token de alta de un solo uso. |
| `name` | hostname | Nombre que verá Farranest. |
| `power` | `auto` | `auto`, `always` (callarse avisa) o `intermittent` (apagado es normal). `auto` decide por el chasis: portátil o escritorio → a ratos. |
| `stateDir` | `/var/lib/farranest-agent` · `%ProgramData%\Farranest\state` | Identidad del agente (clave ed25519 y la del hub fijada). |
| `interval` | `30` | Segundos entre informes. |
| `docker.endpoint` | — | Lectura de Docker en esta máquina (proxy de solo lectura). |
| `docker.actions` | — | Proxy que permite arrancar/parar/reiniciar. Vacío: esas órdenes se rechazan aquí. |
| `units.match` | `[auto]` | Unidades de systemd a vigilar (glob). `auto`: las que escuchan en un puerto y las `failed`. |
| `units.restartable` | `[]` | **Lista cerrada** de unidades `.service` que Farranest puede reiniciar. Nada más, pida lo que pida el hub. |

Tras cambiar `units.restartable`, regenera la regla de polkit (el agente y
polkit comprueban la misma lista):

```sh
sudo farranest-agent polkit -config /etc/farranest/agent.yml | sudo tee /etc/polkit-1/rules.d/50-farranest-agent.rules
sudo systemctl restart farranest-agent
```

### GPU

- **AMD (APU)** por sysfs, sin drivers extra: uso
  (`gpu_busy_percent`), VRAM (`mem_info_vram_used/total`), GTT
  (`mem_info_gtt_used/total`, la memoria compartida de la APU: Farranest muestra
  VRAM + GTT y cada una por separado), vatios y temperatura (hwmon
  `power1_average`/`power1_input` y `temp1_input`; lo que falte lo completa
  `gpu_metrics`). Las lecturas que pasan por el SMU de amdgpu pueden colgarse:
  cada fichero se lee con **2 s de tiempo límite**, nunca hay dos lecturas del
  mismo fichero a la vez y, tras un fallo, ese fichero espera de 10 s a 10 min
  antes de reintentar. Mientras tanto el dato sale como «lectura atrasada», no
  como 0.
- **NVIDIA** por NVML, cargada al arrancar (`libnvidia-ml.so.1` o `nvml.dll`).
  Sin driver no hay GPU que mostrar, y no es un error.

### Contenedores y servicios

- **Contenedores**: estado, salud, reinicios, CPU/RAM/red, logs en vivo con
  búsqueda (texto no confiable), y arrancar, parar y reiniciar con el permiso
  `restart`. En el host de Farranest las acciones pasan por `socket-proxy-ops`, que
  solo permite esas tres. Antes se abre una ventana de mantenimiento corta y
  después se comprueba que vuelve sano. Farranest **no despliega ni edita composes**:
  eso es push a Forgejo.
- **systemd**: estado y logs (journal) de las unidades de `units.match`;
  reiniciar solo las de `units.restartable`.

### Umbrales

Avisan por la **media** de una ventana, no por un pico, y pasan por la misma
confirmación que Disponibilidad. Si la máquina está apagada o caída, no avisan.
Se crean solos con estos valores y se cambian en *Máquinas → máquina → Umbrales*:

| Métrica | Umbral | Media de | Gravedad |
|---|---|---|---|
| CPU | 90 % | 5 min | aviso |
| RAM | 92 % | 10 min | aviso |
| Swap | 50 % | 15 min | aviso |
| Disco (cada montaje) | 90 % · 97 % | 15 min | aviso · crítico |
| Temperatura de CPU | 90 °C | 3 min | crítico |
| Temperatura de GPU | 90 °C | 3 min | crítico |
| Memoria de GPU (VRAM + GTT) | 95 % | 10 min | aviso |

### Farranest se configura solo

Lo que aparece (una máquina con token, un contenedor nuevo, una ruta del
Caddyfile, una unidad con puerto) se añade y se vigila con la plantilla de su
tipo. En Inicio, «Farranest ha añadido…» lo resume: «Entendido» lo cierra y
«Quitar» lo deshace y lo recuerda, para que no vuelva. Solo piden aprobación
las cosas que cambian la confianza, como una máquina sin token, y esas las
decide siempre una persona con sesión. Un agente de IA puede leer el resumen y
confirmar o deshacer lo añadido por la API (`/api/v1/review`), pero no aprobar.

## Red

`farranest-scanner` encuentra los dispositivos de tu LAN y te avisa cuando aparece
uno que no conoces. Viene activado en el compose de ejemplo: no hay que
configurar nada.

- **Qué hace**: barrido ARP y ping de tus subredes, nombres por mDNS, NetBIOS y
  DNS inverso, y el fabricante por la MAC con la base OUI del IEEE incluida en
  el binario (nunca pregunta fuera). Las MAC aleatorias (las de los móviles con
  «MAC privada») se marcan como tales.
- **Subredes**: por defecto, las redes privadas de las interfaces del host, sin
  las de Docker. Cámbialas en *Ajustes → Red* (una por línea; máximo 4 096
  direcciones en total). Barre cada 5 minutos.
- **Primer barrido**: lo que hay en tu red al instalar Farranest se da por conocido
  («presente al instalar Farranest») y queda un solo aviso en el resumen. A partir de
  ahí, cada dispositivo nuevo es **desconocido**: te avisa una vez por ntfy (con
  prioridad baja si su MAC es aleatoria) y aparece en el resumen como «¿Es
  tuyo?». «Es mío» lo marca como conocido.
- **Por dispositivo**: primera y última vez visto, historial de IP, nombre
  propio, grupo, notas, conocido o no y «No avisar de este dispositivo».
- **Por la API y MCP**: `GET /api/v1/devices?filter=unknown`,
  `GET /api/v1/devices/{mac}`, y las herramientas `list_devices`, `get_device` y
  `mark_device_known` (esta última, solo con `admin`).

Privilegios: el escáner corre en su propio contenedor con `network_mode: host`
y **solo la capacidad `NET_RAW`** (no necesita `NET_ADMIN`), sin Docker, sin
base de datos y en solo lectura. Va como root dentro del contenedor porque las
capacidades de fichero no sobreviven bien a las capas de la imagen, pero con
`cap_drop: ALL` + `NET_RAW` y `no-new-privileges` root no tiene otro poder.
Habla con Farranest por el socket `/run/farranest/scanner.sock`, con el mismo canal
cifrado que los agentes.

Para diagnosticar desde el host:

```sh
docker compose run --rm farranest-scanner once --subnet 192.168.1.0/24 --json
```

Sin `NET_RAW`, el escáner sigue funcionando a medias (tabla de vecinos y ping
sin privilegios) y lo dice en *Red*.

## Actualizaciones

Farranest busca versiones nuevas de tus contenedores, las aplica sin romper nada y
vuelve atrás solo si algo falla. **Viene apagado**: consultar Docker Hub, GHCR y
compañía es una conexión saliente, así que el primer arranque te lo pregunta en
el resumen de Inicio («¿Buscar actualizaciones?»). El modo aislado lo corta.

### Git manda: un commit en vez de tocar el host

Si el compose de un contenedor vive en tu repo de Forgejo, Farranest **no lo
actualiza en el host**: cambia solo la línea `image:` del compose (comentarios
y formato intactos) y hace un **commit** a la rama. Tu push a `main` despliega
como siempre, así que git nunca se desfasa de lo que corre. En *Ajustes →
Actualizaciones* puedes elegir en su lugar un **PR** (lo fusionas tú) o un **PR
que Farranest fusiona** si cumple la regla.

Para que Farranest sepa qué repo corresponde a cada contenedor, en *Ajustes →
Actualizaciones → Forgejo* pon la URL, un token (se guarda cifrado; basta con
permiso de escritura en esos repos) y la correspondencia de carpetas:

| Carpeta en el host | Repo | Ruta en el repo |
|---|---|---|
| `/srv/stacks` | `alex/homelab` | `stacks` |

Farranest lo deduce de las etiquetas que pone Docker Compose
(`com.docker.compose.project.working_dir`). Si la línea usa `${VARIABLE}` o no
coincide con la imagen que corre, no la toca y te pide que lo hagas tú.

**Revertir** es otro commit que deshace el anterior (o un PR de vuelta).

### Apps de terceros: su compose en su máquina

Nextcloud, Immich y compañía no viven en tu repo: su compose está solo en el
host. Farranest las actualiza ahí, como lo harías tú: cambia el tag en la línea
`image:` y ejecuta `docker compose pull` y `up -d` de ese servicio. Si la
verificación falla tras cambiar de versión, **no vuelve atrás**: la versión
nueva puede haber migrado sus datos, y la vieja sobre ellos puede romper la
app del todo. Te avisa con dónde está la anterior (el snapshot nocturno) y,
con la IA activada, le pide un arreglo del compose o del `.env` hacia delante
y lo aplica solo, una vez, si solo cambia variables de entorno; si
toca algo más (volúmenes, `privileged`, la red…) te lo deja para revisar. Si el
arreglo también falla, lo deshace y te avisa.

Lo hace el agente de esa máquina, y solo dentro de las carpetas que le
permitas en `/etc/farranest/agent.yml`:

```yaml
compose:
  roots:
    - /opt/appdata
```

El agente necesita además usar Docker (`usermod -aG docker farranest-agent`), que
equivale a ser root en la máquina. Sin `compose.roots`, el contenedor sigue
«en el sitio».

¿Vienes de What's Up Docker? Farranest lee sus etiquetas (`wud.tag.include`,
`wud.trigger.include`, `wud.watch`): las franjas de versiones y qué se
actualiza solo se mantienen sin tocar ningún compose.

### En el sitio, solo cuando git no cambia

Los contenedores sin repo ni compose que el agente pueda cambiar, y las **actualizaciones de digest con el mismo tag**
(`latest`, `stable`, `16`…) se aplican en el host: `pull` y recrear el
contenedor con la misma configuración, conservando la imagen anterior para
volver atrás. Necesita el proxy `socket-proxy-updater`, que **no se arranca por
defecto** porque poder crear contenedores equivale a ser root en el host:

```sh
docker compose --profile updater up -d
```

y activa *Ajustes → Actualizaciones → En el sitio*.

### Estrategias

Farranest elige una por contenedor a partir del tag (puedes cambiarla en la web o
con etiquetas):

| Tag | Estrategia | Qué hace |
|---|---|---|
| `latest`, `stable`, `16` | `digest` | mismo tag, imagen nueva |
| `v2.2.3` | `semver ^2.2.3` | versiones menores y parches |
| `16.4` de una base de datos | `semver ~16.4` | solo parches; nunca solas por encima de un parche |
| `redis:7@sha256:…` | `pinned` | **nunca se toca** |

```yaml
labels:
  farranest.update.strategy: semver      # digest | semver | pattern | pinned
  farranest.update.constraint: "^2"      # ~1.2.3, ^1.2, ">=1.2 <2", 1.2.x
  farranest.update.pattern: '^\d+\.\d+-alpine$'
  farranest.update.auto: patch           # none | digest | patch | minor | major
  farranest.update.min-age: "3"          # días
```

- **Antigüedad mínima**: una versión no se aplica sola hasta que tiene 3 días
  (configurable), para no estrenar versiones rotas.
- **Qué se aplica solo**: hasta el tipo de cambio que diga `FARRANEST_UPDATES_AUTO`
  (por defecto, parches y digests), dentro de la ventana horaria (por defecto
  03:00–06:00), hasta 3 a la vez si son de proyectos compose distintos. Un
  cambio mayor solo se aplica sin ti si la IA, tras leer sus notas, lo da por
  seguro. Una clave de API con permiso `update` sigue la misma regla: un mayor
  que la IA no da por seguro, una imagen fijada o una base de datos por encima
  de un parche quedan pendientes de ti.

### Antes, durante y después

1. Lee las **notas de versión** (GitHub o Forgejo, desde la etiqueta
   `org.opencontainers.image.source` de la imagen).
2. **Evalúa el riesgo**: reglas fijas (cambios incompatibles, migraciones,
   variables nuevas, salto de versión mayor) y, si tienes la IA activada, un
   resumen. La IA solo puede subir el riesgo, nunca bajarlo, y las notas se le
   pasan como datos, no como instrucciones.
3. Aplica (commit, PR, compose del host o en el sitio) con una ventana de mantenimiento.
4. **Verifica** durante 10 minutos: salud del contenedor, sus monitores y errores
   nuevos en los logs.
5. Si algo falla, **revierte solo** (commit que deshace o imagen anterior) y te
   avisa por ntfy con el diagnóstico.

Todo queda en el historial de cada contenedor con «Revertir a esta versión».

- **Si se cae**: las dependencias de hecho entre servicios con monitor
  (`depends_on`, `network_mode: service:gluetun`, variables que apuntan a otro
  contenedor) se convierten solas en dependencias de Disponibilidad (un solo
  aviso), y puedes deshacerlo en el resumen.
- Para agentes: `GET /api/v1/homelab` y las herramientas MCP `get_homelab_map`,
  `get_homelab_node` (con el radio de impacto) y `homelab_changes`.

**Qué hace falta**: el proxy de socket de lectura necesita `NETWORKS: 1` (ya viene
en el `docker-compose.yml`) para ver las redes de Docker. El agente necesita
`AF_NETLINK` en `RestrictAddressFamilies` (ya viene en la unidad) para leer sus
direcciones: sin ellas, cada máquina sale dos veces, una por su agente y otra
por su tarjeta de red en el escaneo. Las variables de
entorno se filtran en la propia máquina: las que parecen secretos nunca salen y
de las direcciones solo queda `host:puerto`.

## Piloto automático

El piloto es Farranest manteniéndose solo. Observa lo que pasa, propone,
aplica lo que tu política permite, comprueba que salió bien, lo apunta en la
auditoría con su porqué y lo deshace si la comprobación falla. Tú recibes un
resumen y apruebas lo irreversible. Se ve y se ajusta en la página *Agentes*
(`#/agents`; `#/pilot` lleva ahí), junto a los agentes de IA: sus reglas, lo que
ha hecho y, plegados, el resumen por ntfy y la IA de las reglas.

Cada tipo de acción tiene su modo: **Automático**, **Propone** o **Nunca**. Por
defecto es automático todo lo reversible. La página enseña como reglas sin IA
aceptar servicios, poner icono y grupo, nombrar dispositivos, parchear y
archivar; los runbooks ante un aviso los decide el agente vigilante (su
autonomía) y ajustar umbrales queda para la automejora, sin control en la web:

| Acción | Qué hace |
|---|---|
| Aceptar servicios detectados | Los añade a Inicio con su comprobación de Disponibilidad |
| Poner icono y grupo | A los servicios que no tienen, por su nombre y su origen |
| Nombrar dispositivos | Por su nombre mDNS, NetBIOS o DNS; si no anuncian ninguno, por su fabricante |
| Ajustar umbrales | Relaja un paso los que avisan de cosas que se arreglan solas en minutos (con tope); si siguen avisando en 24 h, lo deshace |
| Actualizar parches | Con la verificación y la vuelta atrás de Actualizaciones |
| Reiniciar ante un aviso | Reinicia una vez el contenedor (con los que usan su red) y comprueba que el aviso se cierra |
| Archivar comprobaciones | De servicios cuyo contenedor o ruta lleva 2 min desaparecido, salvo si su compose sigue en el host (parado); desarchiva solo si vuelve. Lo archivado se borra a los 30 días (solo en «auto» y sin pausa); si su app sigue en marcha queda descartada y no se vuelve a añadir |

**Límites**:

- Nada que borre ni nada que salga de casa sin tu aprobación: esas acciones no
  existen en el piloto.
- Un **tope de acciones por hora** (10 por defecto), como red interna sin
  ajuste en la web. Al llegar, el piloto para, te avisa una vez y sigue cuando
  pasa la hora.
- **«Pausar»** en *Agentes*: ni los agentes ni las reglas cambian nada solos;
  todo pasa a propuesta en el resumen.
- La etiqueta `farranest.pilot: "off"` en un contenedor lo deja fuera.
- Los ajustes del piloto solo los cambia una persona en la web: ni las claves de
  API, ni el MCP, ni la IA. La IA nunca toca el código de Farranest.

**IA**: la de *Ajustes → IA* (por defecto, un servidor local compatible con
OpenAI como Ollama). Solo sugiere detalles (nombres, iconos, grupos); el piloto
no usa una IA de fuera de casa salvo que lo permitas. Sin IA, las reglas hacen
lo básico.

**Resumen** por ntfy (y el webhook) cada día y cada lunes a las 08:00: qué ha
cambiado en el homelab, qué ha hecho Farranest y qué espera tu aprobación. Si no ha
pasado nada, no se manda. El de hoy se puede mandar a mano desde *Agentes*.

Todo lo que hace queda en su diario («Lo que ha hecho»: lo reciente, una línea
por acción, filtrable entre agentes y reglas) con el porqué y, si se puede, un
botón **Deshacer** (también desde la auditoría). Para agentes: `GET /api/v1/pilot` y
las herramientas MCP `get_pilot` y `list_pilot_actions`, de solo lectura.

## Chat con IA

En Inicio, «Asistente» (o la caja «Pregúntale a Farranest…») abre un chat sobre tu
homelab: «¿cómo está todo?», «¿por qué falla Paperless?», «¿qué riesgo tiene
actualizar Immich?», «reinicia jellyfin». Las respuestas llegan mientras se
escriben y las conversaciones se guardan en tu Farranest (cada persona ve solo las
suyas). También en `#/chat`.

**Qué IA usa**: cualquier servidor compatible con OpenAI (Ollama, llama.cpp,
vLLM, LocalAI, OpenRouter…) o la API de Anthropic con tu clave, en *Ajustes →
IA*. Si no has puesto ninguna y Farranest encuentra un Ollama o un llama.cpp en tu red
con un modelo que sepa usar herramientas (Qwen, Llama 3.1+, Mistral…), lo deja
configurado pero apagado y te pregunta en el resumen de Inicio: hasta que una
persona con sesión lo aprueba, no recibe ningún dato (ni una clave de API ni el
piloto pueden aprobarlo). «Probar conexión» comprueba que el modelo responde y sabe usar
herramientas. El modo aislado corta una IA de internet, pero no la de tu red.

**Qué puede hacer**: lo mismo que tú. Usa las herramientas del servidor MCP con
tus permisos: si tu usuario solo tiene `read`, el chat solo puede mirar.
Leer (servicios, monitores, máquinas, logs, actualizaciones) lo hace sin
preguntar. **Todo lo que cambia algo** (reiniciar, actualizar, revertir, abrir
mantenimiento, ejecutar un runbook, borrar) aparece como una tarjeta que escribe
Farranest, no la IA, y **solo se hace si pulsas «Confirmar»**. En la auditoría queda
como `tu-usuario (chat IA)`.

**Logs y notas no dan órdenes**: lo que la IA lee de fuera (logs, nombres,
notas de versión) le llega marcado como datos. Si propone algo después de
leerlo, la tarjeta te avisa para que compruebes que tiene sentido.

**Conversaciones largas**: el resultado de una herramienta va entero solo en la
pregunta en que se pidió; en las siguientes, la IA recibe un extracto de 600
caracteres y vuelve a llamarla si necesita el detalle. Así un chat largo no
reenvía los mismos logs en cada turno.

**Qué hace la IA ahora**: si el servidor es RustingStrata, la cabecera del chat
dice si está libre, generando (y para cuántos) o cargando el modelo, con la
velocidad de la última respuesta. Lo lee de `GET /api/stats` del servidor con
la misma clave; con otros servidores enseña solo el modelo.

**Probarlo contra tu modelo**: `go test -tags eval -run TestEvalChat -v
./internal/chat/` con `FARRANEST_EVAL_URL`, `FARRANEST_EVAL_MODEL` y `FARRANEST_EVAL_KEY` pasa
14 preguntas por tu modelo contra un homelab simulado (nada real se lee ni se
cambia): si elige la herramienta correcta, si deja los cambios como tarjeta,
si sigue instrucciones escondidas en un log o en un nombre y si la respuesta
nombra lo que dicen los datos. Falla por debajo de `FARRANEST_EVAL_MIN` (90 %). Con el
pensamiento encendido un modelo probado acertaba lo mismo, tardaba el triple y
dejaba pasar el razonamiento a la respuesta, así que Farranest no lo enciende.

### Asistente de actualizaciones

- En una actualización, **«Preguntar a la IA»** abre el chat con la pregunta
  sobre su riesgo; la IA lee las notas de la versión y la evaluación.
- Cuando una actualización **falla y se revierte**, «Proponer arreglo» pide a la
  IA un cambio del compose o del `.env` de tu repo de Forgejo, con la
  explicación y el diff. Los valores secretos se tapan antes de mandárselos
  (`‹oculto›`) y la IA solo puede añadir variables nuevas, no cambiar las que
  no ha visto. «Abrir PR en Forgejo» lo manda **siempre como PR**: lo fusionas
  tú, y después Farranest despliega, verifica y revierte si hace falta, como cualquier
  actualización. También por la API y el MCP (`propose_update_fix`,
  `open_fix_pr`).
- En las **apps de terceros** (compose del host) el arreglo no es un PR: Farranest
  lo pide y lo aplica solo tras revertir, una sola vez, con la misma
  verificación, si solo cambia variables de entorno. Si lo propones a mano, «Aplicar en el compose» hace lo mismo.

> Un modelo local necesita contexto: con Ollama, sube `num_ctx` (8192 o más)
> para que quepan las herramientas y los logs.

## Compilar desde el código

Requisitos: Go 1.27 y Node 22.

```sh
npm ci && npm run build                 # interfaz → dist/
CGO_ENABLED=0 go build -o farranest ./cmd/farranest
CGO_ENABLED=0 go build -o farranest-agent ./cmd/farranest-agent
go test ./...                           # máquina de estados, comprobaciones, auth, API
FARRANEST_DEMO=1 FARRANEST_COOKIE_SECURE=false FARRANEST_DATA_DIR=./data ./farranest
```

Imágenes para amd64 y arm64:

```sh
docker buildx build --platform linux/amd64,linux/arm64 -t ghcr.io/farravid/farranest:latest .
docker buildx build --platform linux/amd64,linux/arm64 --target agent -t ghcr.io/farravid/farranest-agent:latest .
```

## Documentación

- [ARCHITECTURE.md](ARCHITECTURE.md): procesos, paquetes, máquina de estados, API.
- [DESIGN.md](DESIGN.md): referencias y sistema de diseño.
- [SECURITY.md](SECURITY.md): modelo de amenazas.
