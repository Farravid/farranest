# Seguridad de Farranest

Farranest vigila y, en fases posteriores, actúa sobre los servicios de tu casa. Este
documento explica qué protege, de quién, dónde están las fronteras de confianza
y qué medida cubre cada riesgo. Si algo aquí no se cumple, es un fallo de
seguridad: avísanos (ver el final).

## Qué protegemos

| Activo | Por qué importa |
|---|---|
| Acceso a Docker | Quien controla el socket de Docker controla la máquina. |
| Claves de API | Un agente de IA (vía n8n o MCP) maneja Farranest casi siempre: una clave robada actúa con sus permisos. |
| Cuentas y sesiones de Farranest | Dan acceso al inventario de la red y, con la clave adecuada, a arrancar, parar y reiniciar contenedores y unidades (fase 2) y actualizar (fase 5). |
| Identidades de los agentes | La clave ed25519 de cada `farranest-agent` y la del hub. Quien tenga la del hub podría dar órdenes de la lista cerrada a los agentes; quien tenga la de un agente, enviar métricas falsas en su nombre. |
| Secretos guardados | Token de ntfy, secreto del webhook, secreto OIDC, claves de IA, secretos TOTP. |
| Inventario de la red | Qué servicios hay, en qué direcciones y si están caídos: útil para un atacante. |
| Integridad de los avisos | Un aviso falso o silenciado hace que no reacciones a una caída real. |
| Privacidad | Farranest no debe contar a terceros qué tienes ni cuándo lo usas. |

## Quién podría atacar

1. **Alguien en Internet** que llega a Farranest porque está publicado detrás del proxy.
2. **Un dispositivo comprometido de la LAN** (una bombilla, un portátil con malware).
3. **Un contenedor comprometido** en el mismo host.
4. **Contenido hostil dentro de los datos que Farranest lee**: nombres y etiquetas de
   contenedores, páginas de los servicios, notas de versión, logs. Relevante
   sobre todo para los agentes de IA que usan la API y para el chat.
5. **Un usuario de Farranest con rol de solo lectura** que intenta hacer cambios.
6. **Un agente de IA engañado** por texto hostil (un log, un nombre de
   contenedor) para que use su clave en algo que nadie pidió.

Fuera de alcance: un atacante con root en el host (ya controla todo), el
compromiso del proveedor OIDC o del proxy inverso que tú configuras, y ataques
físicos.

## Fronteras de confianza

```
Internet ─▶ [proxy HTTPS] ─▶ farranest (sin privilegios) ─▶ socket-proxy (red interna) ─▶ docker.sock   (solo GET)
                                   │                ─▶ socket-proxy-ops (red interna) ─▶ docker.sock   (solo start/stop/restart)
LAN ───────────────────────────────┘
farranest ─▶ destinos que configuras: ntfy, webhook, Open-Meteo, IA, latido   (lista en «Conexiones salientes»;
         respetan HTTP_PROXY/HTTPS_PROXY/NO_PROXY para salir por una VPN)
agente de IA ─▶ farranest   (Authorization: Bearer farranest_…, permisos sueltos)
farranest-hostscan (temporizador systemd del host, root, solo lee /proc) ─▶ /var/lib/farranest/hostscan.json ─▶ farranest (solo lectura)
farranest-scanner (fase 4, red del host, NET_RAW) ─▶ farranest   (mensajes firmados ed25519)
farranest-agent (host de Farranest, nativo) ─▶ /run/farranest/agent.sock ─▶ farranest   (permisos del sistema de ficheros + mismo saludo cifrado)
farranest-agent (otras máquinas)       ─▶ wss://…/api/v1/agent/ws ─▶ farranest   (ed25519 fijadas en los dos lados, X25519 firmado, ChaCha20-Poly1305)
```

## Medidas, una por requisito

### Cero telemetría
- Farranest no contiene ningún «call home», analítica ni comprobación de versiones.
- Todas las conexiones salientes pasan por un único registro
  (`internal/outbound`). La página **Conexiones salientes** muestra ese mismo
  registro: destino, para qué, módulo y última vez que se usó.
- **Modo aislado**: bloquea en código todos los destinos opcionales (tiempo,
  IA cuando no es de tu red, latido externo). Una petición bloqueada falla antes de abrir la conexión.
- La interfaz no carga nada de CDN: tipografía, iconos y librerías van dentro
  del binario. La CSP (`connect-src 'self'`, `font-src 'self'`…) lo impone en el
  navegador aunque alguien lo intentara.

