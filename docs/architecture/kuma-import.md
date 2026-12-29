# Uptime Kuma importer

Code: `internal/kumaimport`, `internal/httpapi/h_import.go`.

`internal/kumaimport` reads an Uptime Kuma 2.x database (`kuma.db`) and plans
the monitors, notification channels and maintenance windows Farranest can
create from it. Routes (person-only, `admin`, multipart field `file`, up to
256 MB):

- `POST /api/v1/import/uptime-kuma/preview`: the report of what would be
  created and what has no equivalent; changes nothing.
- `POST /api/v1/import/uptime-kuma`: imports and returns the same report with
  the new ids. One audit entry `import.kuma`.

The upload is untrusted: it is copied to a private temporary file (the
importer never opens a path the person chose), opened read-only and immutable
with the schema untrusted, and only named columns of named tables are read.
A Kuma 1.x database is refused (`kuma_too_old`: Kuma 2 migrates it when it opens
it); anything else that is not Kuma is `not_kuma`.

Mapping:

- **Monitors**: `http`, `keyword` and `json-query` become `http` (a JSONata
  expression is kept only if it is a plain path Farranest can read), `port` →
  `tcp`, `ping`, `dns`, `docker` (the Docker host is ignored, with a note),
  `push` (the token is kept, so the push URL path keeps working; the base URL
  changes). HTTP monitors keep method, body, headers and basic or bearer
  auth; the password, token and credential-looking headers (`secretHeader`)
  are plain in the plan and sealed by the engine when created. Intervals, timeouts and retries are clamped to Farranest's ranges;
  inactive monitors arrive paused; Kuma tags are kept. A group monitor is not
  created: its name becomes a tag of its children. Inverted ("upside down")
  monitors and unsupported types are skipped with the reason. Monitors that
  already exist and push tokens already used are skipped (`duplicate`), so
  importing twice does not duplicate.
- **Notifications** become **shoutrrr** URLs, sealed before storing, for the
  providers that have an equivalent; names already present are skipped.
- **Maintenance** windows become Farranest windows in Kuma's timezone (or
  Farranest's for "same as server"), mapped to the new monitor ids; one-off
  windows that already ended and windows left with no monitors are skipped
  (no monitors would mean every monitor).

Whatever has no equivalent is reported with a reason code, never dropped in
silence. Names in the report come from the file and are untrusted. User
documentation: `website/src/content/docs/migrate-uptime-kuma.md`.
