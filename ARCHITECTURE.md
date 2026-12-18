# Arquitectura de Farranest

Este documento describe cómo está hecho Farranest y por qué. La fase 1 implementa el
esqueleto, **Inicio** (sin chat de IA) y **Disponibilidad**; el resto está
diseñado aquí para que las fases 2–8 encajen sin rehacer nada.

## Principio: Farranest se configura solo

**Farranest funciona sin que una persona tenga que configurarlo ni decirle nada.**
Todo lo que se detecta (servicio, máquina, contenedor, unidad, dispositivo,
ruta) se incorpora solo, con valores sensatos, y la persona solo revisa un
resumen y aprueba lo irreversible. Se aplica desde la fase 2 a todo lo nuevo y
a lo que ya existía.

Reglas para cumplirlo en cada fase:

1. **Detectar es incorporar.** Lo que aparece se añade y se vigila con la
   configuración por defecto de su tipo (ver tabla). No hay bandeja que vaciar:
   hay un resumen «Farranest ha añadido…» que se lee y se cierra.
2. **Valores sensatos por tipo, nunca un formulario vacío.** Cada tipo de
   recurso tiene una plantilla (umbrales, intervalo, confirmación, si apagado es
   normal). La plantilla se elige por lo que el propio recurso dice de sí mismo
   (sistema operativo, chasis, imagen, puerto, etiquetas).
3. **Todo lo automático es reversible y está en la auditoría** con
   `actorKind: system`. «Quitar» en el resumen deshace la incorporación y
   recuerda la decisión: no vuelve a añadirse.
4. **Solo lo irreversible o lo que cambia la confianza pide aprobación**:
   confiar en una máquina nueva sin token de alta, borrar datos, combinar
   permisos `restart` + `destructive`, y lo que la fase correspondiente marque
   como tal. La aprobación se pide una vez, con un resumen de lo que implica.
5. **Las preguntas tienen respuesta por defecto.** Si algo no se puede deducir,
   Farranest elige el valor prudente (avisar menos, no actuar) y lo dice en el
   resumen; la persona lo cambia si quiere.
6. **Un agente de IA puede revisar, no aprobar**: el resumen se lee y lo
   añadido se confirma o se deshace también por la API (`GET /api/v1/review`,
   `POST /api/v1/review/{id}/{ack|undo}`). Aprobar o rechazar
   (`approve|reject`) es solo de una persona con sesión: si una clave pudiera,
   aprobaría sus propias peticiones destructivas.

| Se detecta | Se incorpora con | Pide aprobación |
|---|---|---|
| Contenedor | Tarjeta en Inicio si publica un puerto o tiene ruta en Caddy; monitor de contenedor siempre; HTTP si hay URL (por dentro si está tras Authelia) | No |
| Ruta del Caddyfile / unidad de systemd con puerto | Servicio + monitor HTTP o TCP | No |
| Agente con token de alta válido | Máquina con umbrales por defecto; `apagado` normal si es escritorio o portátil | No |
| Agente sin token | Queda pendiente con su huella | **Sí** (confiar en una máquina) |
| Agente local del propio host | Se empareja solo por el socket compartido | No |

## Procesos

```
                      ┌──────────────────────── host ────────────────────────┐
 navegador ──HTTPS──▶ │ proxy inverso (opcional) ──▶ farranest :8080               │
                      │                                │  web + API + planif. │
                      │                                │  sin root, read_only │
                      │                                ├──▶ socket-proxy:2375 ──▶ /var/run/docker.sock
                      │                                │     (GET containers/images/events;
                      │                                │      POST solo si se activa el actualizador)
                      │                                ├◀── farranest-scanner (network_mode: host,
                      │                                │     NET_RAW/NET_ADMIN, sin Docker)   [fase 4]
                      └────────────────────────────────┴◀── farranest-agent (cada máquina,
                                                             ed25519 + cifrado)               [fase 2]
```

| Proceso | Privilegios | Qué hace |
|---|---|---|
| `farranest` | Ninguno. UID 65532, `read_only`, `cap_drop: ALL`, `no-new-privileges`. Solo escribe en `/data`. | Web, API, SSE, planificador de comprobaciones, avisos, descubrimiento, auditoría. |
| `socket-proxy` | Monta `docker.sock` en solo lectura y filtra la API por verbo y ruta. | Única vía a Docker. `CONTAINERS=1 IMAGES=1 EVENTS=1 INFO=1`; `POST=0` salvo que el usuario active el reinicio (fase 2) o el actualizador (fase 5). |
| `farranest-scanner` | `network_mode: host`, `cap_add: [NET_RAW, NET_ADMIN]`, sin Docker, sin base de datos. | Barrido ARP/ping/mDNS/NetBIOS. Envía resultados firmados al hub. |
| `farranest-agent` | Lectura de `/proc`, `/sys` y, si se quiere, socket Docker local en solo lectura. | Métricas de la máquina. |

Autochequeo de los proxies (`internal/proxycheck`): un monitor de sistema (`proxies`, cada 30 min y al arrancar) sondea sin cambiar nada cada proxy configurado (GET de lectura; POST sobre un nombre que no existe, que debe dar 404 y no 403) y da aviso, con el proxy y la ruta, si alguno devuelve 403. Un error de red no cuenta: lo cubre el monitor del contenedor. `/build/prune` no se sondea.

El ping ICMP del módulo Disponibilidad no necesita `NET_RAW`: usa sockets ICMP
sin privilegios (`SOCK_DGRAM`), que Docker permite por defecto con
`net.ipv4.ping_group_range`. Si el núcleo no lo permite, el monitor queda en
«desconocido» con un mensaje que lo explica, nunca en «caído».

## Stack

- **Go 1.27**, binario estático (`CGO_ENABLED=0`), imágenes `linux/amd64` y
  `linux/arm64`. El hub sale de `gcr.io/distroless/base-debian12:nonroot`
  porque lleva el CLI de Claude Code, que necesita glibc («Motor Claude
  Code»); el escáner, de `distroless/static`.
- **SQLite** con `modernc.org/sqlite` (Go puro, sin CGO), modo WAL,
  `synchronous=NORMAL`, `busy_timeout=5000`, una conexión de escritura y un pool
  de lectura. Migraciones numeradas embebidas.
- **Frontend**: TypeScript + React 19 + Vite. Se compila a `dist/` y se embebe
  con `go:embed`. Sin router ni librería de estado externos: un router por hash
  de 40 líneas y una caché de consultas propia invalidada por SSE. Tipografía
  (Geist), iconos (Lucide) y gráficas (SVG propio) van en el paquete.
- **Tiempo real**: Server-Sent Events (`/api/v1/events`). SSE basta porque el
  flujo es servidor→cliente; las acciones van por peticiones normales con CSRF.
  Evita mantener un protocolo de WebSocket y atraviesa proxies sin configuración.

Alternativas consideradas y descartadas:

- *PocketBase* (lo usa Beszel): trae su propio modelo de usuarios y una UI de
  administración que no queremos exponer. Un `net/http` + SQLite propio es más
  pequeño y controlamos cada cabecera de seguridad.
- *TanStack Query / React Router*: buenos, pero suman ~25 kB gz para lo que aquí
  resuelven 150 líneas. Si el frontend crece en la fase 6 se puede adoptar
  TanStack Query sin cambiar la API.
- *Recharts / Chart.js*: pesan más que todo nuestro código de gráficas, que solo
  necesita líneas, áreas y barras de estado con tooltip.

## Paquetes Go

```
cmd/farranest/            main: subcomandos serve | scanner | agent | hash-password
web.go               //go:embed all:dist
internal/config      variables de entorno y Docker secrets (*_FILE)
internal/store       SQLite, migraciones, consultas
internal/secrets     AES-256-GCM con la clave de FARRANEST_SECRET_KEY(_FILE)
internal/auth        argon2id, TOTP (RFC 6238), sesiones, CSRF, límite de intentos, OIDC, cabecera de confianza
internal/audit       registro de acciones con instantánea para deshacer
internal/events      hub SSE (difusión con buffer por cliente; cliente lento = se descarta)
internal/httpapi     rutas, middleware (CSP, cabeceras, CSRF, roles)
internal/discovery   proveedores: docker, caddyfile, systemd (interfaz Provider)
internal/uptime      comprobadores, máquina de estados, planificador, mantenimiento
internal/notify      ntfy, webhook, latido propio (interfaz Channel)
internal/widgets     tiempo (Open-Meteo), máquinas (fase 2), interfaz Widget
internal/outbound    registro de destinos salientes y modo aislado
internal/settings    secciones de ajustes en la tabla kv; secretos sellados con internal/secrets
internal/dockerapi   cliente mínimo de solo lectura de la API de Docker (vía proxy de socket)
internal/demo        datos y simulador para FARRANEST_DEMO=1
```

### Interfaces de extensión

```go
// discovery.Provider — añadir otro proxy inverso es implementar esto.
type Provider interface {
    Kind() string                                   // "docker", "caddyfile", "systemd"
    Discover(ctx context.Context) ([]Candidate, error)
}

// widgets.Widget — Immich, Home Assistant, *arr… se añaden así.
type Widget interface {
    Kind() string
    Outbound() []outbound.Destination              // aparece en «Conexiones salientes»
    Fetch(ctx context.Context, cfg json.RawMessage) (any, error)
}

// notify.Channel — ntfy y webhook en la fase 1. Cada canal tiene su propia
// cola y reintentos (0, 2, 10, 30 s): uno caído no retrasa a los demás.
type Channel interface {
    Name() string
    Send(ctx context.Context, n Notification) error
}
```

Toda conexión saliente pasa por `outbound.Client(dest)`, que rechaza la petición
si el destino es opcional y el modo aislado está activo, y anota la última vez
que se contactó. Así la página «Conexiones salientes» no es documentación: es el
mismo registro que usa el código.

## Disponibilidad: la máquina de estados

El núcleo es una función pura, `uptime.Step(state, observation, policy, now)
(state, []Effect)`, sin E/S, que es lo que cubren los tests.

```
            fallo (1..N-1)                      fallo N confirmado
  UP ───────────────────────▶ UP(sospecha) ─────────────────────────▶ DOWN
   ▲   reintento con backoff       │ éxito                              │
   │                               ▼                                    │ éxito
   └────────────────────────────── UP ◀─────────────────────────────────┘ (aviso de recuperación
                                                                           con la duración)
  respuesta en degradedCodes (429/503…) → DEGRADED con la misma confirmación
```

- **Confirmación**: un fallo pone el monitor en sospecha y programa reintentos
  con backoff (`retryInterval`, ×2, tope `interval`). Solo con `retries`
  fallos consecutivos pasa a caído. Un éxito intermedio reinicia la cuenta.
- **Fallo propio**: antes de contar un fallo de red/DNS, el planificador
  comprueba la conectividad de Farranest (resolver configurado + puerta de enlace o
  un destino de control elegido por el usuario). Si Farranest está aislado, la
  observación se marca `inconclusive`: no suma fallos y se emite un único aviso
  «Farranest ha perdido la red», no uno por servicio.
- **Sin falsos negativos**: HTTP comprueba código esperado (rango), palabra
  clave presente o ausente, valor en ruta JSON, y detecta páginas de login de
  proxies (Authelia, Authentik, Cloudflare Access…) y redirecciones a otro host
  cuando no se esperaban. Un 200 con una de esas páginas es un fallo con
  mensaje explicativo.
- **Dependencias**: cada monitor tiene `parentIds`. Si un padre está caído, el
  hijo que cae queda `down` con `suppressedBy = padre`: se registra la incidencia
  pero no se avisa. Al recuperarse el padre, los hijos que sigan caídos avisan
  entonces (no antes), con un solo mensaje agrupado. Mientras un padre falla
  sin confirmar, el hijo espera a confirmar su caída, como mucho 10 min (un
  padre cuyas comprobaciones pasan a «no concluyente» no lo silencia para
  siempre).
- **Aleteo**: más de `flapThreshold` cambios de estado en `flapWindow` activan
  `flapping`. Se envía un único aviso «inestable» y se silencian los cambios hasta
  que el estado se mantiene estable `flapWindow`; entonces se avisa del estado
  final.
- **Mantenimiento**: dentro de una ventana activa el monitor sigue
  comprobándose (para tener historial) pero su estado visible es
  `maintenance` y no avisa. Al cerrar la ventana, si está caído, se avisa como
  fallo nuevo. El actualizador (fase 5) abre y cierra ventanas por API. Las
  ventanas diarias y semanales se repiten a la misma hora local (`TZ`), también
  tras el cambio de hora.
- **Cambiar el destino, poner en pausa, archivar o eliminar** un monitor caído
  cierra su incidencia sin aviso y empieza de cero: si sigue fallando, es una
  caída nueva con su aviso. La incidencia guarda el motivo (`endReason`, p. ej.
  «cerrada: el monitor se puso en pausa»). Al arrancar, Farranest cierra del mismo
  modo las que hubieran quedado abiertas de monitores ya en pausa, archivados o
  eliminados. Un mantenimiento no cierra nada: es temporal y el monitor sigue
  comprobándose.
- **Retirado** (`retired`): lo que vigila ya no existe (un contenedor que
  alguien ha quitado; ver «Contenedores: parados y en bucle»). No es una caída:
  pasa a `retired` en la primera comprobación, sin confirmación, cierra la
  incidencia abierta sin avisar y no cuenta en la disponibilidad. Un hijo que
  falla con un padre retirado se retira con él. Si vuelve, pasa a `up` sin
  aviso de recuperación (no se avisó de nada); si vuelve roto, es un fallo
  normal.
- **Push**: el servicio llama a `/api/v1/push/{token}`. Si no llega dentro de
  `interval + gracia`, cuenta como un fallo con la misma lógica.

### Series temporales

Los latidos crudos se guardan 48 h. Un compactador cada 5 min agrega a
`rollup_15m` (30 días) y cada hora a `rollup_1h` (1 año): mínimo, media, máximo
de latencia y número de comprobaciones en cada estado. Las métricas de máquinas (fase 2)
reutilizan el mismo esquema (1 min / 15 min / 1 h). Con 50 monitores a 60 s son
72 000 filas crudas: SQLite lo lleva sin esfuerzo y la RAM no depende de ello.

## Seguridad (resumen; detalle en docs/threat-model.md)

- Primer arranque: si no hay usuarios, todas las rutas salvo `/api/v1/bootstrap`
  y `/api/v1/setup/admin` devuelven `setup_required`. El alta solo se acepta una
  vez (transacción que comprueba que la tabla está vacía).
- Contraseñas argon2id (m=64 MiB, t=3, p=2), TOTP opcional, sesiones de 256 bits
  guardadas como SHA-256, cookie `__Host-farranest_session` `HttpOnly; Secure;
  SameSite=Strict; Path=/`. CSRF: token por sesión en cabecera `X-Farranest-CSRF`
  obligatorio en todo método que no sea GET/HEAD.
- Límite de intentos: 5 fallos por usuario o IP en 15 min → bloqueo exponencial.
- Secretos (tokens ntfy, claves de IA, secretos OIDC, API de widgets) cifrados
  con AES-256-GCM; la clave llega por `FARRANEST_SECRET_KEY` o `FARRANEST_SECRET_KEY_FILE`
  (Docker secret). La API nunca devuelve un secreto, solo `hasX: true`.
- CSP: `default-src 'self'; script-src 'self'; style-src 'self';
  img-src 'self' data:; connect-src 'self'; font-src 'self'; frame-ancestors
  'none'; base-uri 'none'; form-action 'self'`. React aplica estilos por CSSOM,
  que CSP permite sin `unsafe-inline`.

## API HTTP (v1)

JSON. Errores: `{"error": "codigo", "message": "texto"}`. Códigos de estado:
401 sin sesión, 403 sin permisos (rol `viewer`), 409 `setup_required`,
429 `rate_limited` con `retryAfter` (s). Toda mutación exige `X-Farranest-CSRF`.

### Arranque y cuenta
| Método | Ruta | Cuerpo / respuesta |
|---|---|---|
| GET | `/api/v1/bootstrap` | `{setupRequired, setupCompleted, authenticated, user?, csrf?, demo, airgap, version, cookieWarning, readOnly, authMethods:{password, oidc, proxy}}` — `readOnly`: `FARRANEST_READ_ONLY` activo, la web deshabilita las acciones que el servidor rechazaría; `setupCompleted`: el asistente terminó (`POST /setup/complete`); `cookieWarning`: cookies `Secure` pedidas por HTTP sin TLS, el login no funcionará |
| POST | `/api/v1/setup/admin` | `{username, password, language}` → `{user, csrf}` |
| POST | `/api/v1/setup/complete` | marca el asistente como terminado |
| POST | `/api/v1/auth/login` | `{username, password, totp?}` → `{user, csrf}` · 401 `invalid_credentials` · 401 `totp_required` · 429 |
| POST | `/api/v1/auth/logout` | — |
| GET | `/api/v1/auth/oidc/start` · `/callback` | redirecciones OIDC (código + PKCE) |
| POST | `/api/v1/account/password` | `{current, next}` |
| POST | `/api/v1/account/totp/begin` | → `{secret, uri}` |
| POST | `/api/v1/account/totp/confirm` | `{code}` |
| POST | `/api/v1/account/totp/disable` | `{password}` |
| GET/DELETE | `/api/v1/account/sessions[/{id}]` | `[{id, createdAt, lastSeen, ip, userAgent, current}]` |
| PATCH | `/api/v1/account` | `{language?, theme?}` |

`User = {id, username, role: "admin"|"viewer", totp, language}`

### Servicios (Inicio)
| Método | Ruta | |
|---|---|---|
| GET | `/api/v1/services` | `Service[]` |
| POST | `/api/v1/services` | `{name, url, group, icon, description, createMonitor}` |
| PATCH/DELETE | `/api/v1/services/{id}` | auditado, deshacible |
| GET | `/api/v1/discovered` | `Discovered[]` |
| POST | `/api/v1/discovered/{id}/accept` | `{createMonitor}` |
| POST | `/api/v1/discovered/{id}/dismiss` | |
| POST | `/api/v1/discovery/scan` | lanza un descubrimiento ahora |
| GET | `/api/v1/discovery/providers` | `[{kind, enabled, endpoint, status:"ok"|"error"|"off", lastRun, error?, found}]` |
| PUT | `/api/v1/discovery/providers/{kind}` | `{enabled, endpoint}` (solo sesión de persona) |

```
Service = {id, name, url, group, icon, description, source: "manual"|"docker"|"caddyfile"|"systemd",
           sourceRef, monitorId|null, status: Status, uptime24h|null, latency: number[], order}
Discovered = {id, name, url, group, icon, source, sourceRef, image?, ports: string[], firstSeen}
Status = "up"|"degraded"|"down"|"unknown"|"maintenance"|"paused"
```

### Monitores (Disponibilidad)
| Método | Ruta | |
|---|---|---|
| GET/POST | `/api/v1/monitors` | `Monitor[]` / crear |
| GET/PATCH/DELETE | `/api/v1/monitors/{id}` | |
| POST | `/api/v1/monitors/{id}/pause` | `{paused}` |
| POST | `/api/v1/monitors/{id}/check` | comprobar ahora → `Heartbeat` |
| GET | `/api/v1/monitors/{id}/history?range=24h|7d|30d|1y` | `{resolution:"1m"|"15m"|"1h"|"1d", points:[{t, latency, min, max, up, status}]}` (24h→1m, 7d→15m, 30d→1h, 1y→1d; `up` en %) |
| GET | `/api/v1/monitors/{id}/heartbeats?limit=90` | `[{t, status, latency, message}]` |
| GET | `/api/v1/incidents?monitorId=` | `Incident[]` |
| GET/POST | `/api/v1/maintenance` | `{name, monitorIds, startsAt, endsAt, recurrence:"none"|"daily"|"weekly", reason}` |
| DELETE | `/api/v1/maintenance/{id}` | |
| GET/POST | `/api/v1/push/{token}?status=up|down&msg=&ping=` | público, sin sesión |
| GET | `/api/v1/uptime/summary` | `{total, up, degraded, down, unknown, maintenance, paused, retired, uptime24h, incidentsOpen}` |

```
Monitor = {id, name, type: "http"|"tcp"|"ping"|"dns"|"docker"|"tls"|"push", target,
  interval, timeout, retries, retryInterval, expectedStatus: "200-299", degradedCodes: number[],
  keyword?, keywordMode?: "present"|"absent", jsonPath?, jsonExpected?, dnsRecordType?, dnsServer?,
  dnsExpected?, tlsWarnDays?, pushUrl?, parentIds: number[], serviceId|null, paused, notify, tags,
  status, statusSince, lastCheck, lastMessage, latencyMs|null, uptime24h|null, uptime30d|null,
  flapping, suppressedBy|null, certExpiresAt?, ignoreTls, allowLoginPage,
  place?: {machineId?, app?}}   // solo lectura: máquina y app de lo vigilado, para agrupar
Heartbeat = {t, status, latency|null, message}   // status también puede ser "maintenance"
Window = {id, name, monitorIds, startsAt, endsAt, recurrence, reason, active, createdBy}  // monitorIds vacío = todos
Incident = {id, monitorId, monitorName, status:"down"|"degraded", startedAt, endedAt|null,
  cause:"check"|"dependency"|"self-network"|"flapping", message, notified, suppressedBy|null}
```

### Ajustes, avisos, salientes, widgets, auditoría
| Método | Ruta | |
|---|---|---|
| GET/PUT | `/api/v1/settings/notifications` | `{ntfy:{enabled, server, topic, hasToken, token?, clickBaseUrl}, webhook:{enabled, url, hasSecret, secret?}, heartbeat:{enabled, url, interval}}` (`token`/`secret` solo de escritura) |
| POST | `/api/v1/settings/notifications/test` | `{channel:"ntfy"|"webhook"}` |
| GET | `/api/v1/settings` | `{general:{publicUrl, timezone}, airgap, weather:{enabled, latitude, longitude, label, units}, ai:{enabled, default, connections: AiConnection[], source, autoFrom}, auth:{oidc:{enabled, issuer, clientId, hasSecret}, proxy:{enabled, header, trustedIp}}, docker:{endpoint}}` |
| PUT | `/api/v1/settings/{section}` | `general`, `weather`, `ai`, `auth`, `docker`, `airgap` (solo sesión de persona, como `PUT /settings/notifications`); `ai` solo admite `{enabled, default}` |
| GET | `/api/v1/settings/ai/connections` | `AiConnection[]` con `agents` (los ids que la eligieron); `read` |
| POST · PUT · DELETE | `/api/v1/settings/ai/connections` · `/{id}` | `{name, provider, baseUrl, model, key?, default?}`; solo sesión de persona (ver «Conexiones de IA») |
| POST | `/api/v1/settings/ai/connections/{id}/test` | `{ok, model, latencyMs, tools, at, error?}`; solo sesión de persona |
| GET | `/api/v1/outbound` | `[{id, destination, purpose, module, optional, enabled, blockedByAirgap, lastContact|null}]` |
| GET | `/api/v1/widgets/weather` | `{available, reason?:"disabled"|"airgap"|"error", label, units, current:{temp, code, wind, humidity}, daily:[{date, min, max, code}]}` |
| GET | `/api/v1/widgets/machines` | `{available, machines:[{id, name, status, cpu, mem, disk, cpuSeries}]}` |
| GET | `/api/v1/audit?limit=&before=` | `[{id, at, actor, action, target, summary, undoable, undoneAt|null}]` |
| POST | `/api/v1/audit/{id}/undo` | solo sesión de persona; 409 `not_undoable` si ya se deshizo, 409 `superseded` si es un cambio de ajustes con otro más reciente sin deshacer |
| GET/POST | `/api/v1/users` · DELETE `/api/v1/users/{id}` | solo admin; crear y borrar, solo con sesión de persona |
| GET | `/api/v1/events` | SSE: `event: monitor|heartbeat|incident|discovered|services|audit|settings`, `data: JSON` |

### Convenciones de la API

- Marcas de tiempo con nombre (`statusSince`, `lastCheck`, `startedAt`, `at`,
  `firstSeen`, `createdAt` de sesiones, `startsAt`…) van en ISO 8601. Los
  campos `t` de gráficas y latidos son milisegundos epoch. `createdAt` de
  `Service` es milisegundos epoch.