### Autenticación y sesiones
- **Primer arranque**: mientras no hay usuarios, la API solo acepta
  `bootstrap` y el alta del administrador, que se hace en una transacción que
  comprueba que la tabla está vacía (no se puede «re-crear» el admin).
- Contraseñas con **argon2id** (64 MiB, 3 pasadas, 2 hilos, sal de 16 bytes).
  Mínimo 10 caracteres (longitud antes que reglas de símbolos, NIST 800-63B).
  Un usuario inexistente cuesta lo mismo que uno real (sin oráculo de tiempos).
- **TOTP** opcional (RFC 6238, ±30 s). El secreto TOTP se guarda cifrado.
  Configurarlo de nuevo no apaga el que está en uso hasta confirmar un código
  del nuevo; apagarlo pide la contraseña.
  Cada código sirve una vez: el mismo, u otro más antiguo dentro de la
  ventana, se rechaza.
- **Límite de intentos**: 5 fallos en 15 min por usuario *y* por IP bloquean
  1 min, luego 2, 4… hasta 1 h. Durante el bloqueo ni la contraseña correcta
  entra (lo cubren los tests).
- **Sesiones**: 256 bits aleatorios; en la base solo se guarda su SHA-256.
  Cookie `__Host-farranest_session; HttpOnly; Secure; SameSite=Strict; Path=/`.
  Caducan a los 30 días o tras 7 días sin uso. Cambiar la contraseña cierra
  las demás sesiones; cada sesión se puede cerrar a distancia.
- **CSRF**: además de `SameSite=Strict`, toda petición que cambia algo exige la
  cabecera `X-Farranest-CSRF` con el token de la sesión.
- **Permisos sueltos, un solo modelo**: `read`, `logs`, `restart`, `update`,
  `destructive`, `admin`. La web y la API los comprueban igual, en el servidor;
  cada ruta declara el que exige (tabla en `ARCHITECTURE.md`) y un 403 dice cuál
  falta. Los roles `admin` y `viewer` son solo plantillas al crear usuarios.
- **`restart` y `destructive` nunca van juntos por defecto.** Dar los dos a una
  clave o usuario exige `allowRestartWithDestructive: true`; sin él, 400. Así
  un agente que reinicia servicios no puede, además, borrarlos por error o
  porque un texto hostil se lo pida.
- **Claves de API**: `farranest_<prefijo>_<secreto>` con 256 bits de secreto; se
  guarda solo su SHA-256 y se compara en tiempo constante. El token se muestra
  una vez. Pueden caducar y registran su último uso. Van en la cabecera
  `Authorization`, no en cookies, así que no les afecta el CSRF y no lo
  necesitan; una clave nunca puede usar las rutas de cuenta (contraseña, TOTP,
  sesiones). Revocar es borrar la clave.
- **Una clave no se convierte en persona**, ni con `admin`: crear o borrar
  usuarios y claves, cambiar ajustes (`PUT /settings/…`, avisos, fuentes de
  descubrimiento, la estrategia de actualización de un contenedor), crear
  tokens de alta de agentes y deshacer desde la auditoría son solo de sesión. Si no, una clave podría crear un
  usuario y entrar con él, o desviar el tema de ntfy, y aprobar sus propias
  peticiones destructivas.
- **Auditoría por actor**: cada acción guarda `actor` (`admin` o `key:agent`) y
  `actorKind` (`user`, `apikey`, `system`).
- **OIDC** (opcional): flujo de código con PKCE (S256), `state` y `nonce`
  guardados en una cookie cifrada de 10 min; se verifica la firma del ID token.
  Los usuarios nuevos entran como `viewer`.
- **Cabecera de confianza** (Authelia/Authentik): solo se acepta si la conexión
  llega desde la IP exacta configurada del proxy. Cualquier otro origen que
  mande la cabecera es ignorado.

### Secretos en reposo
- AES-256-GCM con nonce aleatorio por valor. La clave llega por
  `FARRANEST_SECRET_KEY` o `FARRANEST_SECRET_KEY_FILE` (Docker secret); nunca se guarda en
  la base de datos.
- La API nunca devuelve un secreto: solo `hasToken`, `hasKey`, `hasSecret`.
  Los campos de secreto son de solo escritura.
