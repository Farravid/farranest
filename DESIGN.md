# Diseño de Farranest

Farranest es una herramienta de operación: el usuario entra para saber si algo va
mal y, si va mal, para arreglarlo. La interfaz se juzga por lo rápido que
responde a «¿está todo bien?» y por lo poco que molesta cuando sí lo está.

**Escena de uso.** Dos escenas reales: (1) por la noche, en el escritorio de
casa, revisando el homelab con calma; (2) en el móvil, fuera de casa, al abrir
un aviso de ntfy. Las dos piden tema oscuro por defecto, texto grande para
datos y la respuesta en la primera pantalla sin desplazarse.

## Qué tomamos de cada referencia

| Referencia | Qué tomamos | Por qué |
|---|---|---|
| Linear | Densidad tranquila: filas de 36–40 px, un solo peso de texto por nivel, gris para lo secundario, sin bordes donde basta el espaciado. Atajos visibles en menús. | Muchos elementos en pantalla sin ruido. |
| Vercel | Listas de recursos con estado a la izquierda, nombre, metadato en gris y acción al final de la fila; el estado como punto, no como fondo de color. | El ojo recorre una columna de puntos y encuentra el rojo. |
| Tailscale admin | Una tabla por recurso con filtros arriba y conteos por estado en las pestañas («Todos 23 · Caídos 1»). Detalle en página propia, no en modal. | Filtrar por estado es la pregunta más frecuente. |
| Raycast | Paleta de comandos con grupos (Servicios, Monitores, Acciones, Ir a), resultados con icono y atajo, navegación solo con teclado, Enter ejecuta, Esc cierra. | Llegar a cualquier cosa en dos pulsaciones. |
| Grafana | Gráficas con eje de tiempo legible, tooltip con valor y hora exacta, línea de umbral; rangos predefinidos (24 h, 7 d, 30 d, 1 año). | Leer una caída concreta, no una mancha. |
| Beszel | Gráficas compactas de una sola serie con área suave y sin rejilla densa; tarjetas por máquina con CPU/RAM/disco en barras finas. | Mucha información en poco alto. |
| Homarr / Homepage | Agrupar servicios por secciones con iconos reconocibles y abrir el servicio con un clic. | Es el uso diario del panel de inicio. |

### Qué echan en falta sus usuarios (y cómo lo resolvemos)

Fuentes: peticiones más votadas en los repositorios de cada proyecto
(consultadas el 27-11-2026; Reddit bloquea las consultas automáticas, así que se
usaron los temas equivalentes de GitHub).