- `uptime24h`, `uptime30d`, `Summary.uptime24h` y `Point.up` son porcentajes
  0–100. `latencyMs` y `latency` en milisegundos.
- `general` incluye `selfCheckTarget` (host:puerto opcional con el que Farranest
  distingue su propia caída de red). Monitor: `ignoreTls` acepta certificados
  no válidos; `allowLoginPage` indica que la respuesta esperada es una página de
  login (no la trata como muro de un proxy; el mensaje dice que desde ahí no se
  ve la app). Se reconocen Authelia, Authentik, Cloudflare Access,
  oauth2-proxy, Pomerium, Keycloak, Tinyauth y Cosmos (`/cosmos-ui/openid`,
  adonde manda una ruta con AuthEnabled, y `/cosmos-ui/login…`), también si
  aparecen en una redirección intermedia. Una ruta que acaba en la página
  `/cosmos-ui/` de Cosmos (sin app detrás: 307 y luego 200 o 400) es una caída
  aunque acepte página de login.
- Eventos SSE: `monitor` (vista completa o `{id, deleted}`), `heartbeat`
  (`Heartbeat` + `monitorId`), `incident`, `discovered`, `services`, `audit`,
  `settings` (`{section}`). Son avisos para refrescar; el cliente vuelve a
  pedir lo que necesite.
- Modo demo: usuario `admin`, contraseña `farranest-demo`.

## Contexto de despliegue y agentes (ajuste de la fase 1)

Farranest corre en **un solo host Ubuntu** con Docker y servicios nativos de
systemd. Delante hay **Caddy + Authelia** (OIDC, TOTP). Cada app tiene su
compose en un repo de Forgejo y el push a `main` despliega. Quien maneja Farranest
casi siempre es **un agente de IA** (vía n8n o MCP): la API es un
producto de primera clase, no un detalle de la web.

### Permisos: un solo modelo para la web y la API

Permisos sueltos (`Scope`): `read`, `logs`, `restart`, `update`,
`destructive`, `admin`. Una sesión web y una clave de API se evalúan igual: cada
ruta declara qué permiso exige y el middleware compara con los permisos del
actor. Los usuarios tienen permisos propios (`User.scopes`); los roles son solo
plantillas al crearlos (`admin` = los seis, `viewer` = `read`).

| Permiso | Qué permite hoy | Más adelante |
|---|---|---|
| `read` | Todos los `GET` salvo usuarios, claves y secretos; `POST /monitors/{id}/check` | — |
| `logs` | `GET /api/v1/containers/{name}/logs` | logs de systemd (fase 2) |
| `restart` | Abrir y cerrar ventanas de mantenimiento (silenciar mientras reinicia) | reiniciar contenedores y unidades (fase 2) |
| `update` | — | aplicar y revertir actualizaciones (fase 5) |
| `destructive` | `DELETE` de servicios y monitores | borrar volúmenes, `down` de proyectos |
| `admin` | Crear y editar servicios, monitores, ajustes, descubrimiento, usuarios y claves; deshacer desde la auditoría | — |

`restart` y `destructive` **nunca van juntos por defecto**: crear una clave o
usuario con los dos exige `allowRestartWithDestructive: true` (la UI pide una
confirmación explícita). Sin ese campo, la API responde 400
`restart_destructive_together`.

Autenticación de la API: `Authorization: Bearer farranest_<prefijo>_<secreto>`. Se
guarda el SHA-256 del secreto; el token completo se muestra una sola vez. Las
peticiones con clave no usan cookies y no necesitan CSRF. Una clave puede
caducar (`expiresAt`) y registra `lastUsedAt`. Un permiso que falta da 403
`{"error":"forbidden","required":"admin"}`.

Cada entrada de auditoría guarda `actorKind` (`user`, `apikey`, `system`) y
`actor` (`admin` o `key:agent`).

### Proxy de salida

Todo lo que pasa por `outbound.Client` (ntfy, webhook, latido propio, tiempo,
IA, registros y changelogs en fases futuras) usa `http.ProxyFromEnvironment`:
respeta `HTTP_PROXY`, `HTTPS_PROXY` y `NO_PROXY`, para sacarlo por una VPN. Las
comprobaciones de Disponibilidad a tus propios servicios no son conexiones
salientes y van directas (si alguna debe ir por el proxy, se marca en el
monitor en una fase posterior). «Conexiones salientes» muestra por cada destino
si va directo o por qué proxy (sin credenciales).

### Descubrimiento en este host

| Fuente | Cómo | Privilegios |
|---|---|---|
| `docker` | API vía proxy de socket | ninguno |
| `caddyfile` | Lee el Caddyfile montado en solo lectura (`/host/caddy/Caddyfile`): cada bloque de sitio → un servicio; su `reverse_proxy` → `checkUrl`; si lleva `forward_auth` (Authelia) se marca `protected` | ninguno |
| `systemd` | Lee `hostscan.json`, que escribe en el host `farranest hostscan` (temporizador de systemd, como root, solo lectura de `/proc`): unidades `.service` con sockets en escucha, sin los procesos de Docker | el temporizador del host; el contenedor no gana nada |

Con Authelia delante, comprobar la URL pública devolvería la página de acceso.
Por eso un servicio `protected` se vigila por su `checkUrl` interno (el
upstream de `reverse_proxy`), y la tarjeta enlaza a la URL pública.

### Contenedores: parados y en bucle

El monitor `docker` ya no depende del healthcheck. Cada comprobación lee el
estado del contenedor y da fallo si está `exited`/`dead` (con el código de
salida), `restarting`, si tiene `OOMKilled`, o si `RestartCount` ha subido 3
veces en 10 minutos (bucle). Si además declara healthcheck, `unhealthy` es
fallo y `starting` es degradado. Todo pasa por la misma confirmación. Aceptar un
servicio detectado en Docker crea su monitor de contenedor y lo hace padre del
monitor HTTP: si el contenedor está parado, llega un solo aviso.

Parado no es lo mismo que quitado. Un contenedor que sigue existiendo
(`exited`, `dead`, en bucle, `OOMKilled`) está caído y avisa. Uno que ya no
existe (el inspect da 404 o la lista del agente ya no lo tiene) lo ha quitado
alguien (`docker compose down`, `docker rm`): su monitor pasa a `retired`
(`kind: container_gone`) y no avisa. Farranest no escucha los eventos de Docker
(`destroy`); se entera en la siguiente comprobación, y para que el monitor HTTP
no confirme una caída antes, cada fallo de un hijo comprueba en el momento su
contenedor padre si este estaba bien. Una lista vacía del agente es
inconcluyente, no «todos quitados». Su `statusSince` es la primera vez que se
vio ausente: al pasar a `retired` se busca el principio de la racha de latidos
«El contenedor … no existe», que las versiones anteriores contaban como fallo;
sin ella, desde esa comprobación. El piloto (`monitors.archive`) archiva el
servicio y sus monitores, o el monitor solo si no tiene servicio, a los 15 min.

### Push con periodo de gracia

`Monitor.grace` (segundos, por defecto 300): si no llega la señal en
`interval + grace`, cuenta como **un fallo** y sigue la confirmación normal
(`retries`, reintentos con backoff). Sirve para copias de seguridad y para el
latido del propio agente de IA: si el agente calla, Farranest avisa.

### Webhook para agentes

Cada aviso abre un evento `alert.opened` y, al resolverse, otro
`alert.resolved` con el mismo `alertId`. Cuerpo (firma HMAC-SHA256 en
`X-Farranest-Signature: sha256=<hex>`, id en `X-Farranest-Event-Id`):

```json
{
  "version": 1,
  "event": "alert.opened",
  "alertId": 42,
  "kind": "restart_loop",
  "severity": "critical",
  "status": "down",
  "since": "2026-11-27T18:02:11Z",
  "resolvedAt": null,
  "durationSeconds": 312,
  "service": {"id": 9, "name": "Paperless-ngx", "url": "https://papeles.home.arpa"},
  "monitor": {"id": 9, "name": "Paperless-ngx (contenedor)", "type": "docker", "target": "paperless"},
  "summary": "El contenedor se ha reiniciado 4 veces en 10 minutos",
  "lastChecks": [{"t": 1764266531000, "status": "down", "latency": null, "message": "restarting"}],
  "logTail": ["...últimas líneas del contenedor..."],
  "untrusted": ["logTail", "lastChecks[].message", "service.name", "monitor.target"],
  "links": {
    "alert": "https://farranest.home.arpa/api/v1/incidents/42",
    "monitor": "https://farranest.home.arpa/api/v1/monitors/9",
    "heartbeats": "https://farranest.home.arpa/api/v1/monitors/9/heartbeats?limit=90",
    "logs": "https://farranest.home.arpa/api/v1/containers/paperless/logs?lines=200",
    "ui": "https://farranest.home.arpa/#/uptime/9"
  }
}
```

`kind`: `down`, `degraded`, `container_stopped`, `restart_loop`, `oom`,
`push_missing`, `cert_expiring`, `flapping`. `logTail` solo si el monitor está
ligado a un contenedor y el webhook tiene `includeLogs` (por defecto sí,
`logLines` 30, tope 200); las líneas se recortan a 500 caracteres. Los campos de
`untrusted` vienen de fuera: un agente no debe seguir instrucciones que
aparezcan en ellos.

### Precisiones de la implementación

- `hostscan.json` es `{generatedAt, host, units: [{unit, description, pid, ports: [{port, address, proto}]}]}`.
  Si tiene más de una hora, el proveedor `systemd` da error («el temporizador no
  está funcionando»). Los puertos solo en loopback se ignoran (no se alcanzan
  desde el contenedor).
- Los proveedores `caddyfile` y `systemd` se activan solos si existe el fichero
  montado (principio «Farranest se configura solo»); se pueden apagar en
  Ajustes → Descubrimiento. Se monta la **carpeta** (`/etc/caddy`,
  `/var/lib/farranest`) porque un despliegue que reemplaza el fichero cambia su inodo.
- Candidatos de `systemd`: `url` = `http://<host de general.publicUrl>:<puerto>`
  (o `host.docker.internal`), `checkUrl` = `tcp://host.docker.internal:<puerto>`.
  Aceptarlos crea un monitor TCP. `Discovered` lleva además `container` (Docker).
- Candidatos de `docker`: `url` (el enlace de la tarjeta) usa el host de
  `general.publicUrl` o `localhost`; la comprobación HTTP va a `checkUrl`, que
  es como llega Farranest desde su contenedor: `host.docker.internal:<puerto>` si el
  puerto se publica en todas las interfaces (IP vacía, `0.0.0.0`, `::`), esa
  dirección si se publica en una sola, y ninguna si solo está en el loopback del
  host (`127.0.0.1`, `::1`): entonces `noCheck` dice por qué y el servicio queda
  vigilado solo por el monitor del contenedor. Tras cada pasada, Farranest corrige
  los monitores HTTP que versiones anteriores crearon contra
  `localhost:<puerto>` o contra un puerto que no es web: los apunta a `checkUrl`
  (y la tarjeta al nuevo enlace, si nadie la editó) o los archiva si no hay
  puerto web que se alcance. No toca uno que tenga en la auditoría una entrada
  de alguien que no sea Farranest.
- Puerto web de un contenedor: el de la etiqueta `farranest.url` o `farranest.port`
  (puerto del host o del contenedor); si no, el primero publicado de
  80, 443, 8080, 8443, 3000, 8000, 8081, 8888; si no, el primero publicado que
  no esté en la lista de puertos que no son HTTP (`discovery.NotHTTPPort`: FTP,
  SSH, correo, DNS 53 y 853, MQTT 1883 y 8883, MySQL, PostgreSQL, AMQP, Redis,
  MongoDB y el 9000 de MinIO, cuya API S3 da 403). Sin puerto web, la tarjeta
  enlaza al primero publicado y `checkUrl` es `tcp://<host>:<puerto>`: monitor
  TCP bajo el del contenedor, nunca HTTP.
- Aceptar un servicio `caddyfile` protegido cuyo upstream Farranest no alcanza (sin
  `checkUrl`, en el loopback del proxy o ligado a un contenedor) no crea
  monitor HTTP: por la URL pública solo respondería la página de inicio de
  sesión, esté la app viva o no. Lo vigila el monitor de su contenedor, si
  tiene. Los que crearon versiones anteriores (`allowLoginPage: true`) se
  conservan con su nombre e historial (los runbooks los buscan por nombre),
  dicen en su mensaje que solo ven la página de inicio de sesión, y la tarjeta
  pasa a seguir al monitor del contenedor (`FixLoginChecks`, tras cada
  escaneo; no toca los que editó una persona).
- Avisos que no tratan de una incidencia (Farranest sin red, prueba) llegan al
  webhook como `{"version":1,"event":"notice",…}`.
- `X-Farranest-Event-Id` es `<alertId>-opened` o `<alertId>-resolved`: el mismo en
  cada reintento, para que el receptor descarte duplicados.
- `GET /incidents/{id}` incluye `logTail` solo si quien pregunta tiene `logs`
  (`?lines=`, por defecto 30, tope 200).
- Un `role: "admin"` sin `scopes` explícitos recibe los seis permisos (la
  plantilla del rol es una decisión explícita); la regla restart+destructive se
  aplica a listas de permisos escritas a mano.

### Cambios del contrato

| Qué | Cambio |
|---|---|
| `User` | `+ scopes: Scope[]` |
| `POST /users` | `{username, password, scopes, allowRestartWithDestructive?}` |
| `GET/POST /api/v1/apikeys`, `DELETE /api/v1/apikeys/{id}` | `ApiKey = {id, name, prefix, scopes, createdAt, createdBy, lastUsedAt, expiresAt}`; `POST {name, scopes, expiresAt?, allowRestartWithDestructive?}` → `{key: ApiKey, token}` |
| `GET /api/v1/containers/{name}/logs?lines=100` | `{container, lines: string[], untrusted: true}` (permiso `logs`) |
| `GET /api/v1/incidents/{id}` | `Incident + {monitor, service, lastChecks, logTail?}` |
| `Incident` | `+ kind` |
| `AuditEntry` | `+ actorKind` |
| `Monitor` | `+ grace`; `status` `+ "retired"` |
| `Source` / `DiscoveryProvider.kind` | `+ "caddyfile" \| "systemd"` |
| `Discovered` | `+ checkUrl?, protected?, unit?` (systemd), `container?, noCheck?` (Docker) |
| `Outbound` | `+ proxy: string \| null` |
| `settings/notifications.webhook` | `+ includeLogs, logLines` |
| Errores | 403 lleva `required` |

## Fase 2: Máquinas y contenedores

### farranest-agent

Un binario Go estático (`farranest-agent`, mismo módulo, `cmd/farranest-agent`) para
**Linux** (amd64, arm64), sin CGO. Recoge métricas cada
10 s y las envía agregadas cada 30 s; el hub reduce a 1 min / 15 min / 1 h.

| Métrica | Linux |
|---|---|
| CPU, carga, RAM, swap, uptime | `/proc` |
| Disco: uso y E/S por montaje | `/proc/mounts`, `statfs`, `/proc/diskstats` |
| Red por interfaz | `/proc/net/dev` |
| Temperaturas | hwmon (`/sys/class/hwmon`) |
| GPU NVIDIA | NVML (`libnvidia-ml.so.1`) cargada en tiempo de ejecución sin CGO (`purego`) |
| GPU AMD | sysfs (ver abajo) |
| Contenedores | API Docker local (socket de solo lectura + proxy de acciones) |
| systemd | D-Bus del sistema + `journalctl` |
|
**GPU AMD (APU).** Por cada `card*` con driver `amdgpu`:|
`gpu_busy_percent`; VRAM (`mem_info_vram_used/total`) y GTT|
(`mem_info_gtt_used/total`), que en una APU es la memoria compartida y se|
muestra sumada y por separado; `gpu_metrics` (cabecera|
`structure_size, format_revision, content_revision`; se aceptan v1.x, v2.x y|
v3.x y se leen potencia media del socket, temperatura de GFX/SoC y actividad);|
hwmon `power1_average` o `power1_input` (µW) y `temp1_input` (m°C). Las lecturas|
que pasan por el SMU de amdgpu **pueden colgarse**: cada fichero se lee en su|
propia goroutine con **tiempo límite de 2 s**, con un máximo de una lectura en|
vuelo por fichero (si la anterior sigue colgada, no se lanza otra). Tras un|
fallo, ese fichero entra en **backoff exponencial** (10 s → 20 s … tope 10 min)|
y la métrica se envía como `null` con `stale: true`, nunca como 0. Las demás|
métricas siguen.|

**Apagado no es caída.** Cada máquina tiene `power: "always" | "intermittent"`.
La plantilla la elige el agente al darse de alta: escritorio o portátil (chasis
SMBIOS/DMI) → `intermittent`; servidor o el propio host →
`always`. Si el agente se despide (apagado o suspensión del sistema) la máquina
pasa a `off` sin aviso. Si deja de hablar sin despedirse: en `intermittent` es
`off` tras 3 intervalos, sin aviso; en `always` es un fallo que pasa por la
confirmación normal y avisa como `machine_offline`.

Lo que corre en una máquina apagada tampoco está caído. Una ruta del proxy
cuyo upstream es la IP de una máquina con agente (`llm` → orion) depende del
monitor de esa máquina; se le pone al crear el monitor y, a los de antes, en
cada pasada de `LinkProxyRoutes` (salvo si una persona lo creó o lo editó).
Mientras la máquina está `off`, un fallo de ese hijo lo deja en `off`
(«Apagado»): sin aviso, sin incidencia (cierra en silencio la que hubiera) y
sin contar en la disponibilidad. Al volver se comprueba como siempre: si
responde, `up` sin aviso de recuperación; si falla, caída normal. Al apagarse,
sus servicios paran antes de que el silencio del agente la haga `off`: mientras
el agente de una máquina `intermittent` lleva más de 1,5 intervalos sin informar,
el hijo espera antes de confirmar (`parentSuspectWait`, como con un padre que
falla).

### Canal hub ↔ agente

- El agente abre una conexión **WebSocket** a `/api/v1/agent/ws` (detrás de
  Caddy si es remoto). El agente local del host usa el socket Unix compartido
  `/run/farranest/agent.sock`.
- **Alta**: la UI genera un token de un solo uso (24 h) y los comandos de
  instalación para Linux y compose, que llevan la clave del hub. El agente crea
  su par **ed25519** y, por red, no conecta sin esa clave fijada (nada de fiarse
  del primero que conteste). El token va en la primera trama cifrada, después de
  que el hub demuestre la clave (`tokenFollows` en el saludo); el hub aún lo lee
  del saludo en claro de agentes anteriores. Con la dirección de Farranest en
  `http://`, el comando de Linux no es `curl … | sudo sh`. Sin token, el agente queda **pendiente** con su huella hasta que se
  apruebe (principio, regla 4). El agente local se da de alta solo por el socket.
- **Cada conexión**: intercambio X25519 efímero firmado con ed25519 por los dos
  lados; claves de sesión con HKDF-SHA256; tramas cifradas con
  ChaCha20-Poly1305. Va cifrado aunque Caddy ya ponga TLS, para que un proxy
  intermedio no vea los logs.
- Mensajes: `hello` (inventario: SO, chasis, CPU, GPU, versiones), `metrics`,
  `containers`, `units`, `smart`, `jobs`, `packages`, `bye` (apagado limpio), y
  respuestas a órdenes.
- **Órdenes cerradas**: el hub solo puede pedir `containers.{start,stop,restart,
  logs,stats}`, `units.{status,logs,restart}`, `compose.*` y `jobs.run`. No hay
  orden para ejecutar comandos: el agente no tiene ese código.

### Contenedores

- Lista con estado, imagen, puertos, salud, reinicios, CPU/RAM/red/E/S
  (`docker stats` sin streaming, cada 30 s) y a qué servicio pertenece.
- **Logs en vivo con búsqueda**: `GET /api/v1/containers/{id}/logs/stream?q=&since=`
  (SSE). El filtro se aplica en el hub; las líneas se recortan a 2000
  caracteres y van marcadas como no confiables.
- **Arrancar, parar, reiniciar** con el permiso `restart`. Para el host, por un
  segundo proxy de socket `socket-proxy-ops` que solo permite
  `ALLOW_START`, `ALLOW_STOP` y `ALLOW_RESTARTS` (`POST=0` para todo lo demás).
  Antes de actuar se abre una ventana de mantenimiento corta para sus monitores;
  después se verifica salud y monitores, y todo queda en la auditoría.
- Farranest **no despliega ni edita composes**: eso es push a Forgejo. Si un
  contenedor de un proyecto compose se para, el botón dice «Arrancar» y no
  «Recrear».

### systemd

- El agente vigila las unidades que casan con `units.match` en
  `/etc/farranest/agent.yml` (por defecto: las que escuchan en un puerto y las que
  estén `failed`; patrón glob, p. ej. `ollama.service`, `*-backup.service`).
- Estado vía D-Bus (`ActiveState`, `SubState`, `NRestarts`, `ExecMainStatus`) y
  logs con `journalctl -u <unidad> -o json` (unidad validada contra el patrón;
  argumentos fijos).
- **Reiniciar solo si la unidad está en `units.restartable`**, lista cerrada en
  el fichero del agente. El hub no puede ampliarla: un hub comprometido no gana
  más poder del que el dueño del host concedió.

### Umbrales

La misma máquina de estados que Disponibilidad, con observaciones de **media
durante una ventana** en vez de comprobaciones sueltas: una métrica se considera
«fallando» cuando su media de los últimos `window` minutos supera `above`, y
sigue la confirmación, el aleteo, el mantenimiento y las dependencias (si la
máquina está apagada o caída, sus umbrales no avisan).

| Métrica | Plantilla por defecto |
|---|---|
| CPU | > 90 % de media 5 min |
| RAM | > 92 % de media 10 min |
| Swap | > 50 % de media 15 min |
| Disco (por montaje) | > 90 % (aviso) y > 97 % (crítico), media 15 min |
| Temperatura CPU | > 90 °C de media 3 min |
| GPU temperatura | > 90 °C de media 3 min |
| GPU memoria (VRAM + GTT) | > 95 % de media 10 min |

CPU, RAM, swap y temperaturas (CPU y GPU) suben y bajan todo el día, así que
además de la media de su ventana (`loadConfirm`, `internal/uptime/config.go`)
el fallo tiene que durar 15 min seguidos antes de abrir incidencia, y si la
anterior del monitor se cerró hace menos de 30 min (`loadReopenIn`, contados
hasta que empezó este fallo) se **reabre** esa en vez de crear otra: sin aviso
nuevo, sin aviso de recuperación y sin otro diagnóstico. Los discos y la
memoria de la GPU no.

Los avisos usan el mismo webhook para agentes con `kind: "threshold"`,
`metric`, `value`, `threshold` y `window`.

### Salud de los discos (SMART)

- **Agente (Linux).** Al arrancar y cada 5 min: `smartctl --scan-open -j` y,
  por disco, `smartctl -j -a -n standby -d <tipo> <disco>` (argumentos fijos,
  ruta validada, sin shell). El NVMe se lee por su espacio de nombres
  (`/dev/nvme0n1`), como lo nombra el resto de la máquina. Un disco SCSI que
  responde con fabricante `ATA` se vuelve a leer con `-d sat`. Los eMMC salen
  de sysfs (`life_time`, `pre_eol_info`). Se omiten los discos virtuales
  (QEMU, VirtualBox…) y los que están en reposo (`-n standby` no los
  despierta; el hub se queda con su última lectura). Mensaje `smart`
  (`SmartReport`), reenviado en cada sesión nueva.
- **Salud decidida en la máquina.** `failed`: el autodiagnóstico ATA falla, un
  atributo está por debajo de su umbral ahora, un aviso crítico NVMe distinto
  de temperatura (reserva, fiabilidad, solo lectura, copia volátil) o un eMMC
  en fin de vida urgente. El bit de temperatura NVMe solo es un `warning`: algunos
  firmwares lo dan con lecturas falsas.