- Un secreto guardado no sigue a una dirección nueva: cambiar a otro servidor
  (esquema, host o puerto) el de ntfy, el webhook, la IA, el emisor OIDC
  o Forgejo sin volver a escribir su token responde 400
  `secret_needed`. Si no, quien pudiera editar la URL recibiría el token sin
  haberlo visto nunca.
- Perder la clave significa volver a escribir los secretos; no hay puerta trasera.

### Navegador
- CSP estricta sin `unsafe-inline` ni `unsafe-eval`: `default-src 'self';
  script-src 'self'; style-src 'self'; frame-ancestors 'none'; base-uri 'none';
  object-src 'none'`. El tema se aplica con un script externo, no en línea.
- `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`,
  `Referrer-Policy: no-referrer`, `Cross-Origin-Opener-Policy: same-origin`,
  HSTS cuando las cookies son seguras.

### Contenedores y privilegios
- `farranest`: usuario 65532, `read_only: true`, `cap_drop: [ALL]`,
  `no-new-privileges`, solo escribe en `/data` y un `/tmp` en memoria. Imagen
  distroless sin shell (`base`, con glibc, por el CLI de Claude Code). El ping usa sockets ICMP sin privilegios.
- **Docker nunca se monta en `farranest`.** La lectura pasa por un proxy de socket en
  una red interna sin salida, con `POST=0`: solo puede listar contenedores,
  imágenes, redes (para el mapa), eventos y leer logs
  (`GET /containers/{id}/logs`, permiso `logs`).
- **Acciones sobre contenedores por un segundo proxy** (`socket-proxy-ops`):
  `ALLOW_START`, `ALLOW_STOP` y `ALLOW_RESTARTS` con `CONTAINERS=0` (y `POST=1`,
  porque la plantilla de tecnativa niega todo POST antes de mirar los `ALLOW_*`). No puede crear,
  borrar, hacer `exec`, `pull` ni tocar volúmenes o redes. Farranest no despliega ni
  edita composes (eso es push a Forgejo). Sin `FARRANEST_DOCKER_OPS_HOST` las
  acciones no están disponibles. Actualizar va por commits o PR en Forgejo, no
  por este proxy.
- **Servicios systemd sin dar privilegios al contenedor**: `farranest hostscan` corre
  en el host desde un temporizador (`deploy/systemd/`), como root solo para leer
  `/proc/*/fd`, con `ProtectSystem=strict`, `NoNewPrivileges`, sin red salvo
  sockets UNIX y con `CapabilityBoundingSet=CAP_DAC_READ_SEARCH CAP_SYS_PTRACE`.
  Escribe un JSON de solo lectura que el contenedor monta `:ro`. El contenedor no
  ve `/proc` del host, ni D-Bus, ni gana capacidades. Un informe de más de una
  hora se rechaza.
- El Caddyfile se monta en solo lectura; Farranest lo analiza, nunca lo ejecuta ni
  lo escribe.
- `farranest-scanner` (fase 4) es el único proceso con `NET_RAW/NET_ADMIN` y no tiene
  Docker ni base de datos.
- `farranest-agent` nativo (`deploy/systemd/farranest-agent.service`): usuario propio sin
  login, `NoNewPrivileges`, `ProtectSystem=strict`, `ProtectHome`, `PrivateTmp`,
  solo escribe en `/var/lib/farranest-agent`. Capacidades: `CAP_DAC_READ_SEARCH` y
  `CAP_SYS_PTRACE`, únicamente para leer `/proc/<pid>/fd` y saber qué unidad
  escucha en cada puerto y qué contenedor o unidad tiene cada conexión hacia
  internet (mapa del homelab, «Salida a internet»); la llamada `ptrace` y `process_vm_readv/writev` están
  prohibidas por filtro de syscalls. Grupo `systemd-journal` para leer logs.
  **No** está en el grupo `docker`: en otras máquinas lee Docker por un proxy
  publicado solo en `127.0.0.1`.

### Agentes (fase 2)
- **Identidad**: cada agente genera su par **ed25519** y lo guarda con modo
  0600. El hub tiene el suyo, sellado en la base de datos con
  `FARRANEST_SECRET_KEY`. Cada lado **fija** la clave del otro: un hub con otra
  clave es rechazado por el agente, y para el hub un agente con otra clave es
  una máquina distinta, que queda pendiente de aprobación (no hereda la
  confianza de la anterior).
