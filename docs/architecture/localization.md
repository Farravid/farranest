# Localization

Code: `internal/l10n`, `src/i18n`.

Go code writes every user-facing message in English, as a plain fmt format.
`internal/l10n/es_*.go` maps each English format to its Spanish one.
Translation works on rendered text: a message is matched against the formats,
its arguments are recovered and the other language's format is filled with
them. Arguments are translated recursively, which handles wrapped errors
(`"…: %v"`). So nothing that stores messages (incidents, pilot actions, update
steps, audit) needs a message code, and rows stored in Spanish by older
versions still come out in the language asked for. Example catalog entry:

```go
"%s depends on %s": "%s depende de %s",
```

- **Web**: `l10n.Middleware` wraps the API handler and rewrites JSON responses
  and the JSON in SSE `data:` lines for the request's language: the
  `farranest_lang` cookie the web sets, else `Accept-Language`, else English.
  It translates **only the string values under a fixed set of JSON object
  keys that carry server-written messages** (`messageKeys` in
  `internal/l10n/http.go`). A key that is a message in one response and data
  in another (`title`, `reason`, `description`) is asked for by the handler
  that writes it, with `l10n.Keys(r, "title", "edges.label")`. Names
  (`name`, `monitorName`) are translated only after the machine in the
  server's own `<machine> · <what>` shape. Everything else (names, hosts,
  paths, labels, logs, anything a person typed or that comes from outside)
  passes untouched, so a monitor named like a catalog string keeps its name.
  Inside a message, an argument in quotes (`%q`, `"%s"`) is a name and is
  copied as it is; other arguments are translated in turn (wrapped errors).
- **Notices and digests** are translated with `settings.general.language`.
- **MCP and the agent protocol stay English**: nothing parses translated text.
- UI strings are separate (`src/i18n/en.ts`, `src/i18n/es.ts`); every UI
  string exists in both and English is the default.