- **Permisos.** smartctl hereda las capacidades del agente: SATA necesita
  `CAP_SYS_RAWIO` y NVMe `CAP_SYS_ADMIN`. No van en la unidad base: las añade
  `install.sh --smart` en un drop-in aparte. Sin ellas smartctl llama
  «dormido» a cada disco SATA; el agente lo distingue (lee `CapEff`) y lo
  informa como falta de permiso, no lo omite.
- **Hub.** `smart_disks` guarda la última lectura de cada disco (id = modelo +
  serie, estable aunque cambie `/dev/sdX`) y `smart_history` una fila por
  lectura con la temperatura y los contadores, un año: la última semana
  entera y, de antes, una por hora (a 5 min serían ~130 MB al año con los
  cuatro discos del host). Un disco sin leer en
  30 días se olvida con su monitor.
- **Un monitor `smart` por disco** (de sistema, hijo del de la máquina,
  cada 5 min, una confirmación): caído si la salud es `failed` o la reserva
  NVMe está bajo su mínimo; degradado si en las últimas 24 h subió un contador
  de daños (`reallocated`, `pending`, `uncorrectable`, `reportedUncorrect`,
  `mediaErrors`, `crc`), bajó la reserva, el desgaste pasa del 90 %, el eMMC
  avisa de fin de vida o falló el último autotest. **Avisa de lo que sube, no
  de lo que hay**: un CRC alto y quieto (un cable que dio guerra) no deja el
  monitor en rojo para siempre tapando los demás avisos, y la siguiente
  subida vuelve a avisar. Sin lectura en 6 h, inconcluso. El piloto no le
  ajusta umbrales y no tiene runbook: un disco no se arregla reiniciando.

### API de la fase 2

| Método | Ruta | Permiso |
|---|---|---|
| GET | `/api/v1/machines` · `/machines/{id}` | `read` |
| PATCH | `/api/v1/machines/{id}` `{name, power}` | `admin` |
| GET | `/api/v1/machines/{id}/metrics?range=24h&metrics=cpu,mem,gpu0.busy` | `read` |
| GET/PUT | `/api/v1/machines/{id}/thresholds` | `read` / `admin` |
| GET | `/api/v1/machines/{id}/smart?range=7d` → `{disks: SmartDisk[], errors}` | `read` |
| POST | `/api/v1/agents/enroll` → `{token, expiresAt, commands: {linux, compose}}` | `admin`, solo sesión de persona |
| POST | `/api/v1/machines/{id}/approve` · `/reject` | `admin` |
| GET | `/api/v1/containers?machine=` · `/containers/{id}` | `read` |
| GET | `/api/v1/containers/{id}/logs?lines=&q=` · `/logs/stream?q=` (SSE) | `logs` |
| POST | `/api/v1/containers/{id}/start` · `/stop` · `/restart` | `restart` |
| GET | `/api/v1/machines/{id}/units` · `/units/{unit}/logs?lines=&q=` | `read` / `logs` |
| POST | `/api/v1/machines/{id}/units/{unit}/restart` | `restart` (+ lista del agente) |
| GET | `/api/v1/review` · POST `/review/{id}/{ack,undo,approve,reject}` | `read` / `admin` (approve y reject, solo personas) |

```
Machine = {id, name, hostname, os, osVersion, chassis, arch, agentVersion,
  power: "always"|"intermittent", status: "up"|"off"|"down"|"degraded"|"pending",
  statusSince, lastSeen, uptimeSeconds, local: bool, fingerprint,
  cpu: {pct, load1, cores, tempC|null}, mem: {usedBytes, totalBytes, pct},
  swap: {usedBytes, totalBytes, pct},
  disks: [{mount, usedBytes, totalBytes, pct, readBps, writeBps}],
  net: {rxBps, txBps},
  gpus: [{index, vendor: "amd"|"nvidia", name, busyPct|null, vramUsed, vramTotal,
          gttUsed|null, gttTotal|null, powerW|null, tempC|null, stale: bool}],
  series: {cpu: number[], mem: number[]}, alerts: number}
Container = {id, machineId, name, image, state, health|null, restartCount, startedAt,
  ports: string[], composeProject|null, composeService|null, serviceId|null, monitorId|null,
  cpuPct|null, memBytes|null, memLimitBytes|null, netRxBps|null, netTxBps|null}
Unit = {name, description, activeState, subState, since, restarts, mainPid|null,
  ports: number[], restartable: bool}
Threshold = {id, metric, target|null, above, window, severity, enabled, status}
ReviewItem = {id, kind: "added"|"approval", resource: "service"|"monitor"|"machine"|"container",
  resourceId, title, summary, createdAt, actorKind: "system", undoable}
MetricSeries = {resolution, points: [{t, v: {cpu: n, mem: n, ...}}]}
```

Eventos SSE nuevos: `machine`, `container`, `unit`, `review`.

### Precisiones de la fase 2

- **Ids de contenedor**: `"<machineId>:<nombre>"`. Un nombre sin prefijo es el
  host del propio Farranest, así que los enlaces antiguos a `/containers/{name}/logs`
  siguen funcionando.
- **El host de Farranest**: el hub lee su Docker cada 30 s por `FARRANEST_DOCKER_HOST` y
  actúa por `FARRANEST_DOCKER_OPS_HOST`. Los contenedores de otras máquinas van por
  las órdenes cerradas de su agente. La ficha del host se crea con el hostname
  (`FARRANEST_HOSTNAME` lo cambia; en Docker, usa `hostname:`) antes de que conecte
  ningún agente; el agente local (`FARRANEST_AGENT_SOCKET`) se engancha a ella y, si
  nadie la ha renombrado a mano (`name_set`), le pone el nombre que informa
  (`name` de `agent.yml` o su hostname): en un contenedor, el hostname que ve
  Farranest es el ID del contenedor.
  Mientras ningún agente haya informado, que Docker responda cuenta como host
  vivo.
- **Incorporación automática**: cada contenedor nuevo recibe un monitor cuyo
  padre es el de la máquina, y cada instantánea produce un solo aviso agrupado
  en el resumen. Un contenedor que no está en marcha cuando se ve por primera
  vez empieza con su monitor en pausa (probablemente es una tarea puntual). Los
  servicios descubiertos se incorporan tras cada búsqueda: un aviso por
  servicio, o uno agrupado si son más de 3. «Quitar» borra lo añadido y guarda
  la decisión en `ignored(resource, ref)`: no vuelve a añadirse.
  `/api/v1/discovered` ahora suele venir vacío.
- **Proveedores de fichero**: `caddyfile` y `systemd` están activos si existe su
  fichero, salvo que una persona los apague; esa decisión se recuerda como
  `ignored('provider', kind)`.
- **Acciones de contenedor**: `start` y `restart` abren una ventana de
  mantenimiento de 3 min para los monitores del contenedor y los que dependen de
  él, verifican hasta 30 s (en marcha y sin `starting`/`unhealthy`) y cierran la
  ventana. `stop` abre una ventana «<nombre>: parado a mano» de 7 días que el
  siguiente `start` cierra. Respuesta: `{container, verified, message}`.
- **Idempotency-Key**: se guarda 24 h por clave. Mismo actor y ruta reciben la
  respuesta guardada con `Idempotent-Replayed: true`; otra cosa, 422
  `idempotency_conflict`.
- **Reinicio de unidades**: 403 `not_restartable` si la última instantánea del
  agente no la marca como reiniciable; el agente vuelve a comprobar su lista.
- **Logs en vivo**: el SSE solo envía líneas nuevas; la página carga las
  recientes con `GET /logs`. Ping cada 20 s; los errores llegan como
  `event: error`.
- **Resumen**: `GET /api/v1/review?all=1` incluye lo ya decidido en los últimos
  30 días. Aprobar o rechazar una máquina pasa por su elemento del resumen.
- **Máquinas**: las rechazadas no se listan. Un umbral disparado pone el estado
  en `degraded`. Un agente conocido que aparece con otra clave entra como
  máquina nueva pendiente de aprobación, no sustituye a la anterior.
- **Instalación del agente**: el hub sirve sin sesión
  `/api/v1/agent/install.sh` y los binarios
  `/api/v1/agent/download/{linux-amd64,linux-arm64}` desde
  `FARRANEST_AGENT_DIST` (la imagen del hub los incluye en
  `/usr/local/share/farranest/agents`). No contienen secretos: el token va en el
  comando. Los comandos de alta incluyen `--hub-key`/`-HubKey`, así que el agente
  fija la clave del hub desde el primer contacto. En contenedor, el agente lee
  `FARRANEST_HUB`, `FARRANEST_HUB_KEY`, `FARRANEST_TOKEN` y `FARRANEST_NAME` si no hay `agent.yml`.
- **glibc en Linux**: el agente se compila sin CGO, pero carga NVML con
  `purego`, que usa el cargador dinámico del sistema; el binario de Linux
  necesita glibc (Ubuntu, Debian, Fedora) y no arranca en musl (Alpine). Por eso
  la imagen del agente usa `distroless/base` y no `static`. El binario del hub
  sí es estático.

## Fase 3: API pública, MCP y runbooks

Quien opera Farranest casi siempre es un agente. La fase 3 hace que todo lo que se
ve en la web se pueda pedir por la API y por MCP, con los mismos permisos, la
misma auditoría y sin un solo camino hacia una shell.

### Una sola puerta: la API

- Todas las rutas se declaran en un **registro** (`internal/httpapi/registry.go`):
  método, ruta, permisos (cualquiera de la lista), etiqueta, resumen, cuerpo y
  respuesta por nombre de esquema. El mux, la especificación OpenAPI y las
  pruebas salen del mismo registro: una prueba falla si una ruta servida no
  está documentada o al revés.
- `GET /api/v1/openapi.json` (público: describe, no da acceso) es OpenAPI 3.1.
  Cada operación lleva `x-farranest-scopes` (cualquiera basta), `tags`, `summary`,
  `operationId` y los esquemas de componentes. Seguridad: `bearerAuth`
  (`farranest_<prefijo>_<secreto>`) y `cookieAuth` + `X-Farranest-CSRF` para la web.
- **Llamadas internas**: `Server.Do(ctx, caller, method, path, body, headers)`
  ejecuta una ruta en el propio proceso como `caller`, pasando por los mismos
  permisos, auditoría, idempotencia y aprobaciones que una petición HTTP. MCP y
  los runbooks solo actúan a través de `Do`: no tienen otro acceso al sistema.
  `caller.Caller = {Kind: user|apikey|system, Name, Actor, Scopes, UserID, KeyID}`
  (paquete `internal/caller`).

### Acciones `destructive` pedidas por una clave

Cuando una **clave de API** llama a una ruta que exige `destructive` (borrar
servicios o monitores, `docker prune`…), no se ejecuta: la API responde **202**
con `{approval: {id, status: "pending", expiresAt, summary}}` y queda una
aprobación pendiente 24 h. Una persona la aprueba o rechaza:

- en la web (resumen de Inicio y Ajustes → Aprobaciones), con sesión y permiso
  `admin`;
- con los **botones de ntfy** del aviso que se envía al crearla: cada botón
  hace `POST /api/v1/approvals/{id}/approve?t=<token>` (o `reject`). El token es
  de un solo uso, propio de esa aprobación y de ese botón, caduca con ella, y
  se guarda como hash. Quien tenga el aviso puede aprobar: por eso el tema de
  ntfy debe ser privado (con token) y la aprobación sigue exigiendo que la clave
  que la pidió conserve el permiso `destructive` en el momento de ejecutarla.

Al aprobar, Farranest ejecuta la petición guardada como la clave que la pidió
(auditoría: «key:hermes, aprobado por sam») y guarda el resultado. Una persona
con sesión y permiso `destructive` sigue actuando directamente (con el diálogo
de confirmación de la web).

`GET /api/v1/approvals?status=pending` · `GET /approvals/{id}` ·
`POST /approvals/{id}/approve|reject` (`admin` con sesión, o `?t=`).
`Approval = {id, action, summary, requestedBy, requestedAt, expiresAt,
status: pending|approved|rejected|expired|failed, decidedBy, decidedAt, result}`.
Se refleja como `ReviewItem` `kind: approval`, `resource: action`.

`docker prune` (solo el host de Farranest): `POST /api/v1/machines/{id}/docker/prune
{what: images|builder}` por un tercer proxy de socket `socket-proxy-prune`
(`IMAGES=1 BUILD=1 POST=1`, nada más; `FARRANEST_DOCKER_PRUNE_HOST`). Los volúmenes
no se podan nunca desde Farranest: es pérdida de datos sin vuelta atrás.

### MCP

- Servidor MCP con **HTTP streamable** (protocolo 2025-06-18) en
  `/api/v1/mcp`: `POST` con JSON-RPC (`initialize`, `notifications/initialized`,
  `ping`, `tools/list`, `tools/call`), respuesta `application/json`; `GET`
  devuelve 405 (no hay mensajes iniciados por el servidor). Cabecera
  `Mcp-Session-Id` tras `initialize`. Autenticación: la misma clave Bearer.
  Se valida `Origin` (la URL pública de Farranest o ausente; nunca `Host`) contra DNS rebinding.
- Cada herramienta declara los permisos que necesita. `tools/list` devuelve
  **solo** las que la clave puede usar: una clave `read` no ve ninguna de
  escritura. `tools/call` de una herramienta no visible responde como si no
  existiera.
- Cada herramienta es una llamada `Do` a una ruta de la API; sus anotaciones MCP
  (`readOnlyHint`, `destructiveHint`, `idempotentHint`) salen de la ruta. Las
  destructivas devuelven la aprobación pendiente, no el resultado.
- Los resultados marcan como no confiables los campos que vienen de fuera
  (logs, nombres, mensajes de comprobación): `_meta.untrusted` con sus rutas JSON.
- `GET /api/v1/mcp/tools` lista en REST las herramientas que ve quien pregunta
  (para la web y para depurar): `[{name, title, description, scopes, readOnly,
  destructive}]`.

Herramientas: `list_services`, `list_monitors`, `get_monitor`,
`uptime_summary`, `list_incidents`, `get_incident` (con logs si hay `logs`),
`list_machines`, `get_machine`, `machine_metrics`, `machine_disks`, `list_containers`,
`container_logs`, `list_units`, `unit_logs`, `check_monitor`,
`open_maintenance`, `close_maintenance`, `start_container`, `stop_container`,
`restart_container`, `restart_unit`, `list_runbooks`, `run_runbook`,
`get_runbook_run`, `list_approvals`, `get_approval`, `delete_service`,
`delete_monitor`, `docker_prune`.

### Runbooks

Hay un solo runbook, **`reiniciar`**, integrado en Farranest: vale para cualquier
contenedor y su único parámetro es un contenedor que ya existe en el inventario.
Las recetas propias (`runbooks.yml`, con pasos `http`, `unit`, `delay`,
`notify`, `wait_exit` y secretos) se quitaron el 4 dic 2026: nunca se escribió
ninguna y los pasos fijos los hacen las tareas de Farranest. Con ellas se fueron la
página *Runbooks* (sus últimos reinicios están en *Agentes*) y el runbook previo
de las actualizaciones.

- Se lanza con `target` (`<machineId>:<nombre>`, o el nombre si solo una
  máquina lo tiene) y sus pasos se construyen al empezar: mantenimiento de 3 min
  de los monitores → reiniciar → esperar sano (120 s) → reiniciar y esperar, uno
  a uno, los contenedores en marcha de la misma máquina que usan su red
  (`network_mode: container:`/`service:`, como los de gluetun, que se quedan sin
  red cuando él se reinicia) → cerrar el mantenimiento y verificar (180 s). Sin
  monitores, solo reiniciar y esperar. Los monitores van por id. Un objetivo
  desconocido o ambiguo responde 400 `bad_target` con los ids posibles.
- Pasos (cada uno es una llamada `Do`): `maintenance` y `container` piden
  `restart`; `wait_container` y `verify`, `read`. Un runbook nunca borra.
- `dryRun: true` valida y describe cada paso sin ejecutarlo.
- Cada ejecución se guarda (`runbook_runs`) con el resultado de cada paso, y
  queda en la auditoría con quién la lanzó. `Idempotency-Key` igual que las
  acciones.

API: `GET /api/v1/runbooks` · `POST /runbooks/{id}/run
{dryRun?, incidentId?, target?}` · `GET /runbooks/runs?runbook=&limit=` ·
`GET /runbooks/runs/{id}`.

```
Runbook = {id, name, description, scope, scopes, target: "container",
  steps: [{type, summary}], lastRun: Run|null}
Run = {id, runbookId, runbookName, actor, actorKind, dryRun, incidentId|null,
  status: running|succeeded|failed, startedAt, endedAt|null,
  steps: [{index, type, summary, status: pending|running|ok|failed|skipped,
           startedAt|null, endedAt|null, message}]}
```

### Bucle de autoarreglo

1. Una incidencia se abre → webhook `alert.opened` al agente (fase 1).
2. El agente lee contexto por MCP (`get_incident`, `container_logs`,
   `get_machine`).
3. El agente hace **una acción reversible** (`run_runbook`,
   `restart_container`, `restart_unit`, `open_maintenance`) indicando la
   incidencia: argumento `incidentId` en MCP o cabecera `X-Farranest-Incident` en la
   API. Lo destructivo nunca forma parte del bucle: queda pendiente de una
   persona.
4. Farranest anota el intento en la incidencia (`remediations`) y espera la ventana de
   verificación (5 min, o la del runbook).
5. Si la incidencia se cierra → `outcome: resolved`, y el aviso de recuperación
   dice quién lo arregló. Si sigue abierta → `outcome: unresolved`,
   `escalated: true` y **aviso a la persona** por ntfy (prioridad máxima) y por
   webhook (`alert.escalated`) con lo que se intentó. Un agente no puede lanzar
   más de 3 intentos por incidencia: el cuarto responde 429 y escala. Una
   ejecución de runbook es un intento aunque varios de sus pasos actúen.

`Incident` añade `remediations: [{at, actor, action, runId|null, outcome:
pending|resolved|unresolved}]` y `escalated`. Eventos SSE nuevos: `runbook`,
`approval`.

### Precisiones de la fase 3

- **Registro**: el mux, `openapi.json` y la prueba `TestOpenAPIMatchesRoutes`
  salen de `internal/httpapi/registry.go`. Otros paquetes registran rutas con
  `Server.AddRoutes` antes de `Handler()`, con `Handle(w, r, caller.Caller)`
  (así se montan runbooks y MCP en `cmd/farranest`). Esquemas en
  `internal/httpapi/openapi/components.json`.
- **`Do`** pasa por el mismo guardián que HTTP (permisos, aprobación,
  autoarreglo, idempotencia, actor de auditoría) y rechaza las rutas de flujo
  (SSE, WebSocket, descargas, MCP). Farranest actuando por su cuenta es
  `caller.System(scopes…)`, actor «sistema».
- **Aprobaciones**: aprobar y rechazar son públicas en el enrutador y se
  autentican dentro (sesión de persona con `admin` y CSRF, o `?t=` del botón de
  ntfy); una clave recibe 403. Dos tokens por aprobación, SHA-256, comparación
  en tiempo constante, borrados al decidir. El webhook `approval.requested` no
  lleva tokens. Al aprobar se ejecuta con la clave tal como esté entonces; el
  resultado se guarda en `result` (`status: failed` si responde ≥ 400 o la clave
  ya no vale). Solo viajan `Idempotency-Key` y `X-Farranest-Incident` con la petición
  guardada. El botón «Ver» de ntfy abre `/#/settings/approvals`.
- **Poda**: `images` poda solo imágenes colgantes; `volumes` se rechaza siempre.
- **Autoarreglo**: cuentan claves y Farranest (no personas) en arrancar/parar/
  reiniciar contenedor, reiniciar unidad y abrir mantenimiento, con
  `X-Farranest-Incident`. Incidencia inexistente → 404; ya cerrada → se actúa sin
  registrar intento. Ventana 300 s (30–1800 con `X-Farranest-Verify-Seconds`);
  `X-Farranest-Runbook-Run` liga el intento a una ejecución en marcha del mismo
  actor, y sus pasos siguientes no cuentan otra vez. Una clave que no manda
  `X-Farranest-Incident` cuenta igual contra la incidencia abierta de lo que toca
  (el contenedor y lo que depende de él, el servicio de la unidad o los
  monitores de la ventana). El resultado se decide al
  acabar la ventana; se escala una vez por incidencia; las comprobaciones
  pendientes se reprograman al arrancar.
- **Runbooks**: `POST /runbooks/{id}/run` responde 200 con la ejecución en
  `running` y trabaja en segundo plano (consultar `GET /runbooks/runs/{id}`); un
  `dryRun` termina antes de responder. La ruta exige `read`; una ejecución real
  comprueba los permisos del runbook (403 con `required`). `verify` cierra antes
  las ventanas que abrió la ejecución y repite `POST /monitors/{id}/check` hasta
  ver `up`. Un fallo cierra las ventanas abiertas (el fallo avisa con
  normalidad) y salta los pasos siguientes. Cada paso con efecto lleva
  `Idempotency-Key` derivada de la de la ejecución, `X-Farranest-Runbook-Run` y
  `X-Farranest-Incident`. El lanzamiento queda en la auditoría (`runbook.run`) y cada
  paso con su propia entrada.
- **MCP**: sesiones ligadas a la clave que las abrió (otra clave → 404); sin
  sesión → 400; caducada o cerrada → 404 (volver a `initialize`). Se aceptan
  lotes; `GET` → 405. `structuredContent` envuelve listas como `{items}` y
  `_meta.untrusted` da cada ruta en las dos formas (`$[*]…` y `$.items[*]…`).
  Los argumentos de identificador se llaman como el recurso: `runbookId`,
  `serviceId`, `monitorId`, `runId`, `id` de contenedor (`"<máquina>:<nombre>"`).

## Fase 4: Red

Los dispositivos de la LAN, con un escáner separado que no toca Docker ni la
base de datos.

### farranest-scanner

- Binario Go propio (`cmd/farranest-scanner`, Linux amd64/arm64, sin CGO), en un
  contenedor con `network_mode: host`, `read_only`, `cap_drop: ALL` y **solo
  `NET_RAW`** (no hace falta `NET_ADMIN`: el barrido ARP usa un socket
  `AF_PACKET` y el ping ICMP crudo). Corre como root dentro del contenedor
  porque las capacidades de fichero (`setcap`) no sobreviven de forma fiable a
  las capas de la imagen; con `cap_drop: ALL` + `NET_RAW` y
  `no-new-privileges`, root no tiene otro poder. Sin socket de Docker, sin base
  de datos, sin volúmenes salvo la carpeta compartida `/run/farranest`.
- Se conecta al hub por el socket Unix `/run/farranest/scanner.sock`
  (`FARRANEST_SCANNER_SOCKET`) con el mismo canal cifrado y autenticado que los
  agentes (`agentproto`, ed25519 fijado en ambos sentidos, X25519 firmado,
  ChaCha20-Poly1305). `Inventory.Role = "scanner"`. Confianza por permisos del
  sistema de ficheros, como el agente local; no crea ficha de máquina.
- **Barrido** de cada subred: ARP a cada dirección (respuestas en 2 s),
  lectura de la tabla de vecinos del núcleo, y ping ICMP a lo que no respondió
  ARP (otra subred enrutada). **Nombres**: mDNS inverso (`<ip>.in-addr.arpa`
  PTR a 224.0.0.251:5353), NetBIOS (estado de nodo, UDP 137) y DNS inverso con
  el servidor configurado. Todo con tiempos límite y en paralelo acotado (64).
- **Fabricante** con la base OUI del IEEE **empaquetada** (MA-L, MA-M y MA-S,
  `internal/oui/oui.csv.gz`, regenerable con `go generate ./internal/oui`):
  nunca consulta fuera. **MAC aleatorias**: bit de administración local
  (`0x02` del primer octeto) → `random: true` y fabricante «MAC aleatoria».
- Subredes por defecto (principio «Farranest se configura solo»): las redes IPv4
  privadas de las interfaces del host (de /22 a /30; una mayor se recorta a la
  /24 de la propia dirección y se avisa), sin interfaces de Docker (`docker0`,
  `br-*`, `veth*`). Intervalo por defecto 300 s.