- **Canal**: intercambio **X25519 efímero firmado** con ed25519 por los dos
  lados, claves de sesión con HKDF-SHA256 y tramas **ChaCha20-Poly1305** con
  contador: una trama alterada, repetida o fuera de orden es un error de sesión. Va
  cifrado aunque Caddy ya ponga TLS, para que un proxy intermedio no lea logs.
- **Alta**: un **token de un solo uso** que caduca en 24 h (se guarda su
  SHA-256). Sin token, el agente queda **pendiente** con su huella y no puede
  enviar datos ni recibir órdenes hasta que una persona lo aprueba. Confiar en
  una máquina es de lo poco que pide aprobación (principio «Farranest se configura
  solo»).
- **Socket local**: en el host de Farranest el agente se empareja por
  `/run/farranest/agent.sock` sin token. La confianza la da el sistema de ficheros:
  carpeta `2770` con dueño 65532 (Farranest) y grupo `farranest-agent`. Quien pueda abrir
  el socket se trata como «este host»: no añadas nadie más a ese grupo.
  Además, el hub mira quién llama (`SO_PEERCRED`) y rechaza a root: el agente
  nativo nunca corre como root, y `farranest-scanner` (root sin capacidades) comparte
  la carpeta y su grupo para llegar a `scanner.sock`.
- **Órdenes cerradas**: el hub solo puede pedir `containers.{start,stop,restart,
  logs,stats}`, `units.{status,logs,restart}` y
  `compose.{read,write,restore,forget,up}`. El agente rechaza cualquier otro
  nombre y no ejecuta shell ni programas elegidos por el hub: solo `journalctl`
  y `docker compose`/`docker image tag`, con argumentos fijos y nombres
  validados (contenedor, unidad, proyecto y servicio de compose).
- **Composes de apps de terceros (fase 5)**: solo en las carpetas de
  `compose.roots` de `agent.yml` (vacío por defecto: rechazado). Dentro de
  ellas, solo ficheros de compose (`compose*.yml`, `docker-compose*.yml`) y de
  entorno (`.env*`, `*.env`), tras resolver enlaces simbólicos, y como mucho
  256 KiB. `compose.write` solo escribe si el fichero sigue como el hub lo
  leyó y guarda una copia para `compose.restore`, que no pisa un fichero que
  alguien cambió después. `compose.read` devuelve el contenido entero, también
  los secretos de los `.env`: el hub los tapa antes de enseñárselos a la IA.
  **Cuidado**: `compose.up` necesita el grupo `docker`, que equivale a root en
  esa máquina, y un compose que el hub puede reescribir puede montar el disco
  o pedir `privileged`. Con `compose.roots`, un hub comprometido (o su clave)
  es root en esa máquina: el dueño lo acepta al darle el grupo `docker`, como
  antes a WUD.
- **Reinicios de systemd en dos llaves**: el agente solo reinicia unidades de
  `units.restartable` en su `agent.yml`, que el hub no puede cambiar, y la regla
  de polkit (`farranest-agent polkit`, generada de esa misma lista) solo concede
  `restart` de esas unidades al usuario `farranest-agent`. Un hub comprometido no
  gana más poder del que el dueño del host concedió (en una máquina con
  `compose.roots` y el grupo `docker`, eso ya es root: ver arriba).
- **Logs** de contenedores y del journal son **datos no confiables**: se
  muestran como texto plano, se recortan y van marcados `untrusted` en la API.

### API, MCP y runbooks (fase 3)

- **Una sola puerta.** MCP y los runbooks no tienen acceso propio al sistema:
  todo pasa por `Server.Do`, que aplica los mismos permisos, la misma auditoría,
  la misma idempotencia y las mismas aprobaciones que una petición HTTP. Una
  clave revocada o caducada deja de funcionar al momento, también a mitad de un
  runbook.
- **MCP.** Autenticación con la clave Bearer; cada clave solo ve las herramientas
  de sus permisos, y una herramienta que no ve responde como si no existiera.
  Las sesiones MCP van ligadas a la clave que las abrió. Se comprueba `Origin`
  contra la URL pública de Farranest, no contra `Host`, que en un DNS rebinding
  es el del atacante; sin `Origin` (clientes que no son navegador) pasa. Los campos que vienen de los servicios
  (logs, nombres, mensajes) se marcan en `_meta.untrusted`.
- **Sin shell.** No existe ninguna herramienta, paso de runbook ni orden del
  agente que ejecute comandos arbitrarios (el agente solo lanza `journalctl` y
  `docker compose` con argumentos fijos). El único runbook, `reiniciar`, tiene
  pasos cerrados (mantenimiento, reinicio, espera, comprobación) y su único
  parámetro es un contenedor del inventario; nunca borra.
