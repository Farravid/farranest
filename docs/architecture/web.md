# Web UI, live updates and demo

Code: `src/`, `web.go`, `internal/events`, `internal/overview`, `internal/widgets`, `internal/demo`.

## Frontend

TypeScript, React 19, Vite. Built to `dist/` and embedded with
`go:embed` (`web.go`). No external router or state library: a small hash
router (`src/lib/router.tsx`) and an own query cache invalidated by SSE
(`src/api/store.ts`). Fonts, Lucide icons and SVG charts are bundled. UI
strings live in `src/i18n/en.ts` and `src/i18n/es.ts`. The first download is
the home page and the language in use; the other pages, the chat and the
command palette are fetched when they open (`src/components/Lazy.tsx`). A tab
open since before an update asks for files that are gone: the hub answers 404
and the page reloads itself once when that happens on going to another page.
The chat, the palette and a change of language open over what may be half
written, so they only offer a "Reload" button (`src/lib/chunk.ts`). The
build leaves a `.gz` next to each text file and the hub serves that one to a
browser that accepts it.

Rejected alternatives:

- *TanStack Query / React Router*: about 25 kB gzipped for what a few hundred
  lines do here. Adoptable later without API changes.
- *Recharts / Chart.js*: heavier than all our chart code, which only needs
  lines, areas and status bars with tooltips.

## Real time

Server-Sent Events (`/api/v1/events`). The flow is
server→client only; actions are normal requests with CSRF. SSE needs no
protocol upgrade and crosses reverse proxies without configuration. Only the
visible tab keeps the stream open, because a browser allows six connections
per host without HTTPS; on coming back it connects and refetches, and so it
does on a change of language, which the hub reads when the stream opens. A
`heartbeat` or `monitor` event with `same: true` (the check changed nothing)
updates that monitor in place, and the lists are refetched every 15 s at most;
any other event refetches at once (`src/lib/live.ts`).

## Demo and static preview

`FARRANEST_DEMO=1` fills an empty database with a plausible homelab and
replaces real probes with a simulator (`internal/demo`); nothing leaves the
machine. Sign in as `admin` / `farranest-demo`. The chat uses a scripted
provider that calls the real tools. Its outside server is scripted too.

`dist/` also works as static files without the binary: if
`/api/v1/bootstrap` does not answer JSON, the frontend starts an in-browser
mock backend (`src/api/preview.ts`) with the demo data and a banner. In a real
install the API always answers, so it never activates.