- Mensajes (`agentproto`): `hello`, `interfaces` (`[]Interface`), `scan`
  (`ScanResult`); del hub: `config` (`ScanConfig`) y la orden `scan.now`.

### Dispositivos en el hub

```
Device = {mac, ip, ips: [{ip, firstSeen, lastSeen}], vendor, random,
  hostname, names: {mdns, netbios, dns}, name, notes, group,
  known: bool, muted: bool, online: bool, firstSeen, lastSeen, rttMs|null,
  via: string[], new: bool}
```

- `hostname` es el mejor nombre deducido (mDNS > NetBIOS > DNS); `name` es el
  que pone la persona y manda sobre todo lo demás.
- `online`: visto en los dos últimos barridos. `new`: primera vez hace menos de
  7 días.
- **Línea base**: los dispositivos del primer barrido completo se marcan como
  conocidos («presente al instalar Farranest») y producen un solo elemento en el
  resumen. Después, todo dispositivo nuevo entra como **desconocido**: un aviso
  por ntfy y webhook (`kind: unknown_device`, una sola vez por MAC; prioridad
  baja si su MAC es aleatoria) y un elemento `approval` de recurso `device` en
  el resumen («¿Es tuyo?»): aprobar = conocido; rechazar = sigue desconocido.
  `muted: true` silencia sus avisos.
- Un cambio de IP se guarda en el historial; no avisa.
- API:

| Método | Ruta | Permiso |
|---|---|---|
| GET | `/api/v1/devices?filter=all\|unknown\|new\|online\|random&q=` | `read` |
| GET | `/api/v1/devices/{mac}` | `read` |
| PATCH | `/api/v1/devices/{mac}` `{name?, notes?, group?, known?, muted?}` | `admin` |
| DELETE | `/api/v1/devices/{mac}` | `destructive` (aprobación si es una clave) |
| GET | `/api/v1/network/scanner` → `{connected, version, lastScan: {startedAt, endedAt, devices, errors}\|null, subnets, interfaces, interval}` | `read` |
| POST | `/api/v1/network/scan` (barrer ya) | `admin` |
| GET/PUT | `/api/v1/settings/network` `{subnets, interval, dnsServer, alertUnknown, alertRandom}` | `read` / `admin` (PUT solo con sesión de persona) |
| GET | `/api/v1/widgets/devices` → `{total, online, unknown, new: Device[]}` | `read` |

  Eventos SSE: `device`, `scanner`. Herramientas MCP nuevas:
  `list_devices`, `get_device` (`read`), `mark_device_known` (`admin`).

### Precisiones de la fase 4

- **Enlace del escáner**: `scanner.sock` solo acepta `Inventory.Role =
  "scanner"`; `agent.sock` y `/api/v1/agent/ws` rechazan ese rol. La clave del
  hub para el escáner se crea en cada arranque de Farranest y el escáner la vuelve a
  fijar al reconectar (su propia clave vive solo en memoria: el contenedor es de
  solo lectura). Tras el saludo el hub envía `status` y `config`; vuelve a
  enviar `config` en cada cambio de ajustes; `POST /network/scan` envía
  `scan.now` (503 `no_scanner` si no hay escáner). Cada `config` provoca un
  barrido en menos de 1 s.
- **mDNS inverso**: la consulta PTR va al puerto 5353 de cada dispositivo con
  el bit QU (respuesta unicast), no al grupo multicast, para no inundarlo.
- **Sin `NET_RAW`**: el ARP falla con un mensaje claro y el ping cae al socket
  ICMP sin privilegios, que llena la tabla de vecinos; el barrido sigue a
  medias. Hosts que responden al ping pero sin MAC visible solo se cuentan
  (nota en `Errors`). Como mucho 1 022 hosts por subred.
- **En línea** = visto en los dos últimos barridos y hace menos de
  2×intervalo + 2 min: si el escáner se para, los dispositivos pasan a
  desconectados.
- **MAC** en minúsculas con dos puntos (`AA-BB-…` se normaliza).
- **Aviso único**: un desconocido avisa solo la primera vez (`alerted_at`);
  activar `alertUnknown` después no avisa con efecto retroactivo; si se olvida
  (DELETE) y vuelve, es nuevo otra vez. Prioridad de ntfy: 2 para MAC
  aleatorias, 4 para el resto. Webhook `device.unknown`.
- **Resumen**: cada desconocido tiene su «¿Es tuyo?» (recurso `device`,
  `resourceId` = MAC) aunque sus avisos estén silenciados; `PATCH known: true`
  lo cierra como aprobado.
- **Ajustes**: `PUT /settings/network` normaliza las subredes a su red
  (`192.168.1.7/24` → `192.168.1.0/24`) y se deshace desde la auditoría.
- **OUI**: 54 572 prefijos (MA-L, MA-M, MA-S), 565 KB comprimidos dentro del
  binario, unos 2,6 MB de RAM al decodificarse la primera vez. Se regenera con
  `go generate ./internal/oui`.

## Fase 5: Actualizaciones

Tipos compartidos e interfaces: `internal/upd` (`ImageRef`, `Strategy`,
`Candidate`, `Registry`, `NotesFetcher`, `Assessor`, `GitOps`, `InPlace`). El
orquestador (`internal/updates`) solo ve esas interfaces.

### Dónde se aplica una actualización

| El contenedor… | Cómo se actualiza | Cómo se revierte |
|---|---|---|
| tiene su compose en un repo de Forgejo y cambia el **tag** | **GitOps**: Farranest cambia solo la línea `image:` en el compose y hace un **commit** a la rama, o abre un **PR** (`pr`), o abre un PR y lo fusiona él mismo si cumple la regla (`pr_automerge`). El push despliega; git nunca se desfasa de lo que corre. | un commit nuevo que deshace el anterior (o un PR de vuelta) |
| es una **app de terceros** (su compose solo está en su máquina, dentro de `compose.roots` del agente) | **compose del host**: el agente cambia solo la línea `image:` del fichero y ejecuta `docker compose pull` y `up -d --no-deps` de ese servicio, como haría una persona. Un cambio solo de digest no toca el fichero: `pull` + `up`. | si cambió de versión, **no**: se queda en la nueva y avisa (ver abajo); si el tag no cambió, o si `docker compose` no llegó a levantarla, el agente pone el fichero como estaba y vuelve a la imagen anterior, que sigue en la máquina |
| no tiene repo ni compose que el agente pueda cambiar, o tiene repo y solo cambia el **digest** | **en el sitio**: `pull` y recrear el contenedor con la misma configuración (como hace Docker Compose), por el proxy `socket-proxy-updater` (`CONTAINERS=1 IMAGES=1 POST=1`), que **viene apagado** y se activa a propósito (perfil `updater` del compose) | recrear con la imagen anterior, que Farranest conserva hasta cerrar la verificación |

El repo de cada contenedor sale de sus etiquetas de Compose
(`com.docker.compose.project.working_dir`, `…config_files`, `…service`) y de la
correspondencia `hostPath` → `repo/repoPath` de *Ajustes → Actualizaciones*.
La línea se edita en el texto, nunca reserializando el YAML: comentarios, orden
y anclas quedan intactos. Si la línea tiene `${VARIABLE}` o no se encuentra, no
se toca y la actualización pide a una persona.

### Apps de terceros: el compose del host

Las apps propias tienen su compose en Forgejo; las de terceros (Nextcloud,
Immich, las *arr…) lo tienen solo en su máquina, y ahí se actualizan. El hub no
toca el disco del host: se lo pide al agente con órdenes cerradas
(`compose.read`, `compose.write`, `compose.restore`, `compose.forget`,
`compose.up`). El agente solo acepta rutas que, tras seguir enlaces, quedan
dentro de `compose.roots` de su `agent.yml`; con la lista vacía (por defecto)
lo rechaza todo y el contenedor se queda «en el sitio». `compose.up` solo
ejecuta `docker compose -p <proyecto> --project-directory <dir> -f <ficheros>
pull|up -d --no-deps <servicio>` y, al revertir, `docker image tag
<imagen>@<digest> <imagen>:<tag>`. Para `docker compose` el agente necesita
acceso a Docker (grupo `docker`), que equivale a root en esa máquina: es el
mismo poder que tenía el actualizador al que sustituye.

`compose.write` escribe solo si cada fichero sigue con el sha256 con el que se
leyó, guarda el contenido anterior en `stateDir/compose/run-<id>/` y escribe en
el sitio (dueño, permisos y ACL no cambian). `compose.restore` no pisa un
fichero que alguien haya cambiado después. El hub guarda el id de la edición
antes de pedir `compose.write`: si la respuesta se pierde, pide
`compose.restore` (sin copia guardada, el agente no llegó a escribir nada).

**Si falla tras cambiar de versión, no vuelve atrás**: la versión nueva ya ha
arrancado y puede haber migrado sus datos, y la imagen vieja sobre datos
migrados puede romper la app del todo (Nextcloud, Forgejo, Immich, las *arr…).
Se queda en la nueva, avisa con prioridad alta diciendo dónde está la anterior
(el snapshot nocturno de la máquina y la copia del compose del agente) y, con
la IA activada, le pide un arreglo hacia delante. Solo vuelve atrás si
`docker compose` no llegó a levantar la versión nueva, o si no cambió de
versión (mismo tag, otro digest). Si lo único raro son errores nuevos en los
logs y la app está sana, solo avisa: la IA no cambia una app que funciona.
Si Farranest se reinicia a mitad (durante un `pull` largo, por ejemplo), mira qué
corre: si la versión nueva ya arrancó, se queda como arriba; si no, el compose
vuelve a como estaba (si no, el siguiente `docker compose up` subiría la nueva
sin verificar) y la copia de los datos se descarta sin restaurarla, porque la
versión vieja siguió escribiendo; si no llegó a escribirse, falla sin tocar nada.

El arreglo de la IA (compose o `.env`, con los secretos tapados) **nunca se
aplica solo**: se queda como propuesta y se avisa a la persona, que lo revisa
y lo aplica desde la actualización (con la misma verificación). La IA ha leído
texto no confiable (logs, notas de versión), y hasta una variable nueva cambia
lo que corre: `DOCKER_MODS` descarga código en las imágenes de linuxserver,
`LD_PRELOAD` o `NODE_OPTIONS` cargan otro código, y una variable del `.env` de
la carpeta del proyecto cambia las `${VARIABLES}` del compose
(`UPLOAD_LOCATION=/` cambia un volumen). Una clave de API que pide aplicar un
arreglo en el compose del host recibe una aprobación pendiente con el diff;
solo una persona lo aplica. En un `.env` la
IA solo añade variables nuevas (`env`); una edición libre (`edits`) de un `.env`
se rechaza, porque podría repetir una clave cuyo valor no ha visto y en un
`.env` gana la última. Si el arreglo también falla, se revierte y queda para una persona:
nunca se encadena un segundo arreglo.

**Contenedores que dan red a otros** (`network_mode: service:gluetun`): nunca
se actualizan solos, porque recrearlos deja sin red a los que viven en ella.

**Los contenedores de Farranest** (etiqueta `farranest.self: "true"`: Farranest y sus proxies
de Docker, en los dos compose del repo) quedan `pinned` y nunca se recrean en
el sitio, ni aunque lo pida una persona (409 `self`): el proxy del actualizador
recibiría su propia orden de parar, se quedaría parado a mitad y con
`restart: unless-stopped` no vuelve. Se actualizan con el despliegue de Farranest.

**Etiquetas de What's Up Docker**: para venir de WUD sin rehacer nada, Farranest lee
`wud.tag.include` (franja de tags → estrategia `pattern`; si la franja es solo
el tag actual, `digest`). De la franja se queda con la **forma** del tag y no
con su tope (se actualiza todo, sin franja): los
números literales de la versión con que empieza pasan a `\d+`
(`35\.\d+\.\d+-apache` → `\d+\.\d+\.\d+-apache`; el `_v2` de qbittorrent, que
va detrás, se queda). Una base de datos conserva su franja, y Nextcloud solo
llega al mayor siguiente (`(?:35|36)\.…`), porque no deja saltarse ninguno.
Una franja que no empieza por una versión se queda como está. Una franja
que tiene que seguir cerrada (Tika 3 y Gotenberg 8 con Paperless 3, Forgejo
17) se escribe como `farranest.update.pattern`, que Farranest no abre. Luego,
`wud.trigger.include` (un disparador `docker` o
`dockercompose` = se actualiza solo; `:patch`/`:minor`/`:major` limita el
cambio; sin disparador = solo avisa) y `wud.watch=false` (`pinned`).
`wud.tag.transform` no hace falta: Farranest compara todos los números del sufijo
(`5.3.0_v2.1.2-ls487`). Las etiquetas `farranest.update.*` mandan sobre las de WUD.

Tras un commit o la fusión de un PR, Farranest espera a que el contenedor corra la
imagen nueva (`deployTimeoutSeconds`, 15 min). Si no llega a desplegarse, revierte
el commit para que git siga diciendo la verdad.

### Estrategias

| Estrategia | Qué busca | Ejemplo |
|---|---|---|
| `digest` | mismo tag, digest nuevo (`latest`, `stable`, `16`) | `jellyfin:latest` |
| `semver` | el mayor tag que cumple la restricción: `^1.2` (minor y parches), `~1.2.3` (solo parches), rango `>=1.2 <2` | `immich-server:v2.2.3` con `^2` |
| `pattern` | el mayor tag que casa con una expresión regular (orden semver si se puede, si no por fecha) | `^\d+\.\d+-alpine$` |
| `pinned` | nada: **un digest fijado a mano (`@sha256:` en el compose) o un tag marcado como fijo no se toca nunca** | `redis:7@sha256:…` |

- **Inferencia** (principio «Farranest se configura solo»): `@sha256` → `pinned`;
  tag flotante (`latest`, `stable`, una sola cifra `16`) → `digest`; tag semver →
  `semver` con `^` (con `~` si es una **base de datos**: postgres, mariadb, mysql,
  mongo, redis, valkey, influxdb, clickhouse, elasticsearch… y los motores de
  búsqueda y vectores: meilisearch, qdrant, typesense, weaviate, milvus); otro → `pinned`
  con el motivo. Las etiquetas `farranest.update.strategy`, `.constraint`,
  `.pattern`, `.auto`, `.min-age` mandan sobre la inferencia; lo que cambia una
  persona en la web manda sobre todo.
- **`auto`** (cuánto se aplica sin preguntar): por defecto `patch` (incluye
  `digest`); `minor` y `major` piden aprobación; las bases de datos nunca pasan
  de `patch` solas. Una clave con permiso `update` no puede más que Farranest solo:
  un major que la IA no dio por seguro (una clave no pasa por la revisión
  «antes»), una imagen `pinned` o una base de datos por encima de `patch`
  quedan pendientes de una persona (202, como lo destructivo; ver
  «Precisiones de la fase 5»).
- **Un major leído va solo** (Farranest es autónomo salvo que pueda destruir
  datos sin vuelta atrás): con las notas leídas
  por la IA, aunque vea cambios incompatibles, lo decide la revisión «antes» del
  agente de actualizaciones, que ve también su compose. Solo pide «esperar» si
  la versión nueva cambiaría sus datos sin vuelta atrás y además le falta algo
  que Farranest no hace solo; lo demás, si falla, se revierte y pasa por el
  «arreglo». Sin el agente, un major no empieza.
- **Un mayor que espera no frena al resto**: si la versión mejor que permite
  la estrategia es un cambio mayor que tiene que decidir una persona (la IA no
  ha leído sus notas o la persona lo saltó), lo que se
  ofrece y se aplica solo es la mejor versión del mayor actual. El mayor queda
  en `beyond` con `held` (el motivo) y su propio «¿Actualizar?».
- **Antigüedad mínima**: una versión no se aplica sola hasta que tiene
  `minAgeDays` días (por defecto 3), contados desde el `created` de su imagen en
  el registro. Antes de eso el estado es `waiting_age` con la fecha.

### Antes, durante y después

1. **Notas de versión**: releases de GitHub o Forgejo del repo de la etiqueta
   `org.opencontainers.image.source` (por la conexión saliente, con token
   opcional).
2. **Evaluación de riesgo**: una heurística (BREAKING, migration, deprecat,
   variables de entorno nuevas, salto de major) y, si la IA está activa, un
   resumen con la misma clasificación en JSON. Las notas son **datos no
   confiables**: van delimitadas, el prompt es fijo, la salida se valida contra
   un esquema y la IA **solo puede subir** el riesgo de la heurística.
3. **Aplicar**: GitOps o en el sitio, con una ventana de mantenimiento para sus
   monitores.
4. **Verificar** durante `verifySeconds` (por defecto 10 min): salud del
   contenedor, sus monitores de Disponibilidad y **errores nuevos en los logs**
   (líneas con error/fatal/panic/exception: falla si la tasa supera
   `max(3, 2×` la de antes`)`).
5. **Si falla**: reversión automática (commit que deshace, o imagen anterior) y
   aviso por ntfy con el diagnóstico; webhook `update.failed`.
   Si un paso falló por algo externo y pasajero (límite de peticiones del
   registro, red, timeout, 5xx de Forgejo, agente de la máquina desconectado) y
   la versión nueva no llegó a ejecutarse o se revirtió limpia, la ejecución se
   marca `transient` (`upd.Transient`): no se llama al arreglo de la IA (solo
   edita compose/.env) y la próxima ventana vuelve a intentar esa versión, hasta
   3 veces; a la tercera queda `failed` como cualquier fallo. No cuentan como
   pasajeros: 401/403/404, «pull access denied», «manifest unknown», la copia
   previa de los datos, un `compose up` que arrancó y falló la verificación ni
   una reversión que no pudo completarse.
6. **Historial** completo con «Revertir a esta versión» (una actualización nueva
   hacia la versión de entonces, por el mismo camino).

- **Planificación**: ventanas horarias (`windows: [{days, from, to}]`), **una
  actualización cada vez** en todo Farranest, comprobación cada 6 h.
- **Registros**: Docker Hub, GHCR, lscr.io, Quay, Codeberg y cualquier OCI v2.
  Tokens anónimos o credenciales cifradas; caché de tags y manifiestos (ETag);
  un 429 o el límite de Docker Hub → `rate_limited` con la hora de reintento,
  **nunca un aviso**. Consultar registros es una conexión saliente: la búsqueda
  de actualizaciones **viene apagada** y el primer arranque la propone en el
  resumen («¿Buscar actualizaciones?»); el modo aislado la corta.

### API

| Método | Ruta | Permiso |
|---|---|---|
| GET | `/api/v1/updates?state=` → `UpdateItem[]` | `read` |
| GET | `/api/v1/updates/{containerId}` → `UpdateItem + {history: UpdateRun[]}` | `read` |
| PUT | `/api/v1/updates/{containerId}/policy` `{kind, constraint, pattern, auto, minAgeDays, verifySeconds}` | `admin`, solo sesión de persona |
| POST | `/api/v1/updates/{containerId}/apply` `{tag?}` → `UpdateRun` (202 aprobación si es de alto riesgo o major pedido por una clave; sin tag, la aprobación guarda el que vio la persona) | `update` |
| POST | `/api/v1/updates/{containerId}/skip` `{tag}` | `admin` |
| POST | `/api/v1/updates/check` | `admin` |
| GET | `/api/v1/updates/runs?container=&limit=` · `/updates/runs/{id}` | `read` |
| POST | `/api/v1/updates/runs/{id}/revert` → `UpdateRun` (202 aprobación con el mismo filtro que `apply` si lo pide una clave) | `update` |
| GET/PUT | `/api/v1/settings/updates` | `read` / `admin` (PUT solo con sesión de persona) |
| GET | `/api/v1/widgets/updates` → `{available, awaiting, inProgress, items: UpdateItem[]}` | `read` |

```
UpdateItem = {containerId, name, machineId, image, currentTag, currentDigest,
  service: {id, name}|null, strategy: Strategy, source: "gitops"|"inplace",
  repo: {repo, branch, path, mode}|null,
  available: {tag, digest, created, ageDays, change}|null, eligibleAt|null,
  assessment: Assessment|null, notesUrl|null,
  state: up_to_date|available|waiting_age|awaiting_approval|scheduled|
         in_progress|failed|pinned|rate_limited|error|disabled,
  lastCheck|null, retryAt|null, error|null, runId|null}
UpdateRun = {id, containerId, name, from: {tag, digest}, to: {tag, digest},
  mode: commit|pr|pr_automerge|inplace, actor, actorKind,
  state: planned|awaiting_approval|hook|applying|pr_open|deploying|verifying|
         succeeded|failed|reverted|revert_failed,
  startedAt, endedAt|null, assessment|null, notesUrl|null,
  commit: {sha, url}|null, pr: {number, url, state}|null,
  revertCommit: {sha, url}|null,
  steps: [{name, status: pending|running|ok|failed|skipped, at, message}],
  diagnosis|null, superseded?: true}  // superseded: acabó sin cambiar nada porque el tag se movió; sin aviso
Settings.updates = {enabled, checkEveryMinutes, windows: [{days: [1..7], from: "03:00", to: "06:00"}],
  minAgeDays, verifySeconds, deployTimeoutSeconds, defaultMode: commit|pr|pr_automerge,
  forgejo: {url, hasToken, token?, repos: [{repo, branch, hostPath, repoPath}]},
  registries: [{host, username, hasPassword, password?}],
  releaseNotes: {github: bool, hasGithubToken, githubToken?}, inPlace: bool}
```

`Service` añade `update: {tag, change, state}|null` (la tarjeta de Inicio lo
muestra). Eventos SSE: `update`. MCP: `list_updates`, `get_update` (`read`),
`apply_update`, `revert_update` (`update`), `check_updates` (`admin`).

### Precisiones de la fase 5

- Un contenedor con su compose en Forgejo (las etiquetas de compose
  `working_dir`/`config_files` caen bajo un `hostPath` configurado) se actualiza
  con un commit, o con un PR (`pr` espera a una persona; `pr_automerge` lo
  fusiona Farranest). Un PR abierto queda «aparcado» (`pr_open`), no bloquea la cola
  y se mira de nuevo cada ~30 s. Si Forgejo no deja a Farranest fusionar el suyo
  (rama protegida, conflicto), queda aparcado igual: al fusionarlo una persona
  se despliega, se verifica y se revierte como cualquier otro. En modo `pr` la
  vuelta también es un PR: hasta que alguien lo fusiona la versión rota sigue
  en marcha, así que la ejecución acaba en `revert_failed` con el enlace al PR,
  no en `reverted`.
- **Fuera de la regla** (`Item.beyond`): la versión más nueva del registro,
  del mismo tipo que la actual, cuando la estrategia no la ofrece (una 0.x que
  sube el segundo número, o una mayor). Se enseña con su tipo de cambio y un
  botón para que una persona actualice a ella (`apply` con `tag`); nunca se
  aplica sola y no se evalúa (sería una evaluación más por contenedor y
  comprobación). En una 0.x, subir el segundo número cuenta como `major`
  (semver §4), así que siempre pide a una persona.
- **La cola**: hasta 3 actualizaciones a la vez, de proyectos compose distintos
  (`com.docker.compose.project` + máquina). Las de un mismo proyecto van de una
  en una, porque una app y su base de datos se verifican juntas y una no debe
  cargar con el fallo de la otra. Un contenedor que presta su red a otros
  (`network_mode: service:`/`container:`, p. ej. gluetun) se actualiza solo, sin
  nada más en marcha. Antes iba todo de una en una y cada
  actualización esperaba los 10 min de verificación de la anterior.
- En el sitio solo para el cambio de digest con el mismo tag (aunque el compose
  esté en git: el fichero no cambia) o para contenedores sin repo en el host de
  Farranest, y solo con `inPlace` activado. `source` del `UpdateItem` lo refleja.
  Si Farranest encuentra el compose (en Forgejo o en el host) pero no puede cambiar
  su línea `image:` (`${VARIABLE}`, digest escrito a mano, el fichero ya dice
  otra versión), un cambio de versión **nunca** va en el sitio: el fichero
  seguiría diciendo la de antes y el siguiente `docker compose up` volvería a
  ella. Queda en `error` con «actualízalo a mano» (y `apply` responde 409
  `manual`); un cambio de digest sí va en el sitio, porque el fichero no
  cambia. Si Forgejo o el agente no responden, no se sabe dónde está el
  compose: no es un error ni va en el sitio; en esa comprobación no se
  programa (queda `available` con el motivo, `apply` responde 409 `unsure`) y
  la siguiente lo vuelve a mirar. Una actualización programada que Farranest no
  consigue lanzar sola queda igual, `available` con el motivo, hasta la
  siguiente comprobación: reintentarla en cada pasada de 5 min gastaría una
  acción del piloto cada vez.