- **Lo destructivo lo aprueba una persona.** Una clave que pide algo
  `destructive` recibe una aprobación pendiente (24 h). Al aprobar se vuelve a
  comprobar que la clave existe, no ha caducado y conserva el permiso. El
  webhook de la petición no lleva los enlaces de aprobación, así que un agente no
  puede aprobarse a sí mismo; una clave nunca puede aprobar.
- **Tareas sin aprobación (riesgo aceptado).** Una clave con
  `admin` crea y cambia tareas directamente, y su script corre como root en
  las máquinas con `--tasks`: esa clave es root en ellas. Solo esperan a una
  persona el borrado y un plan de copia que puede borrar copias. Mitigación:
  cada guardado es una versión restaurable y queda en la auditoría, y los
  agentes de IA de Farranest no pueden tocar tareas (sus únicos efectos son
  `run_runbook` y `restart_unit`).
- **Majors sin aprobación (riesgo aceptado).** Un cambio mayor
  cuyas notas leyó la IA se actualiza solo aunque traiga cambios
  incompatibles; lo para la revisión «antes» del agente de actualizaciones solo
  si cambiaría los datos sin vuelta atrás. Las notas son texto de terceros y
  pueden inclinar ese veredicto. Mitigación: la verificación y la vuelta atrás
  de siempre, la copia nocturna de los datos, y una clave sigue sin poder
  aplicar un major que la IA no dio por seguro. El «arreglo» automático sigue
  limitado a variables de entorno: un `command`, un volumen o una capacidad
  escritos a partir de esas notas podrían borrar o sacar datos.
- **Botones de ntfy.** Cada botón es un enlace de un solo uso (token aleatorio,
  guardado como SHA-256, comparado en tiempo constante, borrado al decidir).
  Riesgo aceptado: quien lea el tema de ntfy puede aprobar. Mitigación: tema
  privado con token, caducidad de 24 h y auditoría «aprobado por ntfy».
- **Poda.** Un tercer proxy de socket solo permite podar imágenes colgantes y la
  caché de compilación. Los volúmenes no se podan nunca desde Farranest.
- **Bucle de autoarreglo acotado.** Solo cuentan acciones reversibles; como
  máximo 3 intentos por incidencia y actor (una ejecución de runbook es uno);
  si no se resuelve, escala a la persona. Una clave que no indica la incidencia
  cuenta contra la abierta de lo que toca. Las acciones de personas no cuentan
  como intentos.
- **OpenAPI es público.** Describe la API, no da acceso: todas las operaciones
  salvo las públicas de siempre (estado, push, scripts del agente) exigen
  sesión o clave.

### Escáner de red (fase 4)

- **Proceso aparte con el mínimo poder**: `farranest-scanner` solo tiene `NET_RAW`
  (barrido ARP por `AF_PACKET` y ping ICMP), `network_mode: host`, sistema de
  ficheros de solo lectura, `cap_drop: ALL`, `no-new-privileges`; sin socket de
  Docker, sin base de datos y sin secretos. El contenedor de Farranest sigue sin
  capacidades de red: nunca ve la red del host.
- **Canal**: el mismo protocolo cifrado y autenticado que los agentes, por un
  socket Unix propio (`scanner.sock`). Ese socket solo acepta el rol
  `scanner`, y el de agentes rechaza ese rol y, por credenciales del socket,
  a root, que es el usuario del contenedor del escáner: un escáner no puede
  hacerse pasar por una máquina ni recibir órdenes de contenedores. Su única orden es
  `scan.now`.
- **Nada sale de casa**: la base OUI va empaquetada; el DNS inverso usa el
  servidor que configures (normalmente tu router).
- **Datos no confiables**: nombres mDNS/NetBIOS/DNS y fabricante los pone el
  propio dispositivo: la web los muestra como texto y MCP los marca en
  `_meta.untrusted`.
- **Límite de barrido**: solo redes privadas y como mucho 4 096 direcciones, para
  que un ajuste equivocado no convierta a Farranest en un escáner de Internet.
- **Riesgo aceptado**: un dispositivo puede falsificar su MAC y su nombre; Farranest
  detecta dispositivos nuevos, no autentica la red. Para eso, 802.1X o una red
  de invitados.

### Actualizaciones (fase 5)