| Herramienta | Queja (votos / nº) | Respuesta de Farranest |
|---|---|---|
| Uptime Kuma | API pública (714, #118) | Toda la UI usa la API v1 documentada en `ARCHITECTURE.md`. |
| Uptime Kuma | Usuarios y OIDC (347 #128, 183 #553) | Roles admin/lector, OIDC y cabecera de proxy desde la fase 1. |
| Uptime Kuma | Rango configurable de la barra de latidos (303, #1888) | Rango 24 h / 7 d / 30 d / 1 año en el detalle, con agregados guardados. |
| Uptime Kuma | Pausas programadas y mantenimiento visible (146 #191, 107 #2389) | Ventanas de mantenimiento con recurrencia, visibles en la lista. |
| Uptime Kuma | Configurar monitores por fichero (92, #1354) | Etiquetas Docker `farranest.*` y descubrimiento automático. |
| What's Up Docker | Botón «Actualizar» (38, #210) y uso de socket proxy (13, #317) | Fase 4 con confirmación y reversión; el proxy de socket es obligatorio desde ya. |
| What's Up Docker | Panel en el móvil (10, #958) | Móvil como uso principal: navegación inferior y tarjetas a una columna. |
| What's Up Docker | Falsos avisos de actualización con tags idénticos; compose reescrito como root | Comparar por digest (fase 4); Farranest nunca escribe ficheros fuera de `/data`. |
| Beszel | Agrupar y etiquetar sistemas (29, #87) | Grupos y etiquetas comunes para servicios, monitores y máquinas. |
| Beszel | Avisos por contenedor y servicios systemd (25 #716, 25 #1813) | Monitor de tipo «salud del contenedor» ya en la fase 1. |
| Homepage | Todo en YAML, sin editor | Todo se edita en la UI; las etiquetas son opcionales. |
| Homarr | Interfaz móvil dedicada | Diseño móvil propio, no una versión encogida. |
| WatchYourLAN | Dependencias online y DNS 8.8.8.8 fijo | Cero conexiones no configuradas; página «Conexiones salientes». |
| WatchYourLAN | Base OUI desactualizada | Base OUI empaquetada y regenerada en cada versión (fase 3). |

## Dirección

- **Producto.** Un panel autoalojado con el que una persona vigila y mantiene su
  homelab: servicios, máquinas, red, actualizaciones y lo que el piloto hace solo.
- **Carácter.** Tranquilo, exacto, de guardia nocturna.
- **Mundo.** La sala de guardia de un farranest de noche: instrumentos, cuaderno de
  bitácora y un haz que barre la oscuridad. De ahí salen los neutros en tinta
  azul noche y el acento azul farranest.
- **Momentos.** La barra de latidos y la gráfica de latencia de Disponibilidad, y
  el mapa del Homelab. Ahí el color de estado se usa con riqueza; el resto de la
  interfaz es casi monocromo.
- **Firma.** El punto de estado con forma propia para cada estado y su destello,
  como el haz del farranest, cuando un servicio cambia. Solo aparece para decir estado.

## Principios

1. **El estado manda.** Los colores de estado solo aparecen para decir el
   estado. Nada decorativo es verde, ámbar o rojo.
2. **Un acento.** Azul farranest, solo para la acción principal, la selección actual
   y el foco. Los botones repetidos en filas de lista («Aprobar», «Actualizar»)
   son secundarios: el acento queda para la acción principal de la página.
3. **Calma cuando todo va bien.** Si todo está en marcha, la pantalla es casi
   monocroma. Un problema destaca porque es lo único con color.
4. **Explicar en lenguaje de persona.** «No responde desde hace 12 min» en
   lugar de «ECONNREFUSED». El detalle técnico está, pero debajo.
5. **Ninguna acción sorprende.** Lo que cambia algo pide confirmación, queda en
   la auditoría y ofrece «Deshacer» en el aviso que aparece.

## Tokens

Definidos en `src/styles/tokens.css` como variables CSS. Colores en OKLCH; los
neutros llevan un poco del tono del acento (azul noche) para que el gris no
parezca sucio.

Las mezclas con `transparent` se hacen con `color-mix(in srgb, …)`: en OKLCH el
tono de `transparent` queda en `none`, se pinta con tono 0 y tiñe de rojo la
barra superior.

### Color — tema oscuro (por defecto)

| Token | Valor | Uso |
|---|---|---|
| `--bg` | `oklch(0.165 0.012 255)` | Fondo de la aplicación |
| `--bg-sunken` | `oklch(0.145 0.012 255)` | Barra lateral, zonas hundidas |
| `--surface` | `oklch(0.2 0.013 255)` | Paneles y tarjetas |
| `--surface-2` | `oklch(0.235 0.014 255)` | Hover, campos |
| `--line` | `oklch(0.28 0.014 255)` | Separadores |
| `--line-strong` | `oklch(0.36 0.016 255)` | Bordes de campos |
| `--text` | `oklch(0.95 0.005 255)` | Texto principal (15.8:1 sobre `--bg`) |
| `--text-2` | `oklch(0.75 0.012 255)` | Secundario (8.2:1) |
| `--text-3` | `oklch(0.62 0.014 255)` | Terciario, solo ≥12 px (5.1:1) |
| `--accent` | `oklch(0.72 0.13 235)` | Acento |
| `--accent-strong` | `oklch(0.64 0.14 238)` | Botón primario (texto `--on-accent`) |
| `--on-accent` | `oklch(0.16 0.03 240)` | Texto sobre el acento |

### Color — tema claro

| Token | Valor |
|---|---|
| `--bg` | `oklch(0.985 0.003 255)` |
| `--bg-sunken` | `oklch(0.965 0.005 255)` |
| `--surface` | `oklch(1 0 0)` |
| `--surface-2` | `oklch(0.955 0.006 255)` |
| `--line` | `oklch(0.91 0.008 255)` |
| `--line-strong` | `oklch(0.84 0.01 255)` |
| `--text` | `oklch(0.2 0.015 255)` |
| `--text-2` | `oklch(0.42 0.015 255)` |
| `--text-3` | `oklch(0.52 0.015 255)` (4.7:1) |
| `--accent` | `oklch(0.52 0.15 240)` |
| `--accent-strong` | `oklch(0.5 0.16 242)` |
| `--on-accent` | `oklch(0.99 0 0)` |

### Estados (reservados)

| Estado | Oscuro | Claro | Forma además del color |
|---|---|---|---|
| ok (`--ok`) | `oklch(0.74 0.15 152)` | `oklch(0.52 0.14 152)` | punto lleno |
| degradado (`--warn`) | `oklch(0.8 0.14 78)` | `oklch(0.58 0.13 70)` | punto con medio anillo |
| caído (`--down`) | `oklch(0.68 0.19 25)` | `oklch(0.54 0.2 27)` | punto con anillo y pulso suave |
| desconocido (`--unknown`) | `oklch(0.6 0.015 255)` | `oklch(0.6 0.015 255)` | punto hueco |
| mantenimiento (`--maint`) | `oklch(0.7 0.08 290)` | `oklch(0.5 0.1 290)` | punto con raya |

Cada estado lleva siempre su texto o su forma: el color nunca es la única
señal (daltonismo). Cada uno tiene una variante `-soft` (12 % de opacidad) para
el fondo de una insignia, nunca para fondos de tarjetas.

### Tipografía

Una familia: **Geist** (variable, empaquetada). **Geist Mono** solo para datos
que se copian o comparan carácter a carácter: URLs, IP, puertos, digests,
fragmentos de configuración. Todas las cifras con `font-variant-numeric:
tabular-nums`.

| Token | Tamaño / alto de línea | Peso | Uso |
|---|---|---|---|
| `--text-xs` | 12 / 16 | 500 | Etiquetas de ejes, insignias |
| `--text-sm` | 13 / 18 | 400 | Metadatos, celdas secundarias |
| `--text-base` | 14 / 20 | 400 | Texto de interfaz |
| `--text-md` | 16 / 24 | 500 | Títulos de panel |
| `--text-lg` | 20 / 28 | 500 | Título de página |
| `--text-xl` | 24 / 32 | 500 | Cifras destacadas |
| `--text-2xl` | 30 / 36 | 500 | Pantallas de alta y acceso |

Escala de razón ~1.2, fija en rem (no fluida). Interletraje −0.01 em solo en
≥20 px; el texto pequeño va a 0.

Dos pesos, 400 y 500. El 600 queda solo para el nombre «Farranest» del logotipo. La
jerarquía sale del tamaño y del color, no del peso. Sin mayúsculas con tracking
ni cursiva para destacar.

**Texto.** Títulos, etiquetas, botones, pistas de campo y frases sueltas van sin
punto final. Solo los textos de varias frases lo conservan, y los que se pintan
seguidos de otro texto (`homelab.aiOff` con su enlace, `public.footer`,
`chat.off.*`, `ai.testOk`, `outbound.proxyNote` + `outbound.footer`). Nada de
signos de exclamación.

### Iconos

Lucide, trazo 1.5 para todos (fijado una vez con `LucideProvider` en
`main.tsx`; no se pasa `strokeWidth` a mano). Tamaños: 18 px en navegación y
botones de icono, 16 px en el resto, 12 px solo dentro de insignias. Toman el
color del texto que acompañan.

- La IA no lleva destellos ✨: el asistente usa `MessageSquare` y lo que deduce
  o propone la IA usa `Bot`.
- Los servicios de Inicio llevan su logo real, en sus colores, dentro de un
  recuadro neutro (`--surface-2`). Es contenido, no decoración: se reconoce
  Jellyfin o Immich de un vistazo, como en Homarr. Los logos vienen de dashboard-icons y se sirven desde `public/icons`
  (lista en `src/lib/logos.ts`). Sin logo, el glifo de Lucide o el monograma
  siguen neutros (`--text-2`): un tono inventado por servicio (Paperless verde,
  Radarr naranja) se confundía con el estado.
En móvil la base sube a 15 px para lectura con una mano.

### Espaciado, radios, sombras

- Controles a 36 px de alto (botones, buscador, campos, filas de navegación);
  pequeños a 28 px; pestañas de filtro a 32 px.
- Espaciado en múltiplos de 4: `--s-1` 4 · `--s-2` 8 · `--s-3` 12 · `--s-4` 16 ·
  `--s-5` 20 · `--s-6` 24 · `--s-8` 32 · `--s-10` 40 · `--s-12` 48.
- Radios: `--r-sm` 6 (campos, insignias) · `--r-md` 10 (botones, filas) ·
  `--r-lg` 14 (paneles) · `--r-full` (puntos de estado).
- Elevación: los paneles usan borde de 1 px **o** sombra, nunca los dos.
  `--shadow-pop` (menús, paleta): `0 12px 32px -8px rgb(0 0 0 / .45), 0 2px 6px rgb(0 0 0 / .25)`.
  En tema claro, opacidades a la mitad.

### Movimiento

- `--ease-out: cubic-bezier(0.16, 1, 0.3, 1)`; duraciones `--dur-1` 120 ms
  (hover, foco), `--dur-2` 200 ms (paneles, paleta), `--dur-3` 320 ms
  (cambio de estado de un servicio).
- Un único momento propio: cuando un servicio cambia de estado, su punto hace
  un destello breve, como el haz del farranest. Aparte de eso, solo se anima lo que
  está vivo: el pulso de un punto caído, el cursor del chat mientras escribe
  (parpadeo de opacidad) y los esqueletos.
- Se animan color, fondo, borde, opacidad y `transform`, nunca anchos ni
  posiciones: las barras de progreso crecen con `scaleX`.
- `prefers-reduced-motion: reduce` quita destellos, pulsos y transiciones de
  posición; los esqueletos dejan de brillar.

## Componentes

- **Punto de estado**: 8 px, con forma por estado (tabla anterior) y texto
  accesible.
- **Fila de recurso**: estado · nombre + metadato · barra de latidos (90 últimos)
  · latencia con sparkline · disponibilidad % · menú. Altura 52 px en
  escritorio; en móvil se apila en dos líneas.
- **Tarjeta de servicio** (Inicio): logo (o glifo neutro) en un recuadro de 36 px, nombre, host en gris, punto de
  estado y, si aplica, latencia. Todo el área abre el servicio; el menú (⋯)
  ofrece «Ver disponibilidad», «Editar», «Ocultar».
- **Barra de latidos**: una barra por comprobación, alto fijo, color por
  estado, tooltip con hora, estado y latencia.
- **Gráfica de latencia**: área suave con línea de 1.5 px en el acento, banda
  min–max más tenue, eje de tiempo con 4–6 marcas, tooltip con valor y hora
  exactos, franjas de fondo para caídas (`--down-soft`) y mantenimiento.
- **Esqueletos**: misma geometría que el contenido final; brillo lento
  (1.6 s) que se desactiva con movimiento reducido.
- **Estados vacíos**: dicen qué falta y ofrecen la acción que lo resuelve
  («Aún no vigilas nada. Añade un monitor o acepta un servicio detectado»).
- **Error**: qué ha pasado en una frase, el detalle técnico plegado y
  «Reintentar».
- **Sin permisos**: qué rol hace falta y a quién pedirlo.
- **Solo lectura** (`FARRANEST_READ_ONLY`, `readOnly` en `/bootstrap`): un aviso fijo
  y tranquilo sobre la barra superior («Farranest está en modo solo lectura: no
  cambia nada del homelab») y las acciones que el servidor rechazaría
  (reiniciar, parar, arrancar, actualizar, revertir, abrir la PR de un arreglo,
  ejecutar un runbook de verdad) se ven deshabilitadas con esa frase como
  título. Se aplica con `useReadOnly().lock` al final de las props del botón;
  en los menús, con `disabled` en el elemento. Simular un runbook sigue activo.
- **Confirmación**: diálogo nativo `<dialog>` solo para acciones con efecto.
  El botón dice la acción («Borrar monitor»), nunca «Aceptar».
- **Aviso con deshacer**: tras una acción, un aviso inferior durante 8 s con
  «Deshacer», que llama a la auditoría.
- **Paleta de comandos**: Ctrl/⌘ K o `/`. Busca servicios, monitores, ajustes y
  acciones (cambiar tema, idioma, añadir monitor, buscar servicios ahora).

## Navegación

- Escritorio (≥ 960 px): barra lateral de 240 px con los cinco módulos y
  Ajustes; barra superior con el buscador (abre la paleta) y el estado global.
- Tableta (640–959 px): barra lateral plegada a iconos.
- Móvil (< 640 px): barra inferior con Inicio, Disponibilidad, Buscar y Más.
  Objetivos táctiles de 44 px. La primera pantalla de Inicio en el móvil
  empieza por «Lo que necesita atención» si hay algo caído.

Los módulos de fases futuras aparecen en la navegación con su estado de
«próximamente» diseñado, para que la estructura no cambie cuando lleguen.

## Accesibilidad

- Contraste AA verificado con los valores de las tablas.
- Foco visible: anillo de 2 px en el acento con 2 px de separación, en todos
  los controles.
- Todo se maneja con teclado: la paleta, los menús (flechas), los diálogos
  (Esc), las gráficas (flechas recorren los puntos y anuncian el valor).
- Regiones con `aria-live="polite"` para cambios de estado; los avisos de caída
  usan `assertive`.
- Idioma del documento (`lang`) sincronizado con el idioma elegido.