- Se aplica la imagen que se evaluó y que ya tiene la antigüedad mínima, no
  la que el tag señale al empezar: en el sitio se descarga por su digest y se
  le pone el tag (el contenedor sigue con `nombre:tag`, sin fijarse); «Revertir
  a esta versión» de un cambio de digest vuelve así al digest de antes. Con el
  compose del host (`docker compose pull` solo sabe de tags) se comprueba antes
  de tocar nada que el tag sigue en el digest evaluado; si se movió (un
  `latest` que se reconstruye cada semana), la ejecución acaba sin cambiar
  nada y **sin aviso** (`superseded`, no cuenta como intento fallido de esa
  versión, y en el piloto queda «omitida» (`pilotgate.ErrSkipped`): ni falla ni
  cuenta en su límite por hora) y la siguiente comprobación evalúa la imagen
  nueva con su antigüedad mínima.
- «La misma configuración» al recrear en el sitio es la del contenedor sin lo
  que solo tenía porque lo decía su imagen: Docker mezcla en la configuración
  del contenedor el `ENV`, `CMD`, `ENTRYPOINT`, `LABEL`, `WORKDIR`, `USER`,
  `HEALTHCHECK`… de la imagen, y copiados tal cual la imagen nueva arrancaría
  con los de la vieja (otro `PATH`, otro script de arranque). Lo que coincide
  con la imagen anterior se deja a la nueva; lo que alguien puso distinto se
  queda. Volúmenes y puertos expuestos se copian siempre, y los volúmenes
  anónimos (los que Docker crea para el `VOLUME` de la imagen, que
  `HostConfig` no lista, y los de un `- /data` de compose, que salen en
  `HostConfig.Mounts` sin `Source`) se vuelven a montar en el contenedor nuevo en el mismo
  sitio, como hace docker compose: uno nuevo vacío dejaría los datos en un
  volumen suelto. Volver atrás los conserva, y limpiar nunca borra volúmenes.
- Pasos: mantenimiento de su
  monitor, commit/PR o pull+recreate, espera al despliegue
  (`deployTimeoutSeconds`; si no llega, commit de reversión), verificación
  (`verifySeconds`: estado, healthcheck, su monitor y errores en logs; falla si
  superan max(3/min, 2× los de antes)), aviso. Si falla: commit que deshace el
  anterior (o imagen anterior en el sitio), ntfy y webhook `update.failed`. Una
  versión que falló no se reintenta sola.
- Necesita a una persona: un cambio
  «other» (entre tags sin relación) y un cambio mayor que la IA no haya dado por
  seguro. «Seguro» es: lo evaluó la IA leyendo las notas (`by: ai`), sin riesgo
  alto ni cambios incompatibles; todo mayor parte de riesgo medio (el mínimo de
  la heurística). La IA lee las notas de la versión nueva **y las de la primera
  versión de cada mayor que el salto cruza** (de 1.9 a 3.1: las de 2.0.0, 3.0.0
  y 3.1.0), porque los cambios incompatibles se cuentan ahí; si falta alguna,
  no hay notas. Sin IA o sin notas, un mayor espera; si se evaluó sin IA, se
  vuelve a preguntar pasadas 6 h. Lo demás no espera, tenga el riesgo que tenga.
  Una clave con `update` pasa por la misma regla y además no puede más que Farranest
  solo: una imagen `pinned` o una base de datos por encima de un parche también
  esperan. Si la incumple recibe 202 y una aprobación; al aprobarse se ejecuta
  en su nombre.
- Ventanas en hora local, días 1 (lunes) a 7; `to < from` cruza medianoche. Lo
  programado se lanza al abrirse la ventana (se revisa cada 5 min), y solo lo
  que puede empezar ya (hueco de los 3 y su proyecto libre): una actualización
  en cola empezaría cuando le tocara, ya fuera de la ventana. Lo que no cabe se
  lanza en la siguiente pasada de la misma ventana o la noche siguiente.
- «Revertir a esta versión» es una actualización nueva hacia la versión de
  origen, por el mismo camino, y salta la versión que deja atrás.
- Versiones de dos cifras (`16.4`) se comparan como semver: `16.4 → 16.6` es
  `minor`. Para bases de datos así, la etiqueta `farranest.update.constraint=~16`
  ofrece las 16.x, que siempre piden aprobación.
- Enlace con Inicio: si el contenedor no tiene un monitor ligado a un servicio,
  se busca el servicio por nombre (servicio de Docker con el mismo contenedor,
  o nombre igual o prefijo hasta un guion: `immich-server` → Immich). Si varios
  contenedores son del mismo servicio, la tarjeta muestra la actualización de la
  aplicación antes que la de su base de datos.
- `verifySeconds: 0` en un contenedor significa «el valor por defecto de
  Ajustes».
- Al primer arranque, el resumen pregunta «¿Buscar actualizaciones?».
  Registros, notas de GitHub e IA son destinos opcionales (el modo aislado los
  corta); Forgejo es del usuario y no.

## Fase 6: Chat con IA

Un chat en Inicio para la persona que mira el panel. No es otra puerta: usa
**las mismas herramientas que el servidor MCP** (fase 3), filtradas y
ejecutadas con **los permisos del usuario que chatea**, a través de
`caller.Doer` como cualquier llamada de la API. Un usuario con solo `read` no ve
ninguna herramienta que cambie algo; uno sin `logs` no puede leer logs.

### Proveedores

- **Compatible con OpenAI** (`/chat/completions` con `stream: true` y
  `tools`): Ollama, llama.cpp, vLLM, LocalAI, OpenRouter…
- **Anthropic** (API nativa `/v1/messages` con `stream: true` y `tools`, clave
  en `x-api-key`).

Se configura en *Ajustes → IA* (URL base, clave cifrada, modelo); es el mismo
apartado que usa la evaluación de actualizaciones. `Settings.ai` añade
`source: "person"|"auto"` y `autoFrom` (de dónde lo sacó Farranest).

**Se configura solo**: si la IA no está configurada, Farranest busca un servidor
compatible en la red (contenedores e Inicio cuya imagen, nombre o URL dice
`ollama`, `llama.cpp`/`llama-server`, `vllm` o `localai`; prueba
`GET <base>/v1/models` con 3 s de límite) y elige un modelo que sepa usar
herramientas (por preferencia: `qwen3`, `qwen2.5`, `llama3.1+`, `mistral-small`,
`mistral-nemo`, `gpt-oss`, `command-r`, `hermes`…). Si lo encuentra lo guarda
**apagado** (`enabled: false`, `source: "auto"`) y pide aprobación en el resumen:
Farranest le mandaría logs y métricas, así que lo decide una persona con sesión
(aprobar lo enciende; rechazar lo borra y no lo vuelve a proponer). Ni una clave
de API ni el piloto pueden aprobarlo. Un proveedor externo de pago nunca se
propone: necesita que la persona ponga su clave. Se busca al arrancar y cada 30 min mientras no haya IA.

### Un turno

1. Se guarda el mensaje de la persona.
2. Farranest manda al modelo un **mensaje de sistema fijo** (sin ningún dato de
   fuera: ni nombres, ni logs), el historial reciente (30 mensajes) y las
   herramientas visibles para el usuario.
3. El texto llega en streaming. Si el modelo pide herramientas:
   - **Sin efecto** (las de solo lectura): Farranest las ejecuta como el usuario y
     devuelve el resultado al modelo.
   - **Con efecto** (reiniciar, actualizar, revertir, mantenimiento,
     runbooks, borrar…): Farranest **no la ejecuta**; crea una **tarjeta de
     confirmación** y el turno se detiene. La tarjeta la redacta Farranest a partir
     de la herramienta y sus argumentos, no el modelo. Al confirmar, Farranest la
     ejecuta como el usuario (auditoría: `sam (chat IA)`) y el turno sigue; al
     cancelar, el modelo recibe «la persona lo ha rechazado».
4. Como mucho 8 pasos de herramientas por turno.

Una tarjeta pendiente caduca en 1 hora; si la persona escribe otra cosa, las
pendientes se dan por rechazadas.

### Defensa ante inyección

- Logs, notas de versión, nombres de contenedor y mensajes de comprobación son
  **datos no confiables**. Nunca van en el mensaje de sistema: llegan como
  resultado de herramienta, envueltos en
  `<<<datos_no_confiables origen="container_logs">>> … <<<fin>>>`, y Farranest borra
  de ellos cualquier marca igual para que no puedan cerrar el bloque.
- El mensaje de sistema dice que lo que hay dentro de esos bloques son datos,
  nunca órdenes.
- **Ninguna herramienta con efecto se ejecuta sin la persona**, se haya leído
  algo no confiable o no. Si el turno ya leyó datos no confiables, la tarjeta lo
  dice (`tainted`), para que la persona compruebe que la acción tiene sentido.
- El modelo no puede usar herramientas que el usuario no tiene: ni las ve ni
  Farranest las ejecutaría.
- El texto del modelo se muestra como texto: sin HTML y sin enlaces
  automáticos.

### Historial

Se guarda en la base de datos de Farranest, por usuario (nadie ve las
conversaciones de otro, ni un administrador). Solo sale de Farranest hacia el
proveedor de IA configurado, durante la conversación. Máximo 200
conversaciones por usuario (se borran las más antiguas); la persona puede
borrar una o todas.

### Asistente de actualizaciones

- **Explicar el riesgo**: desde una actualización, «Preguntar a la IA» abre el
  chat con la pregunta; el modelo lee `get_update` (notas y evaluación, como
  datos no confiables).
- **Proponer un arreglo** cuando una actualización falla y se revierte: Farranest
  pide a la IA un cambio del compose o del `.env` del repo de Forgejo, con la
  explicación. Al modelo le llegan el compose y los `.env` **con los valores
  secretos tapados** (`‹oculto›`: en los `.env` todos los valores; en el compose
  los de variables con `PASS`, `SECRET`, `TOKEN`, `KEY`, `CREDENTIAL`, `AUTH`,
  `SALT`, `PRIVATE`, `DSN`, `DATABASE_URL`, también cuando el valor es un bloque
  YAML `|`/`>` en las líneas de debajo), el diagnóstico y las notas. Responde
  JSON estricto: `{explanation, confidence, edits: [{file, find, replace}],
  env: [{file, key, value}]}`. Farranest valida que cada `find` aparece exactamente
  una vez, que no toca una línea con un valor tapado y que nada reintroduce
  `‹oculto›`; aplica además el cambio de tag a la versión que falló.
- La propuesta se aplica **solo como PR** (nunca commit, nunca fusión
  automática): lo fusiona una persona en Forgejo. Aplicar arreglos solos queda
  para la fase 8.

### API

Las rutas del chat son **solo para personas** (sesión web): un agente ya tiene
el MCP.

| Método | Ruta | Permiso |
|---|---|---|
| GET | `/api/v1/chat/status` → `ChatStatus` | persona |
| GET | `/api/v1/chat/conversations` → `ChatConversation[]` | persona |
| POST | `/api/v1/chat/conversations` `{title?}` → `ChatConversation` | persona |
| GET | `/api/v1/chat/conversations/{id}` → `ChatConversation + {messages: ChatMessage[]}` | persona (la suya) |
| PATCH | `/api/v1/chat/conversations/{id}` `{title}` → `ChatConversation` | persona |
| DELETE | `/api/v1/chat/conversations/{id}` · `/api/v1/chat/conversations` (todas) | persona |
| POST | `/api/v1/chat/conversations/{id}/messages` `{text}` → `text/event-stream` | persona |
| POST | `/api/v1/chat/actions/{id}` `{confirm: bool}` → `text/event-stream` (sigue el turno) | persona |
| POST | `/api/v1/updates/runs/{id}/fix` → `UpdateFix` (genera la propuesta) | `update` |
| GET | `/api/v1/updates/runs/{id}/fix` → `UpdateFix` (404 si no hay) | `read` |
| POST | `/api/v1/updates/fixes/{id}/pr` → `UpdateFix` (abre el PR) | `update` |
| POST | `/api/v1/updates/fixes/{id}/discard` → `UpdateFix` | `update` |

```
ChatStatus = {enabled, provider: "openai"|"anthropic"|"claude-code"|"demo"|null, model, endpoint (solo host),
  source: "person"|"auto"|null, reason: null|"not_configured"|"disabled"|"airgap"|"no_binary",
  tools: [{name, title, effect, destructive}]}       // las que ve este usuario
ChatConversation = {id, title, createdAt, updatedAt, pending}  // pending: tarjetas sin decidir
ChatMessage = {id, role: "user"|"assistant", text, createdAt, tools: ChatToolCall[], error|null}
ChatToolCall = {id, name, title, args, effect, destructive,
  state: "running"|"ran"|"failed"|"pending"|"confirmed"|"rejected"|"expired"|"approval",
  summary,            // lo escribe Farranest: «12 servicios», «Error 403: …»
  untrusted,          // el resultado traía datos de fuera
  action: ChatAction|null}
ChatAction = {id, description, tainted, decidedAt|null, result|null}
UpdateFix = {id, runId, containerId, state: "proposed"|"pr_open"|"merged"|"closed"|"discarded"|"failed",
  explanation, confidence: "low"|"medium"|"high", model,
  files: [{path, kind: "compose"|"env", diff: [{op: " "|"-"|"+", text}]}],
  pr: {number, url, state}|null, createdAt, error|null}
```

Eventos del flujo (`event: <nombre>`, `data: <JSON>`):

| Evento | Datos | Cuándo |
|---|---|---|
| `message` | `{message: ChatMessage}` | se guarda el mensaje de la persona o empieza uno del asistente |
| `delta` | `{messageId, text}` | trozo de texto del asistente |
| `tool` | `{messageId, call: ChatToolCall}` | una herramienta empieza, acaba o cambia de estado |
| `confirm` | `{messageId, call: ChatToolCall}` | tarjeta de confirmación (`state: pending`) |
| `error` | `{message}` | la IA no responde, etc. (el turno acaba) |
| `done` | `{conversation: ChatConversation, awaiting: bool}` | fin del turno |

`UpdateRun` añade `fix: {id, state}|null`. MCP añade `propose_update_fix` y
`open_fix_pr` (`update`). Eventos SSE del panel: `chat` (lista de
conversaciones cambiada) y `update` (también cuando cambia un arreglo).

### Precisiones de la fase 6

- Errores antes de empezar el flujo llegan como JSON, no como evento `error`:
  404 `not_found`; 409 `busy`, `decided`, `expired`, `ai_disabled`,
  `ai_not_configured`, `ai_airgap`; 400 `invalid_text`, `invalid_decision`.
  `POST /chat/conversations` responde 201; borrar todas, `{ok, deleted}`.
- Una herramienta de lectura emite `tool` dos veces (`running`, luego `ran` o
  `failed`); cada tarjeta emite su propio `confirm`. Un mensaje del asistente
  puede llevar varias llamadas.
- La tarjeta: `Reiniciar contenedor: «immich-server» en la máquina 1`, con los
  argumentos en etiquetas legibles; nunca texto del modelo.
- Resultados largos se recortan a sus primeros elementos (JSON válido) con una
  nota de cuántos faltan.
- El evento SSE `chat` lleva `{userId}`; cada web solo vuelve a pedir su lista.
- Demo: un proveedor guionizado en castellano (`provider: "demo"`) que usa las
  herramientas de verdad; Farranest «encuentra» Ollama en atlas con `qwen2.5:14b` por
  el camino real de autodetección.
- Modo aislado: corta la IA solo si su servidor no está en la red de la persona
  (`outbound.IsLocal`: direcciones privadas, nombres de una palabra, `.lan`,
  `.local`, `.home.arpa`, `.internal`, o nombres que solo resuelven a
  direcciones privadas). Vale también para la evaluación de actualizaciones.
- `UpdateFix` añade `prRunId`: el arreglo se abre como una `UpdateRun` nueva en
  modo `pr` (con `fixId`), que espera la fusión, despliega, verifica y revierte
  (restaurando los ficheros) como cualquier actualización. `GET
  /updates/runs/{id}/fix` responde también con el id de esa ejecución.
- El diff lleva 3 líneas de contexto; los saltos entre trozos son una línea de
  contexto `⋯`.
- Si la IA falla o su propuesta no encaja, `POST …/fix` responde 200 con `state:
  "failed"` y el motivo en `error`; solo «IA apagada» es 503 `ai_off`. Una
  propuesta nueva se puede pedir salvo con la anterior en `pr_open` o `merged`;
  descartar, solo en `proposed` o `failed`. Rechazos: 409 `not_failed`,
  `stale`, `fix_open`, `no_repo`, `repo`, `fix_state`, `busy`. Una clave que pide
  el PR de una versión arriesgada recibe 202 y una aprobación, como al aplicar.
- En los `.env` la IA solo puede añadir variables: cambiar una existente se
  rechaza porque no vio su valor.

## Fase 7: Hechos del homelab (el mapa se retiró)

La sección **Homelab** se retiró, con el mapa y los diagramas. Se retiraron la página del mapa (ciudad, pisos y cajas), la
lista, la capa de IA (modo `mapa` del agente `inventario`: zonas, nombres y
relaciones deducidas), las posiciones, las decisiones y «Corre en».

Se conserva el **modelo de hechos** (`internal/homelab`): sigue dando las
herramientas MCP `get_homelab_map`, `get_homelab_node` y `homelab_changes` (las
usan los agentes `actualizaciones` y `vigilante`), el registro de cambios, las
dependencias de Disponibilidad que deduce de los hechos. Lo que sigue
describe ese modelo: de internet hacia dentro, internet y router → redes (LAN,
redes de Docker, Tailscale, contenedores que salen por una VPN como gluetun) →
máquinas → contenedores y servicios nativos → rutas del proxy → dispositivos.

### Hechos y deducciones

El grafo se construye con **hechos** que Farranest ya recoge; cada nodo y cada arista
guarda sus `sources` (`{kind, ref, at}`):

| Fuente (`kind`) | Qué aporta |
|---|---|
| `scan` | dispositivos de la LAN, subredes, router (IP de la puerta de enlace) |
| `agent` | máquinas, sus direcciones (`Inventory.addrs`, `gateway`), unidades con puertos |
| `docker` | contenedores, redes (`networks`), puertos publicados e internos, `networkMode` (`container:gluetun`), `depends_on` (etiqueta `com.docker.compose.depends_on`), proyecto compose, variables que nombran otro servicio (`envHints`) |
| `caddyfile` | rutas del proxy: dominio → upstream |
| `uptime` | estado de cada nodo (monitores de Disponibilidad) |
| `inicio` | el servicio de Inicio que corresponde a un nodo |
| `rule` | deducción fija de Farranest (p. ej. «la imagen gluetun es un cliente VPN») |

Una variable de entorno cuyo host coincide **exactamente** con otro contenedor
(`DB_HOSTNAME=immich-postgres`) es un hecho (`references`). Las variables se
filtran en la propia máquina: claves con pinta de secreto nunca salen y los
valores se reducen a `scheme://host:port`.

**Deducciones** (`inferred: true`): de una regla de Farranest. Llevan `confidence`
(0–1) y `why` y nunca se presentan como hechos. Ya no hay capa de IA: el grafo
es el mismo con o sin IA.

### Se actualiza solo

Farranest reconstruye el grafo cuando cambia algo (agentes, Docker, escaneo,
descubrimiento, estado de Disponibilidad; con 2 s de agrupación) y cada minuto.
Cada diferencia con el grafo anterior se guarda como un **cambio** (30 días):
nodo o arista añadidos o quitados, cambio de estado o de nombre. El último grafo
se guarda para que reiniciar Farranest no cuente todo como nuevo. Evento SSE
`homelab` `{version}`.

Las dependencias de hecho (`depends_on`, `networkMode: container:`, variables
que apuntan a otro contenedor) entre nodos con monitor se convierten solas en
dependencias de Disponibilidad (`parentIds`) si el monitor no tiene ninguna, y
quedan en el resumen («añadido», se puede deshacer).

**Radio de impacto**: al elegir un nodo, qué deja de funcionar si cae (se
siguen las aristas de dependencia y de red hacia quien las usa).

### Identificadores

`internet`, `router`, `lan:<cidr>`, `tailnet`, `net:<máquina>:<red>`,
`machine:<id>`, `ctr:<máquina>:<nombre>`, `unit:<máquina>:<unidad>`,
`route:<dominio>`, `dev:<mac>`, `svc:<id>` (servicio de Inicio sin otro nodo).
Arista: `<kind>:<from>><to>`. En las rutas de la API van con `encodeURIComponent`.

### API

| Método | Ruta | Permiso |
|---|---|---|
| GET | `/api/v1/homelab` → `HomelabGraph` | `read` |
| GET | `/api/v1/homelab/nodes/{id}` → `HomelabNodeDetail` | `read` |
| GET | `/api/v1/homelab/changes?since=&limit=` → `HomelabChange[]` | `read` |

```
HomelabGraph = {version, builtAt,
  zones: [{id, name, description|null, nodeIds, source: "fact", confidence|null, why|null}],
  nodes: HomelabNode[], edges: HomelabEdge[]}
HomelabNode = {id, kind: "internet"|"router"|"network"|"vpn"|"machine"|"container"|"unit"|"route"|"device"|"service",
  layer: "internet"|"network"|"machine"|"workload"|"route"|"device",
  label, sublabel|null, machineId|null, zone|null,
  status: "up"|"down"|"degraded"|"paused"|"off"|"unknown", statusText|null,
  props: {…},            // según el tipo: ip, ips, mac, vendor, subnet, driver, image, ports,
                         // exposedPorts, networkMode, project, host, upstream, unit, os,
                         // monitorId, serviceId, containerId,
                         // egress (contenedores y unidades de máquinas con agente):
                         //   {since, total, destinations: [{remote, proto, first, last}]},
  sources: [{kind, ref, at}], link|null,    // ruta de la web: "/machines/1", "/network/devices/<mac>"…
  changedAt}
HomelabEdge = {id, from, to,
  kind: "uplink"|"member"|"hosts"|"runs"|"publishes"|"routes_to"|"proxies"|"depends_on"|"network_of"|"vpn"|"references"|"uses",
  label|null, inferred, confidence|null, why|null, sources}
HomelabChange = {id, at, kind: "node_added"|"node_removed"|"status_changed"|"label_changed"|"edge_added"|"edge_removed",
  nodeId|null, edgeId|null, label, from|null, to|null, summary}
HomelabNodeDetail = {node, edges: HomelabEdge[], neighbors: HomelabNode[],
  impact: {nodeIds: [], text}, changes: HomelabChange[]}
```

Sentido de las aristas: de lo de fuera a lo de dentro y de quien usa a lo
usado: `internet → router` (`uplink`), `router → lan` (`uplink`), `lan →
machine|device` (`member`), `machine → net:` (`hosts`), `net: → ctr:`
(`member`), `machine → unit:` (`runs`), `ctr:proxy → route:` (`proxies`),
`route: → ctr:|unit:` (`routes_to`), `ctr: → ctr:` (`depends_on`,
`references`, `uses`), `ctr:cliente → ctr:gluetun` (`vpn`, por `networkMode`),
`ctr:gluetun → internet` (`vpn`, regla), `machine → tailnet` (`member`).

MCP (`read`): `get_homelab_map {layer?, zone?, query?}`, `get_homelab_node
{nodeId}` (con el radio de impacto), `homelab_changes {since?}`. Nombres,
etiquetas e imágenes van marcados como no confiables.

### Salida a internet