- **Git es la fuente de verdad**: con el compose en Forgejo, Farranest solo hace
  commits o PR; no escribe en el host. El token de Forgejo se guarda cifrado y
  basta con escritura en los repos de los stacks.
- **Actualizar en el sitio es opcional y está aislado**: el proxy
  `socket-proxy-updater` (crear y recrear contenedores, bajar imágenes) equivale
  a root en el host, por eso va en un perfil que hay que activar a propósito y
  solo se usa con *En el sitio* encendido. Sin él, Farranest no puede crear
  contenedores.
- **Lo fijado no se toca**: un digest `@sha256` en el compose o la estrategia
  `pinned` excluyen el contenedor.
- **Notas de versión y IA**: las notas son datos no confiables; van delimitadas,
  el prompt es fijo, la respuesta se valida contra un esquema y la IA solo puede
  subir el riesgo. Ninguna salida de la IA desencadena una acción.
- **Lo arriesgado lo aprueba una persona**: majors y riesgo medio o alto pedidos
  por una clave quedan pendientes, como lo destructivo.
- **Registros**: consultarlos es una conexión saliente que la persona activa;
  credenciales cifradas; un 429 no es un aviso.

### Chat con IA (fase 6)

- **Los permisos de quien chatea, ni uno más**: el chat usa las herramientas del
  MCP filtradas por los permisos del usuario y las ejecuta como él, por la misma
  puerta que la API (permisos, auditoría, idempotencia). Un usuario de solo
  lectura no tiene herramientas que cambien nada. Las rutas del chat son solo
  para sesiones de persona con CSRF; una clave de API usa el MCP.
- **Nada con efecto sin la persona**: la IA solo propone; Farranest escribe la
  tarjeta a partir de la herramienta y sus argumentos (no del texto de la IA) y
  ejecuta únicamente al confirmar. La auditoría dice `sam (chat IA)`.
- **Inyección de prompt**: el mensaje de sistema es fijo y no lleva datos de
  fuera; los resultados de herramientas van en bloques
  `<<<datos_no_confiables>>>` de los que Farranest quita cualquier marca igual; la
  tarjeta avisa si la propuesta llega después de leer datos no confiables. El
  texto de la IA se muestra sin HTML ni enlaces.
- **Historial**: en la base de datos de Farranest, por usuario; solo sale hacia el
  proveedor de IA configurado durante la conversación.
- **Arreglos de actualizaciones**: el compose y los `.env` llegan a la IA con los
  secretos tapados; su respuesta se valida (cada cambio debe encajar una sola
  vez, sin tocar líneas tapadas ni reintroducir `‹oculto›`, solo variables
  nuevas) y se aplica solo como PR que fusiona una persona.
- **Autodetección**: Farranest solo activa sola una IA de tu red; usar un proveedor
  externo exige poner su clave. El modo aislado corta la IA de internet, no la
  local.
- **Conexiones de IA**: «de casa» o «de fuera» se decide por conexión, y el
  modo aislado y `allowExternalAI` del piloto se aplican a la de cada agente.
  Crear, cambiar, borrar y probar conexiones es solo de personas: una clave de
  API de Farranest no puede poner ni cambiar una clave o un token, ni crear una
  conexión con clave. Sí puede proponer que un agente use otra conexión que ya
  existe (`propose_agent_change`), y eso espera aprobación. Las claves de las
  conexiones nunca salen por la API ni por el MCP (solo `hasKey`).
- **Motor Claude Code (suscripción)**: Farranest lanza el CLI oficial de Claude Code
  dentro de su contenedor para una sola respuesta del modelo y lo mata al
  acabar el mensaje (ARCHITECTURE.md, «Motor Claude Code»).
  - El token de `claude setup-token` se guarda en su conexión de Ajustes › IA y
    se sella como las claves de los modelos,
    nunca sale por la API (`hasKey`), solo lo escribe una persona (una clave de
    API no puede ponerlo) y llega al CLI por la variable
    `CLAUDE_CODE_OAUTH_TOKEN`, no por argumento (no se ve en `ps`).
  - El CLI no tiene herramientas propias (`--tools ""`, `dontAsk`, sin MCP
    salvo el de la llamada): no lee ficheros, no ejecuta órdenes, no navega.
    Las herramientas de Farranest las ve por un servidor MCP en loopback con token
    de un solo uso que solo las lista; las ejecuta el bucle de siempre, con la
    identidad del agente o de la persona, y lo que cambia algo va al piloto o a
    la tarjeta. Aunque el CLI quisiera ejecutar una, ese servidor no la ejecuta.
  - HOME y directorio de trabajo vacíos y temporales, borrados al acabar;
    entorno mínimo sin los secretos de Farranest; sin autoupdater, telemetría ni
    informes de error; plazo y cancelación matan el proceso.
  - Sale a api.anthropic.com, por el proxy de Farranest si lo hay: el modo aislado
    lo corta antes de lanzarlo, y el piloto pide `allowExternalAI`.

