# Public status page

Code: `internal/statuspage`.

`internal/statuspage` serves one HTML page on `FARRANEST_STATUS_ADDR`, with a
handler and an `http.Server` of its own. `Apply` runs at start and on every
settings change: it opens or closes the listener and empties the cache. The hub
opens the panel's port first, so a wrong status address never stops the panel;
the error shows in Settings.

- **Selection.** `settings.StatusPage` holds the title and, per monitor, the
  public name, the group and when it was chosen (`since`). `Current` drops an
  entry whose monitor is gone or was created later, because SQLite reuses IDs.
- **Page.** `build` reads `Engine.Views()` once, the incidents, the hourly
  rollups and the maintenance windows, and fills `page`, which holds text only:
  the template never sees a monitor. Day bars come from confirmed incidents.
- **Stale monitors.** The engine keeps the last state through inconclusive
  checks, so `markStale` looks for the last heartbeat that was up, degraded or
  down and shows "No data" when it is older than two intervals, the grace and
  ten minutes.
- **Assets.** `web.go` embeds the panel's `tokens.css`, two fonts and the icon
  from `src/` and `public/`; `systemTheme` turns the dark palette into a media
  query. The page has no scripts.
- **Texts** are in `l10n.StatusPage`, looked up by their English text, so a
  public name is never translated.
- **Settings API**: `GET` and `PUT /api/v1/status-page` in the panel, `PUT` for
  a person only.