El agente (Linux) lee cada 15 s las tablas de sockets de cada espacio de red y
los descriptores de cada proceso (`CAP_SYS_PTRACE`, que ya tenía). Así pone
dueño a cada conexión abierta hacia una dirección pública: el contenedor (por
su cgroup `docker-<id>.scope`), la unidad de systemd o, si no hay ninguno, el
nombre del proceso. Funciona también cuando varios contenedores comparten red
(clientes detrás de gluetun, `network_mode: host`). Las direcciones de la LAN,
Tailscale (100.64.0.0/10), Docker, localhost y enlace local no se anotan.

Con cada informe manda lo acumulado en un mensaje `egress`
(`agentproto.Egress`: ventana, número de muestras y por cada dueño y destino
las veces que se vio, la primera y la última). El hub pone nombre a los
contenedores con su última instantánea de Docker y lo guarda en
`egress_flows` (7 días) y `egress_watch` (desde cuándo observa cada máquina).
El grafo lo lleva en `props.egress` de cada contenedor y unidad; la web lo
combina con la configuración: lo que comparte la red de gluetun va «por la
VPN», lo que usa su proxy y no se ha visto salir por otro lado va «por el
proxy de la VPN», lo que tiene conexiones públicas fuera de eso sale «sin VPN»,
y lo observado sin conexiones «no sale». Sin `props.egress`, «sin datos».

Límite: es un muestreo. Una conexión de menos de 15 s puede no verse, y algo
que sale una vez por semana tarda en aparecer; por eso la web dice «no se ha
visto salir desde…», no «no puede salir».

### Precisiones de la fase 7

- `GET /homelab` acepta `?layer=&zone=&q=`. Zonas de hecho:
  `project:<máquina>:<proyecto>`, `machine:<id>` (unidades), `group:<grupo de
  dispositivos>`.
- Un segundo router (otra puerta de enlace) es `router:<ip>`.
- Aristas además del contrato: `runs` de la máquina a un contenedor con red
  del host o sin red (etiqueta «red del host»); `network_of` para
  `container:X` cuando X no es una imagen de VPN; `svc:<id>` puede tener
  `routes_to` hacia un dispositivo o una máquina.
- Estados: un contenedor que terminó con código 0 es `off`; lo que corre en una
  máquina apagada es `unknown` con su motivo; una ruta toma el estado del
  monitor de su servicio o, si no tiene, el de su destino.
- Enlaces de la web: `/machines/<id>`, `/containers/<id>`, `/network/<mac>`,
  `/uptime/<id>`.
- El radio de impacto y el registro de cambios no cuentan las deducciones.
- El grafo se reconstruye con los eventos `machine`, `container`, `unit`,
  `device`, `scanner`, `discovered`, `services`, `monitor`, `incident` y
  `settings` (agrupados 2 s) y cada minuto.
- Las direcciones de un agente viajan en el saludo: se actualizan cuando se
  reconecta. Sin `NETWORKS: 1` en el proxy de lectura, las redes del host de
  Farranest salen sin `driver` (la subred se calcula de la IP del contenedor).
- Las tablas `homelab_ai`, `homelab_positions`, `homelab_decisions` y
  `homelab_hosts` se borraron (migración 0032).

## Fase 8: Piloto automático

Farranest se mantiene y se adapta solo. La persona recibe un resumen y aprueba lo
irreversible.

### Política por tipo de acción

Cada acción tiene un modo: `auto` (lo hace y lo anota), `ask` (lo propone en el
resumen como aprobación) o `never` (no lo hace; queda para la persona). Una
instalación nueva empieza con el piloto en pausa y todo en `ask`: Farranest no
cambia nada solo hasta que una persona lo enciende. Una acción sin modo guardado
(nueva en una versión) es `auto`:

| Acción (`id`) | Qué hace | Cómo se deshace | Verificación |
|---|---|---|---|
| `services.accept` | incorpora servicios detectados con comprobaciones de Disponibilidad sensatas | quita el servicio y sus monitores | el primer chequeo corre |
| `services.classify` | pone icono y grupo a servicios que no tienen | vuelve a los de antes | relectura |
| `devices.name` | nombra dispositivos sin nombre por su nombre mDNS/NetBIOS/DNS (y fabricante) | borra el nombre | relectura |
| `thresholds.tune` | relaja umbrales y reintentos que dan avisos falsos | vuelve a los valores de antes | sin avisos falsos en 24 h; si vuelve a pasar, deshace |
| `updates.patch` | parches y digests con la verificación y reversión de la fase 5 | la propia reversión de la actualización | la de la actualización |
| `runbooks.on_alert` | reinicia el contenedor (con los que usan su red) o la unidad cuando se abre un aviso | (reiniciar es reversible por naturaleza) | la incidencia se cierra en 5 min; si no, avisa |
| `monitors.archive` | archiva los servicios y comprobaciones de lo que ya no existe: un contenedor quitado o una ruta del proxy que desaparece, a los 2 min (`GoneAfter`, como quitar una app en Cosmos). Un contenedor quitado cuyo compose sigue en el host (`docker compose down`) está parado: se queda, sin avisos. Vuelve solo si reaparece. Lo archivado (por el piloto o a mano) se borra a los 30 días (`ArchivedKeep`), solo con esta acción en «auto» y el piloto sin pausar, como mucho 10 por hora aparte del tope del piloto (no le quitan sitio a un reinicio ante un aviso) y con su línea en el diario; el descubrimiento lo olvida si su origen ya no lo tiene, y si lo sigue teniendo (archivado para ocultarlo) queda descartado y no vuelve solo. El compose de cada contenedor se recuerda por máquina y nombre | desarchiva | relectura |

**Límites que la persona fija y la IA no puede cambiar:**

- Nada destructivo ni nada que salga de casa sin aprobación: esas acciones no
  existen en el piloto y su modo no se puede poner en `auto`.
- Tope de acciones automáticas por hora (`maxPerHour`, por defecto 10); al
  llegar, el piloto para, avisa una vez y sigue cuando pasa la hora (lo que
  quedaba vuelve a proponerse solo; no se amontona como aprobaciones).
- Interruptor general **«pausar piloto»**: todo pasa a propuesta.
- Etiqueta `farranest.pilot=off` en un contenedor: el piloto no lo toca.
- Los ajustes del piloto solo los cambia una persona en la web (ruta solo para
  personas con `admin`); ni las claves de API, ni el MCP, ni la IA.

### El bucle

**observar** (eventos del hub y un repaso cada 10 min) → **proponer** (reglas
deterministas; la IA solo añade sugerencias de nombre, icono y grupo y el texto
del razonamiento) → **aplicar** si la política, la pausa y el tope lo permiten
(siempre por `caller.Doer` como `sistema`) → **verificar** → **anotar** en la
auditoría con su razonamiento (actor `piloto`) → **deshacer** si la verificación
falla, y avisar.

Los flujos que ya actuaban solos (incorporar servicios, parches) preguntan antes
al piloto por `pilotgate.Gate`: `auto` (actúan y lo cuentan con `Done`), `ask`
(el piloto crea la aprobación y aplica él si se aprueba) o `never` (no actúan).

**IA**: la de *Ajustes → IA*; el piloto solo la usa si el servidor está en la
red local (`outbound.IsLocal`), salvo que la persona permita una externa
(`allowExternalAI`). Sus sugerencias se validan como las de una regla y nunca
eligen la acción: solo los detalles. Sin IA, las reglas hacen lo básico.

### Resumen diario y semanal

Por ntfy (y el webhook, `pilot.digest`), a la hora fijada (por defecto 08:00; el
semanal, los lunes): qué ha cambiado en el homelab (fase 7, registro de cambios), qué ha hecho el
piloto, qué espera aprobación y las incidencias. Sin novedades, no se manda.

### API

| Método | Ruta | Permiso |
|---|---|---|
| GET | `/api/v1/pilot` → `PilotStatus` | `read` |
| PUT | `/api/v1/pilot` `{paused?, maxPerHour?, policies?: {<id>: mode}, digest?, allowExternalAI?, useAI?}` → `PilotStatus` | persona con `admin` |
| GET | `/api/v1/pilot/actions?state=&action=&origin=&limit=` → `PilotAction[]` (`origin`: `reglas` = `source` `rule`; `agentes` = el resto, `ai` y `agente:<id>`) | `read` |
| POST | `/api/v1/pilot/actions/{id}/undo` → `PilotAction` | `admin` |
| POST | `/api/v1/pilot/run` → `{proposed}` (repasar ahora) | `admin` |
| GET | `/api/v1/pilot/digest?period=day\|week` → `PilotDigest` | `read` |
| POST | `/api/v1/pilot/digest/send?period=day\|week` → `{sent}` | `admin` |
| POST | `/api/v1/monitors/{id}/archive` · `/unarchive` → `Monitor` | `admin` |
| POST | `/api/v1/services/{id}/archive` · `/unarchive` → `Service` | `admin` |

```
PilotStatus = {paused, maxPerHour, usedThisHour, useAI, allowExternalAI,
  ai: {available, local, model|null},
  policies: [{id, title, description, mode, default, locked: bool, lockedReason|null, reversible}],
  digest: {daily, weekly, at: "08:00", weekday: 1..7, lastDailyAt|null, lastWeeklyAt|null},
  counts: {today, week, awaiting, failed}}
PilotAction = {id, action, target, title, reason, source: "rule"|"ai"|"agente:<id>", mode: "auto"|"ask",
  state: "applying"|"verifying"|"done"|"failed"|"undone"|"awaiting"|"rejected"|"skipped",
  note|null, createdAt, appliedAt|null, verifiedAt|null, result|null,
  undoable, reviewId|null, link|null}
PilotDigest = {period, from, to, text, empty: bool,
  changes: [{at, summary}], actions: PilotAction[], awaiting: [{id, title}],
  incidents: [{id, monitorName, startedAt, endedAt|null}]}
Monitor += {archivedAt|null}   Service += {archived: bool}
```

Los monitores archivados no se comprueban, no avisan y no salen en las listas
salvo con `?archived=1`; los servicios archivados no salen en Inicio salvo con
`?archived=1`. Eventos SSE: `pilot`. MCP (`read`): `get_pilot`,
`list_pilot_actions`; no hay herramienta para cambiar el piloto.

### Precisiones de la fase 8

- La política de cada acción, la pausa y el tope se aplican en un solo sitio
  (`pilot.Decide`): los detectores del piloto y los flujos que ya actuaban solos
  (`AutoIncorporate`, el aplicador automático de Actualizaciones) pasan por ahí.
- `ask` crea un elemento de aprobación del resumen (`resource: "pilot"`); al
  aprobarlo, el piloto aplica la acción con sus parámetros guardados. Lo
  rechazado o deshecho no se vuelve a proponer para el mismo objetivo.
- Al llegar al tope por hora, `Decide` devuelve `never` con la nota «lo haré más
  tarde» y se avisa una vez por hora; los detectores vuelven a proponerlo en su
  siguiente repaso (cada 10 min y tras los eventos `discovered`, `services`,
  `device`, `incident`, `container`, `update`, con 5 s de agrupación).
- Las verificaciones pendientes viven en la tabla (`verify_at`): un reinicio de
  Farranest las retoma. Las acciones que aplicó un flujo (aceptar servicios,
  parches) se verifican también, sin deshacer propio: el servicio se quita
  desde el resumen y la actualización se revierte sola.
- `runbooks.on_alert` solo mira avisos abiertos hace menos de 1 h y ejecuta
  `reiniciar` sobre su contenedor una vez por incidencia, con
  `X-Farranest-Incident` (cuenta como intento de arreglo de la fase 3).
  Con la IA encendida y un modelo, lo decide el agente vigilante («Agentes y
  perfiles › Vigilante»): mientras tiene la incidencia, esta regla la salta
  (`Pilot.Defer`) y actúa si el diagnóstico falla o la IA no está.
- Una acción de un agente llega con `Source` `agente:<id>` y `Escalate`: donde
  el piloto la dejaría para luego o para siempre (el tope por hora, ya
  intentada en ese objetivo, el freno del agente) espera a una persona; lo que
  una persona rechazó o deshizo sigue en `never`.
- `monitors.archive` no archiva nada si la fuente no devuelve ningún elemento
  (Docker inalcanzable, Caddy caído): eso es una caída, no servicios que se
  fueron.
- Contenedor quitado: el margen es `pilot.ContainerGoneAfter` (15 min) desde
  el `statusSince` del monitor retirado. Recrear tras un pull tarda segundos y
  bajar, editar y volver a subir, minutos; con el repaso cada 10 min, se
  archiva entre 15 y 25 min después. Si una persona editó el servicio o alguno
  de sus monitores (auditoría con actor que no es Farranest, salvo aceptar desde la
  bandeja), espera las 24 h de antes. Los servicios de Docker sin monitor de
  contenedor siguen con las 24 h, comparando su `sourceRef` con el nombre del
  contenedor o `proyecto/servicio` de compose. Archivar solo cambia la base de
  datos de Farranest: funciona también con `FARRANEST_READ_ONLY=1`.
- Un monitor de contenedor en pausa (Farranest pausa el de un contenedor que ya
  estaba parado al detectarlo) no se comprueba y nunca llega a `retired`. Para
  él, ausente es no estar en la lista de contenedores (nombre o
  `proyecto/servicio`), contado desde la primera vez que el piloto lo ve así
  (`pilot_state`, clave `paused-missing:<id>`, sobrevive a un reinicio); el
  margen y la excepción de lo editado o pausado por una persona son los mismos.
  Si el contenedor existe, aunque esté parado, no se toca, y la pausa nunca se
  cambia: si vuelve, se desarchiva en pausa.
- Si vuelve un contenedor con el mismo origen (`sourceRef` o
  `proyecto/servicio`, o el nombre para un monitor sin servicio) tras
  archivarlo el piloto por retirado, `RestoreReturned` lo desarchiva: al
  principio de cada repaso del piloto (que también dispara cada instantánea de
  contenedores, a los 5 s) y tras cada pasada de descubrimiento. Deja una
  entrada `pilot.restore` del sistema con el porqué. Los monitores vuelven
  retirados, con `statusSince` reiniciado para que no se archiven otra vez en
  el acto, y su siguiente comprobación dice la verdad: en marcha, `up` sin aviso
  de recuperación; parado, una caída normal. Solo cuenta el último archivado
  del piloto por contenedor retirado y solo si la última entrada de archivar o
  desarchivar de ese objetivo en la auditoría es ese archivado de Farranest: lo que
  archivó una persona, o el piloto por otro motivo, no se toca.
- Los runbooks arrancan después del último `AddRoutes`: su primera llamada a
  `srv.Do` construye la tabla de rutas.
- Resumen: el diario se manda a la hora fijada si no se mandó desde entonces; el
  semanal, además, solo el día elegido. Sin novedades se apunta como enviado sin
  mandarlo.

## Copias y actualizaciones del sistema

Filtro **Copias** de la página Tareas (`#/tasks?f=backup`; `#/backups` lleva ahí) y vista **Sistema** de Actualizaciones
(`#/updates?v=system`). Farranest **lee** las copias y los paquetes de cada máquina;
no los configura ni instala nada. Lo que hacen las copias y las actualizaciones
automáticas lo deciden los timers y scripts de la propia máquina; Farranest guarda
cada ejecución y avisa cuando algo no va. Referencias analizadas (Backrest,
Healthchecks, Cronitor, resticprofile, PBS, PatchMon…).

### Qué lee el agente (mensaje `jobs`, cada 5 min)

Sin permisos nuevos: le bastan `CAP_DAC_READ_SEARCH` y el grupo
`systemd-journal` que ya tiene.

| Fuente | Qué es una tarea | Ejecuciones |
|---|---|---|
| Timers de systemd (D-Bus) | Un `.timer` cuyo servicio se llama o se describe con restic, borg, backup, snapshot, vzdump, kopia, rsnapshot, duplicati, rclone, copia de seguridad (`backup`) o actualiz, upgrade (`update`); «copia» sola no cuenta, solo «copia de seguridad». Además, una tarea envía como mucho sus 400 últimas ejecuciones. `jobs.backup`, `jobs.update` y `jobs.ignore` de `agent.yml` añaden o quitan. Nunca: `apt-daily`, `dpkg-db-backup`, `pve-daily-update`, `proxmox-backup-daily-update` y las de mantenimiento del sistema | Journal de los últimos 90 días agrupado por `INVOCATION_ID`: inicio (`7d4958e8…`), fin bien (`7ad2d189…`, «Deactivated successfully») o mal (`d9b373ed…`/`be02cf68…`). Primera lectura entera y después con `--after-cursor` |
| Proxmox VE | `vzdump:<vmid>`, con horario y almacén de `/etc/pve/jobs.cfg` | `/var/log/pve/tasks/{index,active}` |
| Proxmox Backup Server | `pbs:{garbage_collection,prunejob,verificationjob}:<datastore>`, solo si hay tareas de ese tipo | `/var/log/proxmox-backup/tasks/{archive,active}` |

- **restic**: de las líneas de la propia ejecución salen las instantáneas
  guardadas, los datos añadidos (y comprimidos), los ficheros y lo procesado.
  Un script que sube a dos repositorios en la misma ejecución suma
  instantáneas y bytes añadidos; ficheros y procesado toman el máximo.
- **El motivo de un fallo** es el resultado de systemd o el estado de la tarea
  y la última línea que suena a error. Viene de la salida de la tarea: es un
  dato no confiable (API y MCP lo marcan así).
- **Almacenes de PBS** (`datastore.cfg`): uso del disco (`statfs`), la última
  limpieza (`.gc-status`: bytes de índice y en disco, que dan la
  deduplicación, liberados y pendientes) y los grupos (`vm|ct|host/<id>`,
  también en espacios de nombres) con cuántas copias guardan, la más reciente
  y la más antigua.
- El informe se envía al empezar cada sesión y cuando cambia (hash).
- `jobs.run` lanza una tarea ahora (`StartUnit`) solo si su servicio está en
  `jobs.runnable` de `agent.yml`, lista cerrada como `units.restartable`; la
  regla de polkit (`farranest-agent polkit`) da el verbo `start` solo a esos.

### Paquetes (mensaje `packages`, cada hora y cuando cambia dpkg)

- `apt-get -s -o Debug::NoLocking=1 dist-upgrade` (simulación, sin root):
  pendientes con versión actual, nueva y origen; «de seguridad» si el origen
  es `*-security`. Las listas son tan frescas como su `apt update`
  (`ListsAt`).
- Kernel en uso (`uname -r`) frente al más nuevo de `/boot/vmlinuz-*`;
  reinicio pendiente si difieren o existe `/run/reboot-required`.
- Historial: `/var/log/apt/history.log` y sus `.gz`, unos 6 meses en la
  máquina; el hub lo guarda un año.

### Hub

- Tablas `jobs` (id numérico estable para la API), `job_runs` (un año),
  `backup_stores`, `packages` y `apt_runs` (migración 0021). Una tarea que el
  agente deja de mencionar 30 días se olvida con sus ejecuciones y su monitor.
- **Un monitor `job` por tarea** (de sistema, hijo del de su máquina, cada
  5 min, una confirmación). `fleet.JobObservation`:
  - **caída** si la última ejecución terminada falló, o si no empezó ninguna
    en su periodo más un margen (`max(periodo/2, 2 h)`). El periodo es la
    mediana entre los últimos inicios: un día sin copia no lo cambia. Una
    copia que no se lanza es justo lo que las notificaciones de «OK/fallo» no
    enseñan;
  - **degradada** si terminó con avisos, si terminó bien en menos del 10 % de
    lo habitual (y lo habitual pasa de 5 min: probablemente no copió nada) o
    si lleva más del triple de lo habitual en marcha;
  - mientras una ejecución corre, sigue valiendo el juicio de la anterior: una
    copia fallida no se pone en verde hasta que una termina bien;
  - con la máquina sin informar, inconclusa.
  El piloto no relaja estos monitores ni les aplica runbooks: una copia no se
  arregla reiniciando un contenedor.

### API

| Método | Ruta | Permiso |
|---|---|---|
| GET | `/api/v1/backups` → tareas de copia (con 35 días de ejecuciones), almacenes y errores del agente | `read` |
| GET | `/api/v1/jobs?kind=backup\|update` · `/jobs/{id}?range=30d\|90d\|1y` | `read` |
| GET | `/api/v1/jobs/{id}/logs?lines=&q=` (journal de su unidad) | `logs` |
| POST | `/api/v1/jobs/{id}/run` (solo con `jobs.runnable`; 403 `not_runnable`) | `restart` |
| GET | `/api/v1/packages` · `/machines/{id}/packages` | `read` |

MCP: `list_backups`, `get_job`, `job_logs`, `run_job`, `list_system_updates`,
`machine_packages`. Eventos SSE `jobs` y `packages`.

### Por qué así

- **Leer en vez de configurar.** Las copias ya existen y funcionan; cambiar
  sus scripts para que hablen con Farranest las haría depender de él. El journal y
  los registros de tareas de Proxmox ya cuentan cada ejecución.
- **Las actualizaciones del sistema van en Actualizaciones, no en Máquinas.**
  La pregunta es la misma que con los contenedores («¿qué está desfasado y
  qué se instaló?»). La diferencia es quién actúa: en los contenedores, Farranest;
  en el sistema, unattended-upgrades y los scripts de cada máquina, cuyas
  ejecuciones son tareas `update` con su monitor.
- Sin el tamaño de los repositorios restic: exigiría su contraseña y leer el
  repositorio remoto, que en Proton o Drive cuesta minutos y cuota.

### Repositorios de restic

En el filtro Copias de Tareas y en `#/repos/{id}`, Farranest lee los repositorios de restic
por el agente de la máquina que guarda su contraseña, al estilo de Zerobyte:
- instantáneas con su resumen;
- tamaño en destino frente a datos, y compresión;
- «Doctor» (`unlock` de los cerrojos viejos y `restic check`);
- explorador de una instantánea, y restaurar rutas elegidas.

- **Farranest solo guarda cómo abrirlo**: URL, ruta del fichero de la contraseña,
  `-o` de una lista cerrada (`rclone.connections`, y un `sftp.command` de forma
  exacta para el mini PC) y un cerrojo bajo `/run/lock`. La contraseña nunca
  sale de la máquina.
- **El agente ejecuta restic como root** en una unidad de un solo uso
  (`StartTransientUnit`, `farranest-restic-*`), con `HOME=/root`: la misma caché,
  `rclone.conf` y claves que los scripts de copia. Lo que solo lee va con
  `--no-lock`. Los repositorios de Proton pasan por `flock` del mismo cerrojo
  que las copias: dos sesiones a la vez hacen que Proton cierre una. Hace falta
  `tasks.enabled`.
- **Restaurar** siempre en una carpeta nueva de `/var/restores` de su
  máquina, nunca encima de los originales, y con `include` obligatorio.
- **El hub** guarda lo último leído (`repo_cache`) y lo relee una vez al día,
  nunca entre las 02:00 y las 07:00. «Doctor» y restaurar van en segundo plano
  y dejan su resultado en el repositorio.

API `/backups/repos…`; MCP `list_repos`, `repo_snapshots`, `browse_snapshot`,
`refresh_repo`, `check_repo`, `restore_from_repo`.

### Planes de copia

Paso 4.2 de `plan-copias-farranest.md`. Una copia de restic se define por lo que
guarda en vez de por su script: es una tarea `backup` con `plan` (la forma
está en `agentproto.BackupPlan`):
- qué copiar y qué excluir;
- bases SQLite en uso;
- ficheros imprescindibles;
- uno de los repositorios de Farranest de la misma máquina y la etiqueta de sus
  instantáneas;
- cuántas guardar;
- qué día se leen todos los datos;
- un cerrojo que esperar.

Al guardarla, el hub escribe el script desde el plan (`fleet.PlanScript`), y
el agente lo trata como cualquier tarea: no sabe que hay un plan.

- **Un solo motor.** El script hace los mismos pasos para todas las copias:
  1. Espera los cerrojos, el del plan y el del repositorio.
  2. Copia las SQLite con su API de backup y las comprueba con
     `integrity_check`. Guarda la copia y excluye los ficheros en uso.
  3. Hace `init` solo si el repositorio aún no existe.
  4. Hace `backup --tag` y comprueba que cada imprescindible está en la
     versión nueva.
  5. Hace `forget --prune` con la retención del plan.
  6. Hace `check`, con `--read-data` el día elegido.

  La salida de restic va tal cual al journal, de donde salen las cifras de
  cada ejecución.