### Mapa del homelab (fase 7)

- **Las variables de entorno no salen de la máquina enteras**: el colector (en
  el agente, o en el hub para su host) solo envía las que nombran otro host
  (`*_HOST`, `*_URL`, `REDIS`, `MQTT`…), nunca claves con `PASS`, `SECRET`,
  `TOKEN`, `KEY`, `AUTH`, `SALT`, `PRIVATE`, `CREDENTIAL`, `COOKIE` o `SESSION`,
  y de su valor solo queda `scheme://host:puerto` (sin usuario, contraseña,
  ruta ni consulta).
- **Leer redes de Docker** se añade al proxy de solo lectura (`NETWORKS: 1`);
  sigue sin poder crear ni cambiar nada.
- **La IA solo sugiere**: recibe un resumen de nodos como datos no confiables;
  su respuesta se valida (ids existentes, sin duplicar hechos, confianza 0–1,
  textos acotados) y se dibuja como deducción. Nunca se convierte sola en
  dependencia de Disponibilidad ni dispara acciones; solo una persona la
  confirma.
- **Para agentes**: el mapa por la API y el MCP pide `read`; nombres, etiquetas
  y textos de la IA van marcados como no confiables. Fijar posiciones,
  recalcular con IA y confirmar o descartar deducciones piden `admin`.

### Piloto automático (fase 8)

- **Solo lo reversible actúa solo**: las siete acciones del piloto se pueden
  deshacer o se deshacen solas (las actualizaciones vuelven atrás). Borrar o
  abrir conexiones nuevas no forma parte del piloto. Archivar sustituye a
  borrar. La única ruta destructiva que usa es para deshacer lo que él mismo
  añadió (quitar un servicio que incorporó).
- **Por la misma puerta**: actúa por `caller.Doer` como `sistema`, con los
  permisos mínimos de cada acción, y deja su razonamiento en la auditoría con el
  actor `piloto`.
- **Límites que no se mueven solos**: tope por hora (al llegar, para y avisa),
  pausa general y etiqueta `farranest.pilot=off`. `PUT /api/v1/pilot` es solo para
  personas con `admin` y lo comprueba dos veces (ruta de persona y el propio
  manejador); el MCP no tiene ninguna herramienta que lo cambie.
- **IA**: solo sugiere nombres, iconos y grupos, que se validan contra listas
  cerradas; nunca elige la acción. Recibe los datos en un bloque no confiable.
  Solo se usa si el servidor está en la red local, salvo que la persona permita
  uno externo.
- **Verificación y vuelta atrás**: cada acción se comprueba (un umbral relajado,
  24 h después); si falla, se deshace y se avisa por ntfy.

### Avisos fiables
- Un fallo puntual no avisa: hace falta confirmarlo con N fallos seguidos.
- Si Farranest pierde su propia red, sus comprobaciones fallidas no cuentan y se
  envía un único aviso sobre Farranest, no uno por servicio.
- Una página de login de un proxy (Authelia, Authentik, Cloudflare Access,
  oauth2-proxy…) o una redirección a otro dominio **no** cuentan como «responde».
- Latido opcional a una URL externa para enterarte si Farranest deja de funcionar.
- Un contenedor parado, en bucle de reinicios u `OOMKilled` falla aunque no
  tenga healthcheck; un push que no llega en `interval + grace` cuenta como un
  fallo más de la confirmación. Así el latido del propio agente de IA vigila
  que el agente siga vivo.
- **Webhook firmado**: `X-Farranest-Signature: sha256=<HMAC-SHA256 del cuerpo>` con el
  secreto que configuras y `X-Farranest-Event-Id` estable entre reintentos.

### Cambios con efecto
- Toda acción que cambia algo queda en el **registro de auditoría** con quién,
  cuándo y qué. Las que se pueden deshacer guardan una instantánea del estado
  anterior; «Deshacer» la restaura y deja constancia. Cada entrada se deshace
  una sola vez aunque se pulse dos veces. Los ajustes guardan la instantánea
  entera, así que se deshacen del último cambio al primero: deshacer uno con
  cambios de ajustes más recientes responde 409 `superseded` en vez de
  borrarlos. Deshacer es solo de una persona con sesión.
- Borrar una comprobación es un borrado lógico durante 30 días, así que
  deshacerlo recupera también su historial.

### Datos no confiables (agentes y chat con IA)
Nombres de contenedor, etiquetas, cuerpos HTTP, notas de versión y logs se
tratan como datos. Farranest nunca los interpreta como instrucciones; los mensajes
de estado que muestra están escritos por Farranest, no copiados de la respuesta.
Lo que Farranest entrega a un agente lo dice explícitamente: el webhook y
`GET /incidents/{id}` llevan `untrusted: ["logTail", "lastChecks[].message",
"summary", "service.name", "monitor.name", "monitor.target"]`, y
`/containers/{name}/logs` responde `untrusted: true`. Las líneas de log se
recortan a 500 caracteres. Un agente debe tratar esos campos como texto, nunca
como órdenes; la defensa de fondo son los permisos: una clave sin `destructive`
no puede borrar nada por mucho que un log se lo pida. En el chat, además, nada
con efecto se ejecuta sin que la persona pulse «Confirmar» (ver «Chat con IA»).

## Riesgos conocidos y aceptados

- **HTTP sin TLS**: con `FARRANEST_COOKIE_SECURE=false` la cookie viaja en claro. Es
  solo para pruebas en la LAN; la interfaz avisa si detecta HTTP.
- **Enlaces push**: el token de 144 bits en la URL es la credencial. Trátalo
  como una contraseña; puedes regenerarlo borrando y creando la comprobación.
- **Modo demo**: usa la contraseña conocida `farranest-demo` y la clave conocida
  `farranest_hermes01_demo-hermes-key`. No lo expongas.
- **Socket local del agente**: cualquier proceso del host con el grupo
  `farranest-agent` que no sea root puede presentarse como «este host» (root con
  sus capacidades también, cambiando de usuario). Es el mismo límite que ya
  tiene root sobre la máquina; mantén ese grupo vacío. `farranest-scanner` está en
  ese grupo porque comparte `/run/farranest`: puede borrar o sustituir
  `agent.sock` (el agente fija la clave del hub, así que solo lo dejaría sin
  conexión), aunque no hablar por él. Con Docker en `userns-remap` el root del
  contenedor no es el uid 0 y esta comprobación no lo reconoce.
- **`CAP_SYS_PTRACE` en el agente nativo**: necesaria para ver qué proceso
  escucha en cada puerto. La llamada `ptrace` está bloqueada por filtro de
  syscalls; si no quieres esa capacidad, quítala de la unidad y perderás solo
  la relación puerto → unidad y saber qué conexión hacia internet es de quién.
- **Conexiones hacia internet**: el agente lee cada 15 s las tablas de sockets
  (`/proc/<pid>/net/{tcp,tcp6,udp,udp6}`) y anota solo las conexiones a
  direcciones públicas: dirección y puerto remotos, protocolo y dueño
  (contenedor, unidad o nombre de proceso). Nunca lee contenido del tráfico ni
  anota destinos de la LAN, Tailscale, Docker o localhost. El hub lo guarda 7
  días en `egress_flows` y no lo manda a ningún sitio.
- **Token de alta en `agent.yml`**: queda en claro hasta que el hub acepta la
  máquina y no sirve después (un solo uso). El fichero es `0640 root:farranest-agent`.
- **CLI de Claude Code**: la imagen no lo trae; si pones un binario `claude` en
  el `PATH`, corre como el usuario de Farranest, en el mismo contenedor, con el
  token en su entorno. Su red no está encerrada: el encierro son sus flags (sin
  herramientas, sin ajustes de usuario ni de proyecto) y que Farranest lo mata en
  cuanto termina el mensaje. El token es para uso individual de quien lo
  generó: no lo uses para dar servicio a otras personas.
- **Proxy de salida**: si `HTTPS_PROXY` apunta a un proxy con usuario y
  contraseña, viajan en la variable de entorno; la página de conexiones
  salientes muestra solo `host:puerto`.

## Cómo informar de un fallo

No abras un issue público. Escribe a los mantenedores con los pasos para
reproducirlo y la versión (`farranest version`). Respondemos en 7 días y
publicamos el aviso cuando haya parche.