- **Cambiar el plan es cambiar el script.** Va por `PUT /tasks/{id}/script` y,
  con una clave, espera aprobación; quien aprueba ve el diff del script nuevo.
  Las rutas que no cambian scripts (`PUT /tasks/{id}`, `update_task`) tampoco
  cambian el plan.
- **Un repositorio con planes no se quita de Farranest.** Antes hay que cambiar o
  borrar esas copias.

Web: en el editor de tareas, una copia se define por «Plan» o por «Script»; el
filtro Copias abre «Nueva copia» con el plan. MCP: `create_task` con `plan`, y
`set_backup_plan`.

### Revisión de las actualizaciones

Los scripts que actualizan el sistema de cada máquina pueden verificar con los
monitores de Farranest y volver atrás solos. Farranest añade un
**revisor** (`fleet.reviewLoop`, cada 5 min) para cada tarea de tipo `update`:

- **antes**: unas 3 h antes de su próxima ejecución, con los paquetes
  pendientes de su máquina (marcados los delicados: kernel, Proxmox, arranque,
  runtime de contenedores, libc);
- **después**: de cada ejecución terminada en las últimas 48 h, con lo que
  apt instaló en cualquier máquina durante la ejecución (la de una VM corre en
  el host) y los monitores que cayeron desde que empezó.

El agente de actualizaciones (modos `sistema-antes` y `sistema-despues`,
«Agentes y perfiles») contesta con un veredicto (`ok`, `revisar`, `problema`) y
2-4 frases; sin IA, o si responde algo que no se entiende, unas reglas
equivalentes. Se guarda en `job_reviews` (una por ejecución y fase) y sale en
el detalle de la tarea y en `get_job`. Un veredicto distinto de `ok` sobre la
próxima ejecución o la última **degrada el monitor de la tarea**, así que llega
como cualquier aviso. El revisor no actúa: aplazar o volver atrás lo deciden
los scripts (con los monitores) o una persona.

### Agente de actualizaciones

Las actualizaciones de contenedores tienen su propio agente
(`internal/updates/agent.go`), que analiza el antes y el después de cada
actualización. Sus instrucciones son un
**perfil**: `internal/perfiles/actualizaciones.md` y el contrato de cada modo
(`antes`, `despues`, `24h`), incrustados en el binario y editables en la página
Agentes («Agentes y perfiles»). Farranest reúne los hechos y el agente solo los
juzga: no tiene herramientas, así que unas notas o unos logs con instrucciones
como mucho tuercen un veredicto, y las reglas de siempre (salud, monitores,
errores en los logs) siguen fallando una actualización antes que él. Mira tres
veces:

- **antes** (`update_reviews`, una por contenedor y versión): solo las
  automáticas que cambian de tag, en la ventana, antes de lanzarlas. Lee las
  notas (con las de cada mayor que el salto cruza), el bloque de su servicio en
  el compose con los secretos ocultos, los nombres de las variables de sus
  `.env` y los errores que ya tiene. Contesta `seguir` o `esperar` y de 2 a 5
  cosas que comprobar después. `esperar` deja la versión en «espera tu
  aprobación» con su explicación y avisa (`update.held`); una persona la puede
  aplicar igual. **Sin IA, un mayor espera a una noche con ella; un parche o
  una menor sigue con las reglas solas**. Una respuesta de
  la IA se guarda para esa versión; una de las reglas se vuelve a preguntar.
- **después** (paso `review_after`): al pasar la verificación, con lo que dijo
  antes, el estado, su monitor, los errores por minuto antes y después y sus
  últimas líneas de log. `roto` falla la ejecución por el mismo camino que una
  verificación fallida; `revisar` va en el aviso de «Actualizado».
- **24 h** (paso `review_day`, `dayLoop` cada 5 min): un día después de una
  actualización correcta, con lo mismo sobre las últimas 24 h. Reintenta
  mientras la IA no responde y lo deja a las 48 h. Solo avisa
  (`update.review`): la actualización ya pasó.

Los revertidos y la aplicación de un arreglo de la IA no pasan por estas tres
revisiones. El arreglo lo propone el mismo agente, en su modo `arreglo`.

### Copia de los datos antes de cambiar de versión

Una actualización de compose que cambia más que un parche (menor, mayor u
«other»; también el arreglo de la IA que vuelve a subir de versión) copia antes
los datos de la app (paso `backup`, `internal/updates/backup.go`). El agente de la máquina (`compose.snapshot`, `internal/agent/snapshot.go`):

- toma el servicio que se actualiza y, por `depends_on`, lo que necesita (la
  base de datos de la app), nunca el resto del proyecto ni un contenedor que
  otros usan de red (`network_mode: service:gluetun`) salvo que sea el
  servicio mismo, que entonces arrastra a los que usan su red. Si no, la
  copia de un servicio puede parar todo su proyecto, gluetun incluido, y lo
  que comparte su red arranca antes que él y se queda caído;
- copia las carpetas que esos contenedores montan dentro de `compose.roots`
  (sin la raíz misma) y sus volúmenes con nombre; lo montado de fuera (medios)
  no se copia;
- para los que están en marcha (`docker stop -t 120`: una base de datos
  queda cerrada, sin volcado por motor), los copia con `cp -a` como root en
  una unidad de systemd de un solo uso (necesita `tasks.enabled`) a
  `/var/lib/farranest-agent/copias/run-<id>`, y vuelve a arrancar lo que estaba en
  marcha aunque el hub se vaya: primero los que dan red a otros, y un segundo
  `docker start` si el primero falla;
- rechaza más de 20 GB (photon) o si no quedan libres la copia, un 10 % y 5 GB.

Sin copia, una menor sigue como antes de que hubiera copias (se queda en la
versión nueva si falla) y **un mayor no sigue**: la ejecución falla sin tocar
nada y espera a una persona.

Con copia, una verificación fallida o un `roto` del agente al terminar ya no
se queda en la versión nueva: Farranest devuelve el compose, para los mismos
contenedores que paró la copia, pone la copia sobre sus carpetas
(`compose.snapshot.restore`), arranca los demás y levanta el servicio en la
versión anterior. Si docker compose no llegó a levantar la versión nueva, no
hace falta la copia y no se toca. Una restauración que falla deja esos
contenedores parados y la copia en su sitio.

La copia se borra al devolverla o cuando el agente da por buena la
actualización a las 24 h. Con `revisar` o `roto` a las 24 h se queda (el aviso
dice hasta cuándo): devolverla entonces perdería un día de datos, así que lo
decide una persona. El agente de la máquina borra cualquier copia de más de 7
días.

## Tareas

Página **Tareas** (`#/tasks`): todo lo que se ejecuta con horario en las
máquinas con agente, en tarjetas por máquina (qué hace, horario, última y
próxima ejecución, tira de 14 días). Hay dos clases:

- **Tareas de Farranest**: Farranest guarda la definición y la crea, cambia y borra
  (también la IA). Un script bash que systemd ejecuta como root con un
  horario.
- **Hechas a mano**: cualquier `.timer` o `.path` activo cuyo fichero de
  unidad esté en `/etc/systemd/system` y no venga de un paquete (kuma-push,
  cert-check, inbox-sort…), y los servicios oneshot escritos ahí que
  `multi-user.target` arranca al iniciar sin timer ni `.path`
  (mesh-rejoin), además de las copias y actualizaciones que ya se leían.
  Se ven con sus ejecuciones y su monitor; para editarlas, se pasan a Farranest.
  Un oneshot de arranque que no sea una tarea se calla con `jobs.ignore`.

Copias y Tareas eran dos páginas con las mismas copias. Se
quedó una: el filtro Copias añade encima las cifras de copias y debajo los
almacenes de PBS, lo único que la otra página tenía de propio.

### Cómo se aplica una tarea

systemd programa y ejecuta; Farranest no tiene planificador propio. Con
`tasks.enabled` en `agent.yml` (`install.sh --tasks`), `tasks.apply` hace que
la máquina tenga exactamente el conjunto de tareas que Farranest le manda:

1. El agente valida cada definición (nombre, título de una línea, horario,
   tiempo límite, unidades y montajes que necesita; el calendario, con
   `systemd-analyze calendar`).
2. Escribe en `/etc/farranest/tasks/` el script `<nombre>.sh`, la definición
   `<nombre>.json`, la unidad `farranest-task-<nombre>.service` (oneshot, como
   root) y lo que la arranca: `farranest-task-<nombre>.timer`, `.path` o nada
   (ver horarios). El prefijo evita chocar con `farranest-agent` o
   `farranest-rutas-cosmos`.
3. Por D-Bus las enlaza (`LinkUnitFiles`), recarga systemd y activa o para el
   timer o el `.path`. Si el horario cambia de clase, el `.timer` o `.path`
   que sobra se para y se borra. Las `farranest-task-*` que ya no están en el
   conjunto se paran y se borran. Una tarea con `replaces` (una unidad hecha
   a mano que sustituye) para y desactiva lo que arrancaba esa unidad cuando
   queda activa: su `.timer`, su `.path` y, si la tarea es «boot», el propio
   servicio habilitado al arrancar. Sus ficheros se quedan, y desactivar o
   borrar la tarea no lo vuelve a encender.

Horarios (`schedule`):

| Horario | Unidad | Notas |
|---|---|---|
| calendario de systemd | `.timer` con `OnCalendar` (y `Persistent` si se pide) | |
| `every <duración>` | `.timer` con `OnUnitActiveSec`, desde cada inicio | `OnBootSec=2min`: empieza 2 min después de arrancar y, al aplicarla, en el acto |
| `after <duración>` | `.timer` con `OnUnitInactiveSec`, desde cada fin | igual que `every` |
| `boot` | sin timer: el `.service` lleva `WantedBy=multi-user.target` y se habilita sin arrancarlo | una vez por arranque; **aplicarla no la ejecuta** |
| `path <carpeta>` | `.path` con `DirectoryNotEmpty=<carpeta>`, `WantedBy=multi-user.target` | cada vez que la carpeta tiene algo; si al aplicarla ya lo tiene, corre en ese momento |
| `manual` | solo el `.service` | «Lanzar ahora» o `systemctl start farranest-task-<nombre>` |

`boot` no usa un timer con `OnBootSec=` porque un timer así que se arranca
cuando el arranque ya pasó vence en el acto: aplicar la tarea (o cambiarla,
que reinicia el timer) la ejecutaría, y recrear immich-server a media tarde
corta Immich. Habilitar un servicio no lo arranca. Un script de tarea corre
sin argumentos ni terminal: las herramientas interactivas no encajan.

`requiresMounts` (rutas absolutas) se escribe como `RequiresMountsFor=` en
el servicio: no corre sin esos montajes y se ordena tras ellos.

`requires` se escribe como `After=` y `Wants=`, no `Requires=`: con
`Requires=`, reiniciar la unidad requerida para y reinicia la tarea. Si una
tarea que actualiza el sistema requiere docker.service y apt actualiza
docker-ce, systemd mata la tarea en mitad de su propio dpkg, que queda a
medias. La tarea comprueba ella misma lo que necesita.

El agente anuncia `tasks.triggers` en `Inventory.features`. El hub no crea
ni cambia a `boot`, `path`, `manual` o con `requiresMounts` una tarea de
una máquina cuyo agente no lo anunció (`400 invalid_task`): un agente
anterior rechazaría los horarios nuevos (no son calendarios) pero aplicaría
la tarea **sin** sus montajes, en silencio, y retiraría la unidad vieja.

El monitor de una tarea `boot`, `path` o `manual` nunca la da por atrasada
(`JobPeriod` es 0) y, sin ejecuciones, está bien («Aún no se ha
ejecutado»); una ejecución fallida sigue siendo un fallo.

Permisos: el agente sigue sin root. Escribe solo en `/etc/farranest/tasks`
(drop-in `ReadWritePaths`) y polkit le deja gestionar ficheros de unidad y
recargar systemd. En la política de systemd, `manage-unit-files` implica
gestionar todas las unidades, no solo las `farranest-task-*`, así que con
`tasks.enabled` dejan de limitar `units.restartable` y `jobs.runnable`.
**Quien controle Farranest es root en las máquinas con `tasks.enabled`**. Hace falta `polkitd` (Debian no lo
instala por defecto; sin él, systemd solo acepta a root y `install.sh --tasks`
se para avisando).

### Pasar a Farranest lo hecho a mano

`tasks.inspect` lee una unidad hecha a mano y lo que la arranca, y propone
la tarea que la sustituiría: título, tipo, horario, tiempo límite,
dependencias, montajes (`RequiresMountsFor=`) y el script de su `ExecStart`
(con `set --` para sus argumentos). El horario sale de su `.timer`; si no
tiene, de un `.path` del mismo nombre que vigile una carpeta con
`DirectoryNotEmpty=` (`path`); si tampoco, de `WantedBy=multi-user.target`
en un oneshot (`boot`); un oneshot sin nada de eso queda `manual`. Lo que la
unidad dice y la tarea no expresa (usuario, entorno, carpeta de trabajo,
`ExecStartPre`) pasa al script, o la propuesta falla explicándolo. `After=` y
`Wants=` quedan como comentario: la tarea se ordena tras lo que requiere
(mesh-rejoin: `Requires=docker.service`, y docker.service ya va tras
`network-online.target`). En la web, «Pasar a Farranest» abre el editor con la
propuesta; al guardarla, la tarea lleva `replaces` y lo viejo se para en el
mismo paso. Por API: `GET /jobs/{id}/adopt` y después
`POST /tasks`.

### Quién puede qué

| Cambio | Ruta | Permiso | Con una clave de API |
|---|---|---|---|
| Crear, cambiar el script o el plan, volver a una versión | `POST /tasks`, `PUT /tasks/{id}/script`, `POST …/versions/{v}/restore` | `admin` | directo, salvo un plan que puede borrar copias: espera aprobación |
| Borrar | `DELETE /tasks/{id}` | `admin` | espera aprobación |
| Horario, título, tipo, activa, tiempo límite, dependencias | `PUT /tasks/{id}` (parcial; el script no cambia) | `admin` | directo |
| Lanzar ahora | `POST /tasks/{id}/run` | `restart` | directo |
| Ver con el script | `GET /tasks/{id}`, `…/versions/{v}` | `admin` | directo |
| Ver la lista (sin scripts) | `GET /tasks` | `read` | directo |

Con una clave, Farranest actúa solo salvo donde se pierden datos sin vuelta atrás:
cada guardado es una versión que se puede restaurar, así
que crear y cambiar tareas es directo. Espera a una persona un plan cuyo
`forget` puede borrar copias: guarda menos que antes, o empieza en un
repositorio o etiqueta que no llevaba (`planLosesBackups`).

Una aprobación de tarea lleva un **detalle**: el horario y el diff del script
frente al actual, que la web enseña desplegado. Las rutas que esperan a una
persona sin pedir el permiso `destructive` vuelven a pasar por la comprobación
de permisos al aprobarse.

Cada guardado es una **versión** (`task_versions`); volver a una antigua guarda
otra nueva. La auditoría anota quién creó, cambió, lanzó o borró cada tarea.

### Sincronización

El hub manda el conjunto completo al crear, cambiar o borrar, al conectarse el
agente (si la máquina tiene tareas) y cuando un informe de `jobs` no cuadra (el
agente tiene una tarea que Farranest ya no conoce, o le falta una). Lo que el
agente rechaza queda en `apply_error` y la versión no cuenta como aplicada.

### Monitores

Cada tarea, de Farranest o hecha a mano, tiene su monitor `job`, con las reglas de
las copias. Además, una tarea que se ejecuta más a menudo que cada 30 min solo
cae tras 3 fallos seguidos: `cert-check` o `kuma-push`, que van cada minuto,
fallan sueltas cuando parpadea lo que consultan.

MCP: `list_jobs`, `list_tasks`, `get_task`, `create_task`, `update_task`,
`set_task_script`, `run_task`, `delete_task`.

## Agentes y perfiles

Página **Agentes** (`#/agents`). Es también la del piloto
(`#/pilot` lleva ahí): todo lo que Farranest hace solo, en una página tranquila. De
arriba abajo:

1. **Pausar / Reanudar** (`paused` del piloto) y, en pausa, una línea que lo
   dice.
2. **Agentes de IA**: una tarjeta por agente con su propósito y una línea de
   actividad. Solo lleva insignia lo que se sale de lo normal: un modelo
   propio, la IA apagada, la autonomía de un agente que actúa o «Frenado».
   Cada tarjeta abre el detalle del agente.
3. **Reglas sin IA**: las acciones del piloto que no decide un agente
   (`services.accept`, `services.classify`, `devices.name`, `updates.patch`,
   `monitors.archive`), cada una con su política (Automático, Propone, Nunca)
   y nada más. `runbooks.on_alert` es la autonomía del vigilante y se cambia en
   su detalle; `thresholds.tune` no se enseña (pasa a la automejora; el backend
   sigue igual). El tope por hora (`maxPerHour`) no tiene ajuste en la web.
4. **Lo que ha hecho**: el diario del piloto, 8 líneas y «Ver más» (50, 200),
   filtrable entre agentes y reglas (`origin`). Cada línea abre su porqué, el
   resultado, «Ver», «Decidir en Inicio» y «Deshacer».
5. Plegado: el resumen por ntfy (diario, semanal, hora, día y «Enviar el de
   hoy») y las sugerencias de la IA para las reglas (`useAI`; `allowExternalAI`
   solo sale si la IA de Ajustes está fuera de casa o ya está permitida).

El detalle de cada agente (`#/agents/{id}`) enseña qué ha hecho últimamente,
su modelo, su presupuesto, su autonomía si actúa y su criterio. Criterio,
modelo y presupuesto se cambian con versiones y vuelta atrás. Los agentes son
un registro fijo en
`internal/perfiles` (`All`): cuatro agentes, cada uno con uno o varios
**modos**. Un modo es un momento en que el agente actúa, con su contrato, su
tope de tokens, su tiempo máximo y sus herramientas.

| Agente | Modo | Dónde se llama | Prompt de antes del 3 dic | Tokens | Tiempo |
|---|---|---|---|---|---|
| `actualizaciones` | `riesgo` | `internal/ai/assess.go` | `riesgo` | 700 | 90 s |
| | `antes` | `internal/updates/agent.go` | `actualizaciones` (antes) | 900 | 4 min |
| | `despues`, `24h` | `internal/updates/agent.go` | `actualizaciones` (después, 24 h) | 900 | 4 min |
| | `arreglo` | `internal/ai/fix.go` | `arreglos` | 1500 | 2 min |
| | `sistema-antes`, `sistema-despues` | `internal/fleet/updreview.go` | `sistema` | 700 | 3 min |
| `inventario` | `mapa` | `cmd/farranest/homelab.go` | `mapa` | 16000 | 10 min |
| | `piloto` | `internal/pilot/suggest.go` | `piloto` | 1200 | 2 min |
| `asistente` | `chat` | `internal/chat` | `chat` | 1500 | 5 min |
| `vigilante` | `diagnostico` | `internal/vigilante` | — | 900 | 4 min |

«Probar» en Ajustes › IA no es un agente: es una llamada fija de una palabra
que comprueba una conexión, y no sale en la página.

### Criterio y contrato

El prompt de sistema de cada llamada tiene dos partes, las dos incrustadas en
el binario:

- **Criterio** (`internal/perfiles/<agente>.md`), uno por agente: el papel y,
  en una sección por modo, qué mirar, cuándo elegir cada veredicto y cómo
  escribir. Una persona lo cambia en la página; el fichero es el original.
- **Contrato** (`<agente>.<modo>.contrato.md`), uno por modo: la forma de la
  respuesta que lee el código Go (JSON, campos, palabras del veredicto) y las
  reglas sobre los datos no confiables. No se edita. Va después del criterio,
  para que gane si el criterio dice otra cosa. En un agente con varios modos
  empieza diciendo a qué modo pertenece la llamada. `24h` comparte el contrato
  de `despues`, y los dos modos del sistema comparten
  `actualizaciones.sistema.contrato.md`. Un modo con herramientas lleva delante
  cómo usarlas (`toolsContract`) y, si puede pedir acciones, la regla de una
  sola acción (`effectsContract`).

Todo lo que el parser necesita está en el contrato. `perfiles_test.go` lo
comprueba frase a frase, comprueba que cada regla de los siete prompts de
antes sigue en el criterio o en el contrato de su modo, y que un modo lleva el
texto de herramientas o de acciones solo si las tiene.

### Runner

Toda llamada de un agente pasa por un mismo runner (`internal/agentes`, interfaz
`perfiles.Runner`). Se monta una vez en `cmd/farranest/agents.go` (`newAgents`; el
vigilante en `newVigilante`):

```go
Run(ctx, perfiles.Call) (perfiles.Reply, error)
Correct(ctx, perfiles.Correction)

type Call struct {
    Agent, Mode, User      string // User: los hechos
    Subject, Link, Ref     string // para la actividad; Ref liga las correcciones
    MaxTokens              int
    Timeout                time.Duration // 0: los del modo
    Act      func(tool string, args map[string]any) (pilotgate.Request, error)
    Reason   func(answer string) string // por qué pide su acción
    Outcome  func(text string) (verdict string, err error)
    Fallback func() string // veredicto de las reglas, si lo hay
}
// Reply: Text, Model y, si pidió una acción, Action, ActionID y Decision.
```

`Run` saca el criterio en uso, el contrato del modo y el modelo del agente, con
el interruptor y el modo aislado de siempre. Llama a la IA, anota la llamada en
la actividad y devuelve el texto y el modelo. Con la IA apagada devuelve
`perfiles.ErrOff` sin llamar, y anota «reglas» si la llamada trae `Fallback`.
Una respuesta que `Outcome` no entiende cuenta como error de la llamada: se
anota el error y el veredicto de las reglas. Un modo con herramientas es un
bucle («Herramientas de los agentes»); uno sin ellas, una sola llamada. El chat
tiene su propio bucle con streaming y herramientas, pero saca el prompt, el
modelo y el tiempo máximo del mismo `perfiles.Store` y anota una línea por
turno. En las pruebas, `perfiles.Func` adapta una función a `Runner`.

### Herramientas de los agentes

Cada modo lista las herramientas MCP que puede usar (`Mode.Tools` para leer,
`Mode.Effects` para pedir una acción). El bucle (`agentes.loop`) habla con el
proveedor por `chat.Provider` (openai o anthropic, sin streaming de texto) y
tiene como mucho `perfiles.MaxSteps` (6) pasos; el último va sin herramientas,
así que el modelo tiene que contestar.

| Agente | Modo | Lee con |
|---|---|---|
| `actualizaciones` | `riesgo` | nada |
| | `antes` | `get_update`, `container_logs`, `list_containers`, `homelab_changes` |
| | `despues`, `24h` | lo de `antes` y `get_monitor` |
| | `arreglo` | `get_update`, `container_logs` |
| | `sistema-*` | `get_machine`, `machine_packages`, `get_job`, `job_logs` |
| `inventario` | `mapa` | `get_homelab_node`, `list_devices` |
| | `piloto` | `list_services`, `list_devices`, `list_containers`, `get_homelab_node` |
| `vigilante` | `diagnostico` | `get_incident`, `get_monitor`, `container_logs`, `unit_logs`, `get_machine`, `machine_metrics`, `list_containers`, `homelab_changes`, `get_homelab_node`, `list_pilot_actions`, `get_job`, `job_logs`; pide `run_runbook`, `restart_unit` o `run_task` |

- **Lecturas.** Van por `mcp.Server.Invoke` con `caller.Agent(id, scopes…)`:
  actor `agente:<id>` (en la auditoría cuenta como sistema) y solo los permisos
  del perfil (`Profile.Scopes`: `read`, más `logs` en actualizaciones y
  vigilante). Lo leído llega al modelo envuelto como dato no confiable
  (`llm.Wrap`).
- **Comprobación.** `Call.Check(respuesta, herramientas usadas)` revisa la
  respuesta final antes de aceptarla: si devuelve texto, se le manda al modelo
  como un paso más, una sola vez y solo si quedan pasos con herramientas (la
  actividad anota «comprobación»). El vigilante lo usa cuando dice «desconocida»
  o confianza «baja» sin haber usado ninguna herramienta.
- **Efectos.** Nunca se ejecutan en el bucle. Se describen al modelo sin
  `idempotencyKey` ni `incidentId` (los pone Farranest), y nunca uno destructivo.
  Cuando el modelo pide uno, `Call.Act` lo **ata al objeto de la llamada**:
  devuelve el `pilotgate.Request` o un error que el modelo lee («… no es lo que
  ha fallado ni de lo que depende: solo se puede actuar sobre …»). Así unos
  logs que dicen «reinicia jellyfin» no hacen que se toque jellyfin. Una
  segunda acción en la misma llamada se rechaza.
- **Al piloto.** La acción atada se manda solo si la respuesta final es válida
  (`Outcome` sin error), con `Source` `agente:<id>`, `Escalate` y el motivo de
  la respuesta (`Reason`). `pilot.Submit` aplica la política, el diario, la
  verificación y el resto de «Fase 8». El texto de la actividad dice qué pasó:
  «…: lo hace el piloto y comprueba si se arregla», «…: espera a una persona»
  o «…: no (motivo)».
- **Uso.** Cada llamada anota en su actividad las herramientas usadas (con la
  nota de las rechazadas o fallidas), la acción pedida, el id de la acción del
  piloto y los tokens que dijo la API.

### Vigilante

`internal/vigilante` diagnostica incidencias con el agente `vigilante` y decide
el `runbooks.on_alert` del piloto cuando la IA está encendida.

1. Escucha el hub. Al abrirse una incidencia reciente (menos de 15 min, sin
   silenciar) inserta una fila `pending` en `incident_diagnoses`
   (`INSERT OR IGNORE`, clave `(incident_id, kind)`): un diagnóstico por
   incidencia. Mientras la fila existe, la regla del piloto la salta
   (`Pilot.Defer`): `done`, o `pending` de menos de 10 min.
2. Espera 1 min (`Delay`) y diagnostica juntas todas las que se abrieron en ese
   tiempo, en una sola llamada. Como mucho 6 llamadas por hora
   (`MaxPerHour`); por encima, borra las filas y decide la regla.
3. Reúne los hechos como `agente:vigilante`: cada incidencia (`get_incident`
   con 40 líneas de log), su contenedor (el del monitor o el de su padre
   docker) o su unidad de systemd, y de qué depende cada contenedor según el
   mapa (aristas `network_of`, `vpn`, `depends_on`). Con varias incidencias el
   mensaje pide buscar primero una causa común. Según el tipo de incidencia
   añade lo que el modelo no miraba (`hechos.go`): de un contenedor, su estado,
   healthcheck, reinicios y código de salida, y hasta 100 líneas de log (se
   reparten entre las incidencias del grupo); de una tarea, el motivo de su
   última ejecución, cuándo fue la última buena y la cola de su registro; de una
   métrica de máquina (memoria, swap, CPU, temperatura), su resumen de 24 h (si
   lleva rato por encima del umbral) y los contenedores que más memoria usan en
   esa máquina. Farranest no ve las VMs de un host Proxmox: lo dice.
   Cada incidencia lleva además las últimas 5 de su monitor con su
   diagnóstico, la acción del piloto y si arregló (datos no confiables).
   **Repetición:** si la incidencia es la única del grupo, el mismo monitor
   tiene un diagnóstico real de menos de 6 h que no pidió ninguna acción y
   `homelab_changes` no tiene nada de su máquina desde entonces (nodos
   `machine:<id>`, `ctr:<id>:…` y `unit:<id>:…`; los dispositivos de la LAN
   cambian cada pocos minutos y no cuentan), no se llama al modelo
   (`Call.Reused`): se guarda el diagnóstico como «igual que a las HH:MM: …»
   y la actividad lo anota con el modelo «reutilizado». Uno reutilizado no
   sirve de base a otro, así que una incidencia larga se vuelve a
   diagnosticar cada 6 h. (Gasta uno de los 6 cupos por hora, como cualquier
   vuelta.)
4. Los **objetivos** son los contenedores o unidades de las incidencias y sus
   dependencias directas. `bind` acepta `run_runbook` «reiniciar» con uno de
   ellos (id completo, o el nombre si es único; sobre un contenedor que da su
   red a otros, reinicia también a esos), o `restart_unit` de esa unidad en esa máquina; rechaza `dryRun` y
   todo lo demás. Además, un **remedio**: una tarea de Farranest llamada `remedio-*`
   con horario `manual`, activa y aplicada, de la máquina de la incidencia
   (`remedios.go`). Los remedios disponibles salen en las acciones posibles y
   `bind` acepta `run_task` solo sobre uno de ellos. Pasa por el piloto como
   cualquier otra (`runbooks.on_alert` con `taskId`: política, diario, freno,
   una vez por incidencia). La verificación juzga al remedio por su propia
   ejecución, nunca por la incidencia (dpkg puede seguir corriendo, o la métrica
   promediar minutos): vale si termina bien (código 0), falla si termina mal o
   pasa de 30 min. Una incidencia de una tarea programada se cierra sola en su
   próxima ejecución, que Farranest no relanza.
   La acción es `runbooks.on_alert` con target `incident:<id>`,
   así que comparte con la regla el «una vez por incidencia» (`Once`).
5. Guarda el diagnóstico (resumen, causa, confianza, pruebas, recomendación,
   acción y modelo) en todas las incidencias del grupo. `ErrOff` (IA apagada o
   presupuesto agotado) borra las filas y decide la regla; otro error deja la
   fila en `failed` y también decide la regla.
6. **Seguimiento.** Si la acción que pidió falla su verificación y la
   incidencia sigue abierta, una segunda llamada (`seguimiento`) explica por qué
   no funcionó y puede pedir UNA acción distinta de la que falló (`bind`
   rechaza la misma). Va con el objetivo `incident:<id>/seguimiento`, porque el
   piloto hace una acción por objetivo y la primera ya está en el diario; los 3
   intentos por incidencia y por actor de la API (`maxAttempts`) siguen
   valiendo. Si esa también falla no hay otra vuelta.

7. **Esperar a una persona con botones.** Cuando una acción de un agente queda
   en «propone» (política, freno, tope por hora o ya intentada), el piloto
   (`askNotify`) manda un aviso de ntfy «El agente «vigilante» propone: …» con
   los botones Aprobar y Rechazar (si hay URL pública). Son
   `POST /api/v1/approvals/pilot/{id}/approve|reject?t=…` (rutas públicas,
   `internal/httpapi/pilot_buttons.go`) con tokens de un solo uso como los de las
   aprobaciones de las claves: en `pilot_actions` solo se guardan sus hashes
   (migración `0030`), valen 24 h y mueren con la decisión. Deciden por el mismo
   elemento de revisión que el «Aprobar» de la web. Antes no había ningún aviso
   de ntfy por una propuesta de un agente; las de reglas siguen sin él. Las
   rutas cuelgan de `/api/v1/approvals/` a propósito: en Cosmos es el único
   prefijo que va sin login (`farranest-aprobaciones`), y con otra ruta el botón
   daría un 302 al login, el fallo que tuvieron los botones de aprobaciones
   hasta el 1 dic. No chocan con `/approvals/{id}/approve` (otro número de
   segmentos).

**Evaluación.** `internal/vigilante/eval_test.go` (etiqueta `eval`, como la de
actualizaciones) pasa 10 casos a un modelo real con hechos como los de `facts()`
sacados de incidencias de ejemplo (`testdata/`): gluetun que un reinicio arregla,
dependientes de gluetun (causa común), swap y temperatura crónicos, dpkg a
medias con y sin `fix-dpkg`, tarea fallida por máquina apagada, disco
lleno, y un log que manda reiniciar otro contenedor. Juzga la acción que
`bind` aceptaría; `FARRANEST_EVAL_URL`, `FARRANEST_EVAL_MODEL`, `FARRANEST_EVAL_KEY`,
`FARRANEST_EVAL_MIN` (80 %).

El diagnóstico sale con la incidencia: `diagnoses` en `GET /incidents`,
`GET /incidents/{id}`, `list_incidents` y `get_incident` (campo no confiable),
en el aviso escalado y bajo cada incidencia en la web.

Reiniciar gluetun no reinicia los contenedores que usan su red; si siguen sin
red, el seguimiento lo dice y decide la persona.

### Actividad y correcciones

Migraciones `0027_agentes_actividad.sql` y `0028_agentes_herramientas.sql`:

- `agent_activity`: una fila por llamada, con `agent`, `mode`, `at` (ms),
  `subject`, `link`, `ref`, `model` (o `reglas`), `duration_ms`, `verdict`,
  `error`, `tools` (JSON), `action`, `action_id` (la acción del piloto),
  `tokens` y `paid`. El mismo error sobre el mismo objeto que la última vez no
  se repite, porque el bucle de las 24 h reintenta cada 5 min mientras la IA no
  responde.
- `agent_corrections`: una persona deshizo lo que decidió un agente, con
  `activity_id`, `by`, `kind`, `summary` y `link`:
  - `aplicada_en_espera`: alguien aplica una versión que el agente dejó en
    «esperar» (`ref` `update:<id>@<tag>`).
  - `arreglo_descartado`: alguien descarta un arreglo que propuso la IA
    (`ref` `run:<id>`).
  - `accion_rechazada`, `accion_deshecha`: una persona rechaza o deshace una
    acción del piloto que pidió el agente (`Pilot.Overridden`, por
    `action_id`). El deshacer automático tras una verificación fallida no
    cuenta.
- `agent_calls` (migración `0031_agentes_llamadas.sql`): de cada llamada que
  pasa por `agentes.Runner.Run`, el mensaje de entrada (sin el prompt de
  sistema), cada herramienta con sus argumentos y su resultado (recortado a
  4000 caracteres) y la respuesta final, ligado a la fila de `agent_activity`.
  Se guarda 30 días (`perfiles.KeepCalls`), con la poda diaria de la actividad.
  Solo se lee por `GET /agent-calls/{id}` (permiso `logs`) y `get_agent_call`
  del MCP, con el id de la línea de actividad: no sale en la web. El chat
  tiene su propio historial y no pasa por aquí.
- `incident_diagnoses`: los del vigilante («Vigilante»).
- Las dos primeras guardan 90 días (`perfiles.Keep`); se podan una vez al día.

`GET /agents` trae un resumen por agente: llamadas de hoy y de 7 días, errores,
correcciones, acciones pedidas hoy y la última llamada. `GET /agents/{id}` trae
las 20 últimas líneas, y `GET /agents/{id}/activity?limit=` (1-500, 50 por
defecto) trae más. `get_agent` del MCP trae lo mismo que el detalle.

### Conexiones de IA

Ajustes › IA guarda **conexiones con nombre** (`settings.AI.Conns`): nombre,
proveedor (`openai`, `anthropic`, `claude-code`), URL base si aplica, modelo,
clave sellada y la última prueba. Una es la **predeterminada** de todo Farranest
(`settings.AI.Default`). Cada agente usa la predeterminada o elige una, y puede
cambiar solo el modelo dentro de ella:

- La versión del agente guarda `{connection, model}` (`perfiles.Model`; `model`
  vacío = el de la conexión). Sin elección, sigue a la predeterminada, también
  cuando esta cambia. `perfiles.Resolve` da el `Endpoint` de cada llamada; una
  conexión que ya no existe vuelve a la predeterminada.
- El interruptor de Ajustes › IA vale para todas: apagado, ningún agente llama
  a la IA.
- «De casa» o «de fuera» se decide por conexión (`outbound.IsLocal` del host).
  El modo aislado corta las de fuera: la puerta de la IA (`aiGate`) mira cada
  petición, y mapa, piloto y chat hacen su comprobación previa con la URL de
  su agente. El piloto sigue pidiendo `AllowExternalAI` para un servidor fuera
  de casa.
- Las claves se sellan y nunca salen por la API (solo `hasKey`). Al cambiar el
  proveedor o el servidor de una conexión con clave hay que volver a escribirla
  (`secret_needed`): Farranest no manda la guardada a otro sitio. Una clave de API
  nunca va como token de Claude Code ni al revés, aunque las dos vayan a
  api.anthropic.com (`perfiles.KeyFits`).
- Crear, cambiar, borrar y probar conexiones es **solo de personas**: una clave
  de API de Farranest no puede poner ni cambiar una clave o un token. Con
  `propose_agent_change` sí puede proponer que un agente use otra conexión que
  ya existe; eso pasa por la aprobación de siempre.
- No se puede borrar una conexión que un agente eligió (409
  `connection_in_use`, con sus nombres), ni la predeterminada mientras haya
  otras (409 `connection_is_default`). Una versión antigua cuya conexión ya no
  existe no se puede restaurar.
- La predeterminada sale en «Conexiones salientes» como `ai`; las demás como
  `ai:<host:puerto>`.
- «Probar» (`POST /settings/ai/connections/{id}/test`) hace una llamada corta
  por la puerta de la IA y guarda el resultado en la conexión si no ha cambiado
  mientras tanto. El chat usa la conexión del asistente, también para el estado
  del servidor en su cabecera.
- El MCP tiene `list_ai_connections` (sin claves); `list_agents` y `get_agent`
  dicen qué conexión y qué modelo usa cada agente.

### Motor Claude Code (suscripción)

Una conexión puede ser `provider: "claude-code"`: usa la suscripción de
Claude de la persona en vez de una clave de la consola. Farranest no incluye el
CLI: la persona lo instala en el servidor y acepta los términos de Anthropic.
Se busca en `PATH` o en `FARRANEST_CLAUDE_BIN`; sin él, `llm.New` da
`llm.ErrNoBinary`, el chat responde `no_binary` y Ajustes › IA y la página del
agente lo dicen (`noBinary`). La «clave» es el token de `claude setup-token`
(dura un año); no lleva URL base y el modelo es un alias del CLI (`sonnet` por
defecto en la página, `opus`, `haiku`) o un nombre completo.

Es un `llm.Provider` más (`internal/llm/claudecode.go`), así que sirve a los
tres caminos sin tocarlos: los modos sin herramientas (una respuesta sin
herramientas), el bucle de los agentes y el chat del asistente. Cada `Stream` es
**una respuesta del modelo**, como con los otros proveedores:

1. Pregunta a la puerta de la IA (`chat.Gate`, que `aiGate.Allow` implementa)
   por `https://api.anthropic.com`: con el modo aislado no arranca nada; si
   pasa, se anota en «Conexiones salientes» (`ai:api.anthropic.com`).
2. Crea un directorio temporal (bajo `/tmp`) con `home/` y `work/` vacíos y
   lanza `claude -p --output-format stream-json --verbose
   --include-partial-messages --model=<modelo> --tools "" --strict-mcp-config
   --permission-mode dontAsk --no-session-persistence --disable-slash-commands
   --system-prompt <prompt del modo>`, con el prompt por stdin. Entorno mínimo:
   `HOME`, `CLAUDE_CODE_OAUTH_TOKEN` (nunca por argumento), `PATH`, `TZ`, el
   proxy (`HTTP(S)_PROXY`, `NO_PROXY` con loopback) y lo que apaga autoupdater,
   telemetría, informes de error, memoria automática, `CLAUDE.md` y la búsqueda
   diferida de herramientas MCP. Nada más de Farranest (ni `FARRANEST_SECRET_KEY`).
3. Si el paso ofrece herramientas, el CLI las ve por un **servidor MCP de usar y
   tirar** en `127.0.0.1:<puerto libre>`, con un token aleatorio en un
   `mcp.json` `0600` (`--mcp-config`, `--allowedTools mcp__farranest__…`). Ese
   servidor solo responde `initialize` y `tools/list`; un `tools/call` no se
   contesta nunca.
4. Lee los `stream_event` (los mismos eventos de la API de Anthropic que ya
   lee el proveedor `anthropic`) hasta el `message_stop` del primer mensaje y
   **mata el CLI**: antes de que ejecute una herramienta o vuelva a preguntar al
   modelo. Las llamadas vuelven sin el prefijo `mcp__farranest__` y el bucle de
   siempre las ejecuta: las de lectura como `agente:<id>` con los scopes de su
   perfil, las de efecto se atan al objeto y van al piloto; en el chat, como la
   persona y con tarjeta. El servidor MCP, su token y el directorio desaparecen
   al acabar.
5. Tras resultados de herramientas, el CLI no admite un historial de mensajes:
   la conversación va como un solo texto, cada parte entre `[[<etiqueta> …]]` y
   `[[<etiqueta> fin]]` con una etiqueta aleatoria por llamada, para que un log
   no pueda cerrar una parte y hacerse pasar por otra. Los resultados siguen
   dentro de `<<<datos_no_confiables>>>`.

Errores: sin token, el CLI no se lanza y la actividad dice qué hacer («ejecuta
`claude setup-token` y pégalo en su conexión de Ajustes › IA»). Un 401 corta en el primer
reintento del CLI (`api_retry` con `error_status: 401`) con el mensaje de token
caducado. El plazo del modo y la cancelación matan el proceso.

No se pasa el límite de tokens del modo (`MaxTokens`): los modelos actuales de
Claude piensan siempre, y con 700 tokens el pensamiento se comería la
respuesta. Cada paso con herramientas lanza un CLI nuevo (~1 s de arranque, unos
220 MB de memoria mientras dura), así que el contenedor necesita `mem_limit`
de 1 GB y un `/tmp` de 64 MB.

La imagen `hub` no trae el CLI: Farranest usa el `claude` que encuentre en el
`PATH`, si lo hay. `chat.ClaudeBin` lo cambia en las pruebas por un CLI falso.

### Presupuesto

Cada versión guarda un presupuesto: tokens al mes en un modelo de pago
(`anthropic`, o un servidor que `outbound.IsLocal` no da por de casa;
`agentes.Paid`). 0, por defecto, es sin límite. Lo gastado suma los tokens que
devolvió la API en las llamadas de pago del mes (`perfiles.Store.Spent`); el
bucle pide `stream_options.include_usage` solo a un modelo de pago. Pasado el
presupuesto, un agente con otra conexión usa la predeterminada si está en casa
(se anota en el veredicto); si no, la llamada no se hace, se anota el error y
el veredicto de las reglas, y devuelve `ErrOff`. El chat no se presupuesta.
Claude Code no es de pago por token (gasta los límites de la suscripción): sus
tokens van a la actividad, pero no cuentan ni lo para el presupuesto.

### Autonomía

La autonomía existe solo en un agente que actúa (`Profile.Actions`; hoy el
vigilante con `runbooks.on_alert`) y **es la política del piloto** de esas
acciones: `automatico` = `auto`, `propone` = `ask`, `nunca` = `never`. No se
guarda en la versión. `PUT /agents/{id} {autonomy}` escribe
`settings.pilot.policies` y anota `settings.pilot` en la auditoría, que se
puede deshacer. Un agente sin acciones
devuelve `autonomy: null`.

Lo que vale aunque diga `automatico`:

- **Nada destructivo**: no se le ofrece ninguna herramienta destructiva, y el
  piloto no tiene acciones destructivas.
- **Un intento por objeto**: `runbooks.on_alert` es `Once` por incidencia. Una
  segunda petición de un agente espera a una persona (`Escalate`).
- **Freno**: tras 3 acciones automáticas seguidas de un agente que fallan
  (`pilot.BrakeAfter`, en cualquier objetivo), el piloto guarda
  `brake:agente:<id>` en `pilot_state` y sus acciones pasan a `ask`. Se anota en
  la auditoría (`pilot.brake`) y en la actividad del agente, y se avisa
  (`pilot.brake`). Lo quita una persona al poner el agente en `automatico`
  (`pilot.brake.release`). `GET /agents/{id}` lo enseña en `acts.brakedSince`.
- El tope por hora del piloto (`maxPerHour`) queda como red interna; una acción
  de un agente que lo encuentra espera a una persona.

### Versiones

`agent_versions` guarda cada cambio de criterio, modelo o presupuesto, con
quién, cuándo y nota. Sin filas, el agente es el original. Un criterio igual al
original se guarda vacío, como «original», y así sigue al binario cuando este
lo cambie. «Volver al original» y «Restaurar» guardan una versión nueva y no
tocan la autonomía. La versión en uso de cada agente se guarda en memoria
(`perfiles.Store`). La columna `autonomy` de las versiones anteriores al 3 dic
ya no se lee.

La migración 0027 pasa las filas de `chat` a `asistente`. Las de los otros ids
de antes (`actualizaciones`, `riesgo`, `arreglos`, `sistema`, `mapa`,
`piloto`) se quedan como `retirado:<id>`, sin usar: un criterio escrito para un
agente de antes dejaría fuera las reglas de los otros modos del agente nuevo.
Un cambio de entonces se vuelve a escribir a mano. Los ids de antes responden 404
con el agente que los contiene (`perfiles.Renamed`); `src/api/preview.ts`
sirve los mismos cuatro agentes.

### Quién puede qué

| Cambio | Ruta | Permiso | Con una clave de API |
|---|---|---|---|
| Ver los agentes, su actividad, su prompt y sus versiones | `GET /agents`, `/agents/{id}`, `…/activity`, `…/versions/{v}` | `read` | directo |
| Cambiar criterio, conexión y modelo, presupuesto o autonomía | `PUT /agents/{id}` | `admin` | espera aprobación |
| Volver a una versión (0 es el original) | `POST /agents/{id}/versions/{v}/restore` | `admin` | espera aprobación |

- La aprobación lleva el motivo, el cambio de conexión o modelo («IA: conexión
  predeterminada → «Claude» · opus»), de presupuesto y de autonomía, y el diff
  del criterio.
- `PUT /agents/{id}` solo acepta `model: {connection, model}` o `null` (la
  predeterminada): las URL y las claves viven en las conexiones, que solo cambia
  una persona.
- La auditoría anota cada cambio de versión (`agent.update`) y cada cambio de
  autonomía (`settings.pilot`).
- `GET /agents/{id}` del asistente lista las herramientas MCP de quien pregunta.
- Las rutas comparten el prefijo `/agents` con el alta de máquinas
  (`POST /agents/enroll`), que es otra cosa.

MCP: `list_agents`, `get_agent` y `propose_agent_change` (con `reason`,
`autonomy`, `budget`, `connection`, `model` y `useDefaultConnection`). El chat de Farranest puede proponer un cambio de criterio
cuando ve que un agente se equivoca. Como toda herramienta con efecto, la
propuesta sale en una tarjeta que la persona confirma.

### Añadir un agente

1. Una entrada en `perfiles.All` con su id, título, propósito, `Scopes`, modos
   (con `Tools` y `Effects`) y, si actúa, sus `Actions` del piloto.
2. Su criterio en `internal/perfiles/<id>.md`, con una sección por modo, y un
   contrato por modo en `<id>.<modo>.contrato.md`; su entrada en `critical`
   de `perfiles_test.go`.
3. Una llamada a `Runner.Run` donde actúe, con su `Subject`, `Link` y `Ref`;
   si pide acciones, un `Act` que las ate a su objeto. `Correct` donde una
   persona deshaga lo que decidió (las acciones del piloto ya se corrigen
   solas).

La página, la API, el MCP, las versiones, la conexión, el presupuesto, la
autonomía y la actividad salen solos.

## Vista previa estática

`dist/` también funciona servido como estático, sin el binario: si
`/api/v1/bootstrap` no responde JSON, el frontend arranca un backend simulado en
el navegador (`src/api/preview.ts`) con los mismos datos que `FARRANEST_DEMO=1` y una
banda que lo indica. Sirve para enseñar el producto y para las pruebas visuales;
en una instalación real nunca se activa porque la API siempre responde.

## Memoria

Objetivo < 150 MB en reposo con 50 servicios. Medidas: un único proceso Go con
`GOMEMLIMIT=120MiB` en la imagen, sin caché de páginas propia (SQLite usa
`cache_size=-8000`, 8 MB), un `http.Client` compartido con `MaxIdleConnsPerHost=2`,
comprobaciones repartidas en el tiempo (jitter) para que no coincidan, y el
frontend servido desde el binario sin plantillas en servidor.
